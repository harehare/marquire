package gateway

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/harehare/marquire/internal/problem"
)

// Limits of one import. The archive limit is also the request body limit.
const (
	maxArchive  = 32 << 20  // the archive as sent
	maxExpanded = 128 << 20 // everything it unpacks to, which stops a decompression bomb
	maxUnpacked = 1 << 30   // what a tar.gz unpacks to, files that are not imported included
	maxFiles    = 5000      // Markdown files in one import
	maxDocBytes = 900 << 10 // one document; the instance refuses bodies over 1 MiB, JSON escaping included
	maxPathLen  = 512
	maxIssues   = 100 // problems listed in the answer; the counts are always complete
)

// importIssue is a file that was not imported, and why.
type importIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ImportResult is the answer of POST /v1/databases/{id}/import.
type ImportResult struct {
	Imported int `json:"imported"`
	// Ignored counts entries that are not Markdown documents (other files, directories, hidden files).
	Ignored int `json:"ignored"`
	// Skipped are Markdown files that were refused before upload; Failed were refused by the database.
	Skipped []importIssue `json:"skipped,omitempty"`
	Failed  []importIssue `json:"failed,omitempty"`
	// SkippedCount and FailedCount are complete even when the lists are cut at maxIssues.
	SkippedCount int `json:"skipped_count"`
	FailedCount  int `json:"failed_count"`
	// Truncated is set when the import stopped early: at maxFiles, maxExpanded or the storage limit.
	Truncated bool `json:"truncated,omitempty"`
}

func (r *ImportResult) skip(p, why string) {
	r.SkippedCount++
	if len(r.Skipped) < maxIssues {
		r.Skipped = append(r.Skipped, importIssue{p, why})
	}
}

func (r *ImportResult) fail(p, why string) {
	r.FailedCount++
	if len(r.Failed) < maxIssues {
		r.Failed = append(r.Failed, importIssue{p, why})
	}
}

// cleanPath makes an archive entry name into a document path, or says why it cannot be one.
// The result is relative, uses "/", and has no "." or ".." parts. The first strip directories are dropped.
func cleanPath(name string, strip int) (string, bool) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.ContainsRune(name, 0) || strings.HasPrefix(name, "/") || (len(name) > 1 && name[1] == ':') {
		return "", false
	}

	parts := strings.Split(name, "/")
	for _, p := range parts {
		if p == ".." {
			return "", false
		}
	}

	if len(parts) <= strip {
		return "", false
	}

	out := path.Clean(strings.Join(parts[strip:], "/"))
	if out == "." || out == "" || strings.HasPrefix(out, "../") {
		return "", false
	}

	return out, true
}

// hidden reports a path that has a dot-directory or dot-file in it (.git, .github, .DS_Store)
// or is macOS resource-fork noise.
func hidden(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") || seg == "__MACOSX" {
			return true
		}
	}

	return false
}

func isMarkdown(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown":
		return true
	}

	return false
}

// importArchive reads a zip or tar.gz archive from the request body and puts every Markdown
// file in it into the database as a document, keeping its path. A single failing file does not
// stop the others. Query parameters: strip (leading directories to drop, such as the folder a
// repository archive wraps everything in) and prefix (put in front of every path).
func (g *Gateway) importArchive(w http.ResponseWriter, r *http.Request, orgID ids.OrgID, t target) (failed bool) {
	strip, prefix := 0, r.URL.Query().Get("prefix")
	if v := r.URL.Query().Get("strip"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 8 {
			g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", "strip must be a number from 0 to 8")
			return false
		}
		strip = n
	}

	if prefix != "" {
		clean, ok := cleanPath(strings.TrimSuffix(prefix, "/"), 0)
		if !ok || len(clean) > 200 {
			g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", "prefix must be a relative path without \"..\"")
			return false
		}
		prefix = clean + "/"
	}

	var res ImportResult
	var expanded int64
	var upstreamDown error
	var pending []docChange // recorded together: each commit costs as much as a document
	size := 0
	flush := func() {
		batch := pending
		pending, size = nil, 0

		if t.history && len(batch) > 0 {
			if err := g.recordChanges(r.Context(), t, batch); err != nil {
				upstreamDown = fmt.Errorf("keep versions: %w", err)
				return
			}
		}

		for i, c := range batch {
			body, _ := json.Marshal(map[string]string{"path": c.path, "content": c.content})

			status, _, msg, err := g.sendDocument(r.Context(), t, http.MethodPut, "", body)
			switch {
			case err != nil:
				upstreamDown = err
			case status < 300:
				res.Imported++
			case status >= 500:
				upstreamDown = fmt.Errorf("database answered %d", status)
			default:
				g.unrecord(r.Context(), t, c)
				res.fail(c.path, fmt.Sprintf("%d %s", status, strings.TrimSpace(string(msg[:min(len(msg), 300)]))))
			}

			if upstreamDown != nil {
				g.unrecord(r.Context(), t, batch[i+1:]...)
				return
			}
		}
	}
	put := func(name string, content []byte) {
		if !utf8.Valid(content) {
			res.skip(name, "not valid UTF-8")
			return
		}
		pending = append(pending, docChange{path: name, kind: madeByWrite, content: string(content)})

		if size += len(content); !t.history || len(pending) >= importRecord || size >= maxInsertBytes/2 {
			flush()
		}
	}

	// visit sees one archive entry. It returns false to stop the import.
	visit := func(entry string, regular bool, size int64, open func() (io.Reader, error)) bool {
		if !regular {
			res.Ignored++
			return true
		}

		name, ok := cleanPath(entry, strip)
		if !ok {
			if strings.Contains(entry, "..") || strings.HasPrefix(entry, "/") {
				res.skip(entry, "unsafe path")
			} else {
				res.Ignored++
			}

			return true
		}

		if hidden(name) || !isMarkdown(name) {
			res.Ignored++
			return true
		}

		name = prefix + name
		if len(name) > maxPathLen {
			res.skip(name[:64]+"…", "path is too long")
			return true
		}

		if len(pending)+res.Imported+res.FailedCount+res.SkippedCount >= maxFiles {
			res.Truncated = true
			return false
		}

		if size > maxDocBytes {
			res.skip(name, fmt.Sprintf("%d bytes is over the %d byte limit", size, maxDocBytes))
			return true
		}

		rd, err := open()
		if err != nil {
			res.skip(name, "cannot be read")
			return true
		}
		// The declared size is not trusted: read at most one byte more than allowed.
		content, err := io.ReadAll(io.LimitReader(rd, maxDocBytes+1))
		expanded += int64(len(content)) // skipped or not, it was unpacked
		if err != nil {
			res.skip(name, "cannot be read")
			return true
		}

		if len(content) > maxDocBytes {
			res.skip(name, fmt.Sprintf("over the %d byte limit", maxDocBytes))
			return true
		}

		if expanded > maxExpanded {
			res.Truncated = true
			return false
		}

		if ok, _ := g.reserve(r.Context(), orgID, t.id, int64(len(content))); !ok {
			res.skip(name, "the organization's storage limit is reached")
			res.Truncated = true

			return false
		}
		put(name, content)

		return upstreamDown == nil
	}

	br := bufio.NewReader(r.Body)
	magic, _ := br.Peek(4)
	var walkErr error

	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		walkErr = walkTarGz(br, visit)
	case bytes.HasPrefix(magic, []byte("PK\x03\x04")):
		walkErr = walkZip(br, visit)
	default:
		g.problem(w, r, http.StatusUnsupportedMediaType, problem.UnsupportedArchive, "Unsupported Media Type", "send a .zip or .tar.gz archive as the request body")
		return false
	}

	if upstreamDown == nil {
		flush() // what came before an error in the archive is imported too
	}

	var tooBig *http.MaxBytesError
	switch {
	case errors.As(walkErr, &tooBig):
		g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", fmt.Sprintf("the archive is over %d MiB", maxArchive>>20))
		return false
	case errors.Is(walkErr, errUnpacked):
		g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", fmt.Sprintf("the archive unpacks to over %d MiB; %d documents were imported before that", maxUnpacked>>20, res.Imported))
		return false
	case upstreamDown != nil:
		g.Log.WarnContext(r.Context(), "gateway: import: database stopped answering", "error", upstreamDown)
		g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", fmt.Sprintf("the database stopped answering after %d documents; retry", res.Imported))

		return true
	case walkErr != nil:
		g.problem(w, r, http.StatusBadRequest, problem.BadArchive, "Bad Request", "the archive cannot be read: "+walkErr.Error())
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)

	return false
}

var errUnpacked = errors.New("the archive unpacks to too much")

// unpackLimit fails once more than left bytes were read. A tar.gz has to be unpacked to get past a
// file, so what is not imported costs as much as what is.
type unpackLimit struct {
	r    io.Reader
	left int64
}

func (l *unpackLimit) Read(p []byte) (int, error) {
	if l.left <= 0 {
		return 0, errUnpacked
	}

	n, err := l.r.Read(p[:min(int64(len(p)), l.left)])
	l.left -= int64(n)

	return n, err
}

type visitFunc = func(entry string, regular bool, size int64, open func() (io.Reader, error)) bool

func walkTarGz(r io.Reader, visit visitFunc) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()

	tr := tar.NewReader(&unpackLimit{gz, maxUnpacked})
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}

		if err != nil {
			return err
		}

		if !visit(h.Name, h.Typeflag == tar.TypeReg, h.Size, func() (io.Reader, error) { return tr, nil }) {
			return nil
		}
	}
}

func walkZip(r io.Reader, visit visitFunc) error {
	// A zip needs random access; the body is already capped by the request limit.
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}

	for _, f := range zr.File {
		regular := !f.FileInfo().IsDir() && f.Mode().IsRegular()
		if !visit(f.Name, regular, int64(f.UncompressedSize64), func() (io.Reader, error) { return f.Open() }) {
			return nil
		}
	}

	return nil
}

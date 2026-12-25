package gateway_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
)

type file struct {
	name, body string
	mode       byte // tar type flag; zero means a regular file
}

func zipOf(t *testing.T, files ...file) string {
	t.Helper()
	var b bytes.Buffer

	zw := zip.NewWriter(&b)
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(f.body))
	}
	_ = zw.Close()

	return b.String()
}

func tgzOf(t *testing.T, files ...file) string {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)

	for _, f := range files {
		typ := f.mode
		if typ == 0 {
			typ = tar.TypeReg
		}

		h := &tar.Header{Name: f.name, Typeflag: typ, Size: int64(len(f.body)), Mode: 0o644}
		if typ != tar.TypeReg {
			h.Size, h.Linkname = 0, "/etc/passwd"
		}

		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(f.body))
	}
	_ = tw.Close()
	_ = gz.Close()

	return b.String()
}

type importAnswer struct {
	Imported     int `json:"imported"`
	Ignored      int `json:"ignored"`
	SkippedCount int `json:"skipped_count"`
	FailedCount  int `json:"failed_count"`
	Skipped      []struct{ Path, Reason string }
	Failed       []struct{ Path, Reason string }
	Truncated    bool
}

func (r *rig) importArchive(archive, query, token string) (int, importAnswer, string) {
	r.t.Helper()
	code, body, _ := r.post(r.path("import")+query, token, archive)

	var a importAnswer
	if code == 200 {
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			r.t.Fatalf("%v: %s", err, body)
		}
	}

	return code, a, body
}

// uploaded returns the document paths the instance received, in order.
func (r *rig) uploaded() []string {
	_, bodies := r.seenCopy()
	var out []string

	for _, b := range bodies {
		var d struct{ Path string }
		_ = json.Unmarshal([]byte(b), &d)
		out = append(out, d.Path)
	}

	return out
}

func TestImportUnpacksMarkdownFromZipAndTarGz(t *testing.T) {
	files := []file{
		{name: "docs/a.md", body: "# A"},
		{name: "docs/sub/b.markdown", body: "# B"},
		{name: "docs/UPPER.MD", body: "# U"},
		{name: "docs/pic.png", body: "x"},
		{name: "docs/.git/config", body: "x"},
		{name: "docs/.hidden.md", body: "x"},
		{name: "__MACOSX/docs/._a.md", body: "x"},
		{name: "docs/dir/", body: ""},
	}
	for name, archive := range map[string]func() string{
		"zip":    func() string { return zipOf(t, files...) },
		"tar.gz": func() string { return tgzOf(t, files[:7]...) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "active", "running", "running")

			code, a, body := r.importArchive(archive(), "", r.tok(gen.DbWrite))
			if code != 200 || a.Imported != 3 || a.FailedCount != 0 || a.SkippedCount != 0 {
				t.Fatalf("%d %s", code, body)
			}

			if got := strings.Join(r.uploaded(), ","); got != "docs/a.md,docs/sub/b.markdown,docs/UPPER.MD" {
				t.Fatalf("uploaded %s", got)
			}

			if a.Ignored < 4 {
				t.Fatalf("ignored = %d", a.Ignored)
			}
			// The instance gets the writer key and the document as JSON.
			seen, bodies := r.seenCopy()
			if seen[0].Get("Authorization") != "Bearer "+datakey.Derive("instance-key", datakey.Writer) {
				t.Fatalf("key: %v", seen[0])
			}

			if !strings.Contains(bodies[0], `"content":"# A"`) {
				t.Fatalf("body: %s", bodies[0])
			}
		})
	}
}

func TestImportStripAndPrefix(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	archive := zipOf(t, file{name: "repo-main/README.md", body: "# R"}, file{name: "repo-main/guide/a.md", body: "# A"}, file{name: "top.md", body: "# T"})

	code, a, body := r.importArchive(archive, "?strip=1&prefix=kb/v1", r.tok(gen.DbWrite))
	if code != 200 || a.Imported != 2 || a.Ignored != 1 {
		t.Fatalf("%d %s", code, body)
	}

	if got := strings.Join(r.uploaded(), ","); got != "kb/v1/README.md,kb/v1/guide/a.md" {
		t.Fatalf("uploaded %s", got)
	}

	for _, q := range []string{"?strip=x", "?strip=99", "?prefix=../x", "?prefix=/abs"} {
		if code, _, body := r.importArchive(archive, q, r.tok(gen.DbWrite)); code != 400 {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
}

func TestImportRefusesUnsafePathsAndBadFiles(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	big := strings.Repeat("x", 900<<10+1)
	archive := tgzOf(t,
		file{name: "../escape.md", body: "x"},
		file{name: "/etc/abs.md", body: "x"},
		file{name: "a/../../b.md", body: "x"},
		file{name: "bad.md", body: "\xff\xfe"},
		file{name: "big.md", body: big},
		file{name: "link.md", mode: tar.TypeSymlink},
		file{name: "ok.md", body: "# ok"},
	)

	code, a, body := r.importArchive(archive, "", r.tok(gen.DbWrite))
	if code != 200 || a.Imported != 1 || a.SkippedCount != 5 {
		t.Fatalf("%d %s", code, body)
	}

	reasons := map[string]string{}
	for _, s := range a.Skipped {
		reasons[s.Path] = s.Reason
	}

	if reasons["../escape.md"] != "unsafe path" || reasons["/etc/abs.md"] != "unsafe path" || !strings.Contains(reasons["bad.md"], "UTF-8") || !strings.Contains(reasons["big.md"], "limit") {
		t.Fatalf("reasons: %v", reasons)
	}

	if got := strings.Join(r.uploaded(), ","); got != "ok.md" {
		t.Fatalf("only the safe file may reach the database, got %s", got)
	}
}

func TestImportStopsAtTheFileLimit(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	var files []file
	for i := 0; i < 5001; i++ {
		files = append(files, file{name: fmt.Sprintf("d/%05d.md", i), body: "#"})
	}

	code, a, body := r.importArchive(tgzOf(t, files...), "", r.tok(gen.DbWrite))
	if code != 200 || a.Imported != 5000 || !a.Truncated {
		t.Fatalf("%d imported=%d truncated=%v %s", code, a.Imported, a.Truncated, body[:min(len(body), 200)])
	}
}

func TestImportStopsAtTheExpandedLimit(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	var files []file

	chunk := strings.Repeat("a", 800<<10) // compresses to almost nothing
	for i := 0; i < 200; i++ {            // 200 x 800 KiB = 156 MiB expanded
		files = append(files, file{name: fmt.Sprintf("%03d.md", i), body: chunk})
	}

	archive := tgzOf(t, files...)
	if len(archive) > 32<<20 {
		t.Fatalf("test archive is %d bytes: it should be small and expand a lot", len(archive))
	}

	code, a, body := r.importArchive(archive, "", r.tok(gen.DbWrite))
	if code != 200 || !a.Truncated || a.Imported >= 200 || a.Imported < 100 {
		t.Fatalf("%d imported=%d truncated=%v %s", code, a.Imported, a.Truncated, body[:min(len(body), 200)])
	}
}

func TestImportNeedsWriteScopeAndAnArchive(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	archive := zipOf(t, file{name: "a.md", body: "# A"})
	if code, _, _ := r.importArchive(archive, "", r.tok(gen.DbRead)); code != 403 {
		t.Fatalf("read-only token: %d", code)
	}

	if code, _, _ := r.importArchive(archive, "", ""); code != 401 {
		t.Fatalf("no token: %d", code)
	}

	if code, _, body := r.importArchive("# just markdown", "", r.tok(gen.DbWrite)); code != 415 {
		t.Fatalf("not an archive: %d %s", code, body)
	}

	if code, _, body := r.importArchive("PK\x03\x04 truncated", "", r.tok(gen.DbWrite)); code != 400 {
		t.Fatalf("broken zip: %d %s", code, body)
	}

	if len(r.uploaded()) != 0 {
		t.Fatal("nothing should have reached the database")
	}
}

func TestImportRejectsAnArchiveOverTheLimit(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	// Incompressible data larger than the limit: the request is cut off, not unpacked.
	noise := make([]byte, 33<<20)
	_, _ = rand.New(rand.NewSource(1)).Read(noise)

	code, _, body := r.importArchive(zipOf(t, file{name: "a.md", body: string(noise)}), "", r.tok(gen.DbWrite))
	if code != 413 {
		t.Fatalf("%d %s", code, body)
	}
}

// A file that is not imported is still unpacked to get past it, so it counts too.
func TestImportStopsUnpackingWhatItIgnores(t *testing.T) {
	const member = 16 << 20

	var b bytes.Buffer

	write := func(p []byte) {
		gz := gzip.NewWriter(&b)
		_, _ = gz.Write(p)
		_ = gz.Close()
	}

	var head bytes.Buffer

	tw := tar.NewWriter(&head)
	_ = tw.WriteHeader(&tar.Header{Name: "first.md", Typeflag: tar.TypeReg, Size: 7, Mode: 0o644})
	_, _ = tw.Write([]byte("# First"))
	_ = tw.WriteHeader(&tar.Header{Name: "zeros.bin", Typeflag: tar.TypeReg, Size: 128 * member, Mode: 0o644})
	write(head.Bytes())

	at := b.Len()

	write(make([]byte, member))
	zeros := bytes.Clone(b.Bytes()[at:]) // gzip members in a row unpack as one stream

	for range 127 {
		b.Write(zeros)
	}

	r := newRig(t, "active", "running", "running")

	code, _, body := r.importArchive(b.String(), "", r.tok(gen.DbWrite))
	if code != 413 || !strings.Contains(body, "payload-too-large") || !strings.Contains(body, "1 documents were imported") {
		t.Fatalf("%d %s", code, body)
	}
}

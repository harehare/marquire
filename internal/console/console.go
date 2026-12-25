// Package console serves the web console: a React app built from ui/ into web/ and embedded in the
// binary. It talks to the API on the same origin, so it needs no configuration and no CORS.
//
// web/ holds build output and is not in git. Run `make console` (or `npm run build` in ui/) before
// `go build`; without it the handler answers 503 and says so.
package console

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:web
var files embed.FS

// file is one file of the build, ready to be sent.
type file struct {
	raw  []byte
	gzip []byte // nil when compressing it gains nothing
	etag string // without the quotes
}

// built reads and compresses the build once: it cannot change while the process runs.
var built = sync.OnceValue(func() map[string]file {
	out := map[string]file{}
	sub, _ := fs.Sub(files, "web")

	_ = fs.WalkDir(sub, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		raw, err := fs.ReadFile(sub, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		f := file{raw: raw, etag: hex.EncodeToString(sum[:12])}

		var b bytes.Buffer
		z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
		_, _ = z.Write(raw) // a buffer takes everything
		_ = z.Close()

		if b.Len() < len(raw) {
			f.gzip = b.Bytes()
		}
		out[name] = f

		return nil
	})

	return out
})

// serve sends the file, compressed for who accepts that.
func (f file) serve(w http.ResponseWriter, r *http.Request, name string) {
	h := w.Header()
	body, etag := f.raw, f.etag

	if f.gzip != nil {
		h.Add("Vary", "Accept-Encoding")

		if acceptsGzip(r) {
			body, etag = f.gzip, etag+"-gzip"
			h.Set("Content-Encoding", "gzip")

			r = r.Clone(r.Context())
			r.Header.Del("Range") // of the file, not of its compressed form
		}
	}
	h.Set("ETag", `"`+etag+`"`)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}

func acceptsGzip(r *http.Request) bool {
	for _, v := range r.Header.Values("Accept-Encoding") {
		for _, e := range strings.Split(v, ",") {
			coding, params, _ := strings.Cut(e, ";")
			if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
				continue
			}

			q, weighted := strings.CutPrefix(strings.ReplaceAll(params, " ", ""), "q=")
			weight, err := strconv.ParseFloat(q, 64)

			return !weighted || (err == nil && weight > 0)
		}
	}

	return false
}

// Options is what an operator can set about the console. The page reads it from /config.json, so
// it must hold nothing secret.
type Options struct {
	StatusURL string `json:"status_url,omitempty"` // a status page hosted elsewhere
	Version   string `json:"version,omitempty"`    // shown in the footer
}

// Handler serves the console at /. The console routes screens by path (/databases/<id>), so a GET
// for any path without a file extension gets the page itself; a missing file is still a 404. Scripts
// and styles are separate files, so a strict content-security-policy (no inline code, same-origin
// only apart from Google Fonts for the
// wordmark) can be sent with every response.
func Handler(opts ...Options) http.Handler {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	config, _ := json.Marshal(o) // a struct of strings always marshals
	sub, _ := fs.Sub(files, "web")
	static := http.FileServerFS(sub)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' https://fonts.googleapis.com; img-src 'self' data:; font-src https://fonts.gstatic.com; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")

		if r.URL.Path == "/config.json" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			h.Set("Content-Type", "application/json")
			_, _ = w.Write(config)

			return
		}

		if _, err := fs.Stat(sub, "index.html"); err != nil {
			http.Error(w, "The console is not built. Run `make console`, then rebuild.", http.StatusServiceUnavailable)

			return
		}

		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && path.Ext(r.URL.Path) == "" && r.URL.Path != "/" {
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}

		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}

		if f, ok := built()[name]; ok && r.URL.Path != "/index.html" { // which is redirected to /
			if strings.HasPrefix(name, "assets/") {
				h.Set("Cache-Control", "public, max-age=31536000, immutable") // the name has a hash of the content
			}
			f.serve(w, r, name)

			return
		}
		static.ServeHTTP(w, r)
	})
}

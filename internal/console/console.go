// Package console serves the web console: a React app built from ui/ into web/ and embedded in the
// binary. It talks to the API on the same origin, so it needs no configuration and no CORS.
//
// web/ holds build output and is not in git. Run `make console` (or `npm run build` in ui/) before
// `go build`; without it the handler answers 503 and says so.
package console

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
)

//go:embed all:web
var files embed.FS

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
		static.ServeHTTP(w, r)
	})
}

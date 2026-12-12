package app

import (
	"net/http"
	"strings"
	"time"
)

// secureHeaders sets what every answer should carry. A handler that knows better (the console's
// caching, say) sets its own afterwards.
func secureHeaders(next http.Handler, publicHTTPS bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")

		for _, p := range []string{"/v1/", "/mcp", "/oauth/", "/agent/"} {
			if strings.HasPrefix(r.URL.Path, p) {
				h.Set("Cache-Control", "no-store") // answers carry secrets and a tenant's data
				break
			}
		}
		// Without includeSubDomains: the name above this one may serve other things.
		if publicHTTPS || r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// bodyTime is how long a client may take to send a request's body.
func bodyTime(path string) time.Duration {
	switch {
	case strings.HasPrefix(path, "/agent/"):
		return 30 * time.Minute // exports of whole databases
	case strings.HasSuffix(path, "/import"):
		return 10 * time.Minute
	}

	return time.Minute
}

// limitBodyTime ends requests whose body trickles in, which would otherwise hold a connection for
// ever. It bounds reading the body only: the server lifts the deadline once that is done, so long
// polls and cold starts are not cut short. http.Server.ReadTimeout would cut them.
func limitBodyTime(next http.Handler, limit func(path string) time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 {
			// Not supported by test recorders; nothing to bound there.
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(limit(r.URL.Path)))
		}
		next.ServeHTTP(w, r)
	})
}

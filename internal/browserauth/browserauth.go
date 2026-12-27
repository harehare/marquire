// Package browserauth keeps the console's sessions in cookies its scripts cannot read.
//
// A tab knows only the ID of its session and names it in a header; the session's token is in a
// cookie of its own, so tabs can be in different organizations. The token is put in the
// Authorization header here, at the edge, and nothing behind this package knows about cookies.
package browserauth

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// Header names the session a console tab uses, or is "new" in one that is signing in. Another site
// cannot send it (the browser would ask first, and nothing here says yes), so a cookie alone,
// which the browser attaches to anything, does nothing.
const Header = "X-Marquire-Session"

const (
	cookiePrefix = "marquire_session_"
	// maxCookies bounds what closed tabs leave behind until the browser exits.
	maxCookies = 20
)

type ctxKey struct{}

type browser struct {
	set      http.Header // of the response
	secure   bool
	held     []string // the names of its other session cookies, oldest first
	signedIn bool     // by a cookie
}

func from(ctx context.Context) *browser {
	b, _ := ctx.Value(ctxKey{}).(*browser)
	return b
}

func cookieName(id string, secure bool) string {
	if secure {
		return "__Host-" + cookiePrefix + id // the browser takes it over HTTPS and from this host only
	}

	return cookiePrefix + id
}

// Handler signs in the console's API requests by cookie. A request that brings its own
// Authorization is left alone, header or not.
func Handler(next http.Handler, publicURL string, refuse http.HandlerFunc) http.Handler {
	public, _ := url.Parse(publicURL)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(Header)
		if id == "" || r.Header.Get("Authorization") != "" || !strings.HasPrefix(r.URL.Path, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}

		if !sameOrigin(r, public) {
			refuse(w, r)
			return
		}

		b := &browser{set: w.Header(), secure: r.TLS != nil || (public != nil && public.Scheme == "https")}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, b))
		mine := cookieName(id, b.secure)

		for _, c := range r.Cookies() {
			if !strings.HasPrefix(c.Name, cookieName("", b.secure)) {
				continue
			}

			if c.Name != mine {
				b.held = append(b.held, c.Name)
			} else if !b.signedIn {
				r.Header = r.Header.Clone()
				r.Header.Set("Authorization", "Bearer "+c.Value)
				b.signedIn = true
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin goes by what the browser says of itself, and by Origin where it says nothing (an
// older one, or plain HTTP).
func sameOrigin(r *http.Request, public *url.URL) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}

	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // the header is enough for a read
	}
	u, err := url.Parse(origin)

	return err == nil && u.Host != "" && (u.Host == r.Host || (public != nil && u.Host == public.Host))
}

// Is says whether the request is the console's; ByCookie, whether a cookie signed it in.
func Is(ctx context.Context) bool { return from(ctx) != nil }

func ByCookie(ctx context.Context) bool {
	b := from(ctx)
	return b != nil && b.signedIn
}

// Keep gives a new session's token to the browser as a cookie that ends with the browser, and says
// whether it did. If so the token must not be in the answer too.
func Keep(ctx context.Context, id, token string) bool {
	b := from(ctx)
	if b == nil {
		return false
	}
	b.cookie(cookieName(id, b.secure), token, 0)

	for len(b.held) >= maxCookies {
		b.cookie(b.held[0], "", -1)
		b.held = b.held[1:]
	}

	return true
}

// Drop removes a session's cookie.
func Drop(ctx context.Context, id string) {
	if b := from(ctx); b != nil {
		b.cookie(cookieName(id, b.secure), "", -1)
	}
}

func (b *browser) cookie(name, value string, maxAge int) {
	c := http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: b.secure, SameSite: http.SameSiteStrictMode}
	if s := c.String(); s != "" { // empty for a name no cookie can have
		b.set.Add("Set-Cookie", s)
	}
}

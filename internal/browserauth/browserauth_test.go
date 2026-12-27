package browserauth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func run(t *testing.T, publicURL string, set func(*http.Request), next http.HandlerFunc) *http.Response {
	t.Helper()
	r := httptest.NewRequest("GET", "/v1/me", nil)
	set(r)
	w := httptest.NewRecorder()
	Handler(next, publicURL, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) }).ServeHTTP(w, r)

	return w.Result()
}

func TestOverHTTPSTheCookieIsForThisHostOnly(t *testing.T) {
	res := run(t, "https://db.example.com", func(r *http.Request) { r.Header.Set(Header, "new") }, func(_ http.ResponseWriter, r *http.Request) { Keep(r.Context(), "id1", "tok") })

	c := res.Cookies()[0]
	if c.Name != "__Host-marquire_session_id1" || !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" {
		t.Fatalf("%+v", c)
	}

	// One without the prefix could have been set by a sibling host, or over plain HTTP.
	run(t, "https://db.example.com", func(r *http.Request) {
		r.Header.Set(Header, "id1")
		r.AddCookie(&http.Cookie{Name: "marquire_session_id1", Value: "planted"})
	}, func(_ http.ResponseWriter, r *http.Request) {
		if ByCookie(r.Context()) || r.Header.Get("Authorization") != "" {
			t.Error("a planted cookie signed someone in")
		}
	})
}

func TestABearerTokenIsLeftAlone(t *testing.T) {
	run(t, "", func(r *http.Request) {
		r.Header.Set(Header, "id1")
		r.Header.Set("Authorization", "Bearer mine")
		r.AddCookie(&http.Cookie{Name: "marquire_session_id1", Value: "cookie"})
	}, func(_ http.ResponseWriter, r *http.Request) {
		if Is(r.Context()) || Keep(r.Context(), "x", "y") || r.Header.Get("Authorization") != "Bearer mine" {
			t.Error("a request with its own token was taken for the console's")
		}
	})
}

func TestWhatClosedTabsLeftIsDroppedOldestFirst(t *testing.T) {
	res := run(t, "", func(r *http.Request) {
		r.Header.Set(Header, "s0") // the oldest, and in use
		for i := range maxCookies + 2 {
			r.AddCookie(&http.Cookie{Name: fmt.Sprintf("marquire_session_s%d", i), Value: "v"})
		}
	}, func(_ http.ResponseWriter, r *http.Request) { Keep(r.Context(), "next", "tok") })

	var dropped []string

	for _, c := range res.Cookies() {
		if c.MaxAge < 0 {
			dropped = append(dropped, strings.TrimPrefix(c.Name, "marquire_session_"))
		}
	}

	if fmt.Sprint(dropped) != "[s1 s2]" {
		t.Fatalf("dropped %v", dropped)
	}
}

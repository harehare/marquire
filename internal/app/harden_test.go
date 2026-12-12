package app

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSecureHeaders(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})

	for _, c := range []struct {
		path  string
		https bool
		cache string
		hsts  bool
	}{{"/v1/me", true, "no-store", true}, {"/oauth/token", false, "no-store", false}, {"/", true, "", true}} {
		rec := httptest.NewRecorder()
		secureHeaders(ok, c.https).ServeHTTP(rec, httptest.NewRequest("GET", c.path, nil))
		h := rec.Header()

		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != c.cache || (h.Get("Strict-Transport-Security") != "") != c.hsts {
			t.Errorf("%s: %v", c.path, h)
		}
	}
}

// A body that never arrives ends the request; a slow answer to a request that was sent whole
// does not.
func TestLimitBodyTime(t *testing.T) {
	const limit = 200 * time.Millisecond
	srv := httptest.NewServer(limitBodyTime(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "slow", http.StatusRequestTimeout)
			return
		}

		select {
		case <-r.Context().Done():
			http.Error(w, "cancelled", http.StatusInternalServerError)
		case <-time.After(3 * limit): // like a long poll or a cold start
		}
	}), func(string) time.Duration { return limit }))
	defer srv.Close()

	res, err := http.Post(srv.URL, "text/plain", strings.NewReader("whole"))
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("a slow answer: %v %v", res, err)
	}
	res.Body.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nab")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "408") {
		t.Fatalf("a body that never ends: %q %v", line, err)
	}
}

package app

import (
	"context"
	"net/http/httptest"
	"testing"
)

func TestPublicTLS(t *testing.T) {
	s := Settings{DataDir: t.TempDir(), TLSDomain: "Marquire.example.com"}

	m, err := publicTLS(&s)
	if err != nil || s.PublicURL != "https://marquire.example.com" {
		t.Fatalf("%q %v", s.PublicURL, err)
	}

	// Certificates are asked for under this one name only.
	if m.HostPolicy(context.Background(), "marquire.example.com") != nil || m.HostPolicy(context.Background(), "other.example.com") == nil {
		t.Fatal("host policy")
	}

	rec := httptest.NewRecorder()
	m.HTTPHandler(nil).ServeHTTP(rec, httptest.NewRequest("GET", "http://marquire.example.com/databases", nil))

	if rec.Code != 302 || rec.Header().Get("Location") != "https://marquire.example.com/databases" {
		t.Fatalf("plain http: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	for _, bad := range []Settings{{TLSDomain: "localhost"}, {TLSDomain: "https://a.example.com"}, {TLSDomain: "a.example.com", TLSCert: "c.pem"}} {
		if _, err := publicTLS(&bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

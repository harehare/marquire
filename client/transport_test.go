package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCredentialsNeedTLSOffThisHost(t *testing.T) {
	_, err := New("http://marquire.invalid", "secret").Me(context.Background())
	if err == nil || !strings.Contains(err.Error(), "use https") {
		t.Fatalf("err = %v", err)
	}

	c := New("http://marquire.invalid", "secret")
	c.AllowPlaintext = true
	if _, err := c.Me(context.Background()); err == nil || strings.Contains(err.Error(), "use https") {
		t.Fatalf("allowed: err = %v", err)
	}

	for host, want := range map[string]bool{"localhost": true, "127.0.0.2": true, "::1": true, "a.localhost": true, "localhost.example": false, "10.0.0.1": false} {
		if loopback(host) != want {
			t.Errorf("loopback(%q) = %v", host, !want)
		}
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	followed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed = true
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	c := New(srv.URL, "secret")
	if _, err := c.Me(context.Background()); err == nil || followed {
		t.Fatalf("err = %v, followed = %v", err, followed)
	}

	if _, err := c.DownloadBackup(context.Background(), "b", io.Discard); err == nil || followed {
		t.Fatalf("download: err = %v, followed = %v", err, followed)
	}
}

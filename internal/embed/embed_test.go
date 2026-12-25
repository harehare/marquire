package embed_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/embed"
)

func TestEmbedKeepsTheOrderAndSendsWhatWasSet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "Bearer k" || !strings.Contains(string(b), `"dimensions":2`) {
			t.Errorf("%s %v %s", r.URL.Path, r.Header, b)
		}
		_, _ = io.WriteString(w, `{"data":[{"index":1,"embedding":[3,4]},{"index":0,"embedding":[1,2]}]}`)
	}))
	defer srv.Close()

	c, err := embed.New(srv.URL+"/v1/", "m", "k", 2)
	if err != nil || c.ID() != "m/2" {
		t.Fatalf("%v %v", c, err)
	}

	vs, err := c.Embed(context.Background(), []string{"a", "b"})
	if err != nil || vs[0][0] != 1 || vs[1][0] != 3 {
		t.Fatalf("%v %v", vs, err)
	}
}

func TestEmbedFailures(t *testing.T) {
	for name, x := range map[string]struct {
		status  int
		body    string
		refused bool
	}{
		"refused": {400, "", true}, "busy": {429, "", false}, "short": {200, `{"data":[{"index":0,"embedding":[1]}]}`, false},
		"bad index": {200, `{"data":[{"index":7,"embedding":[1]}]}`, false}, "not JSON": {200, "<html>", false}, "redirect": {307, "", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(x.status)
			_, _ = io.WriteString(w, x.body)
		}))
		c, _ := embed.New(srv.URL, "m", "", 0)

		if _, err := c.Embed(context.Background(), []string{"a", "b"}); err == nil || errors.Is(err, embed.ErrRefused) != x.refused {
			t.Errorf("%s: %v", name, err)
		}
		srv.Close()
	}

	for _, bad := range [][2]string{{"localhost:1", "m"}, {"ftp://x", "m"}, {"http://x", ""}} {
		if _, err := embed.New(bad[0], bad[1], "", 0); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}

package agentapi_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/agentapi"
)

func TestClientMovesToAServerThatAnswers(t *testing.T) {
	st, srv, _ := setup(t, "secret")
	in := put(t, st)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer busy.Close()

	c := &agentapi.Client{Base: gone.URL + ", " + busy.URL + "/," + srv.URL, Token: "secret"}
	for range 2 {
		if err := c.Claim(ctx, "a1", string(in.DatabaseID)); err != nil {
			t.Fatal(err)
		}
	}

	if err := (&agentapi.Client{Base: gone.URL + "," + busy.URL, Token: "secret"}).Claim(ctx, "a1", string(in.DatabaseID)); err == nil {
		t.Fatal("nothing answered, yet no error")
	}
}

// Exports go to the server that keeps them, not to a gateway.
func TestClientUploadsToTheServerThatKeepsExports(t *testing.T) {
	_, gateway, _ := setup(t, "secret")
	var got string
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			b, _ := io.ReadAll(r.Body)
			got = r.URL.Path + " " + string(b)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer control.Close()

	c := &agentapi.Client{Base: gateway.URL + "," + control.URL, Token: "secret"}
	if err := c.Upload(ctx, "a1", "op1", io.MultiReader(strings.NewReader("archive"))); err != nil || got != "/agent/v1/ops/op1/artifact archive" {
		t.Fatalf("%v %q", err, got)
	}
}

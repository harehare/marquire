package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
)

// concepts is an embeddings API that knows two subjects, and refuses any batch with "poison" in it.
func concepts(t *testing.T, down *atomic.Bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&in)

		if down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}

		data := []map[string]any{}

		for i, s := range in.Input {
			if strings.Contains(s, "poison") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			v := []float64{0, 0, 0.1}

			for word, axis := range map[string]int{"car": 0, "automobile": 0, "soup": 1, "broth": 1} {
				if strings.Contains(strings.ToLower(s), word) {
					v[axis] = 1
				}
			}
			data = append(data, map[string]any{"index": i, "embedding": v})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestRealMqdbSemanticSearch(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	var down atomic.Bool

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, EmbedURL: concepts(t, &down).URL, EmbedModel: "concepts"})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)
	c := client.New(srv.URL, tok)
	on := true

	db, err := c.CreateDatabaseWith(ctx, client.DatabaseSpec{Name: "docs", Config: &client.DatabaseConfig{SemanticSearch: &on}})
	if err != nil {
		t.Fatal(err)
	}

	put := func(path, text string) {
		t.Helper()

		if err := c.PutDocument(ctx, db.ID, path, text); err != nil {
			t.Fatal(err)
		}
	}
	search := func(words string) (semantic bool, paths string) {
		t.Helper()

		code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+db.ID+"/search", fmt.Sprintf(`{"query":%q,"limit":2}`, words))

		var out struct {
			Items    []client.SearchHit
			Semantic bool
		}
		if err := json.Unmarshal([]byte(body), &out); code != 200 || err != nil {
			t.Fatalf("%d %s", code, body)
		}

		for _, h := range out.Items {
			paths += h.Path + " "
		}

		return out.Semantic, paths
	}
	first := func(words, want string) {
		t.Helper()

		var semantic bool

		var paths string

		for range 100 {
			if semantic, paths = search(words); semantic && strings.HasPrefix(paths, want+" ") {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("search %q: %q (semantic %v), want %s first", words, paths, semantic, want)
	}

	put("poison.md", "poison\n")
	put("garage.md", "An automobile needs fuel.\n")
	put("kitchen.md", "Broth takes an hour.\n")
	first("car", "garage.md")
	first("soup", "kitchen.md")

	// An edit is seen, and what it replaced is not.
	put("garage.md", "Broth again.\n")
	put("street.md", "My automobile.\n")
	first("car", "street.md")

	// The words still work while the API does not.
	down.Store(true)

	if semantic, paths := search("fuel OR broth"); semantic {
		t.Fatalf("semantic without an API: %s", paths)
	}

	if _, paths := search("hour"); !strings.HasPrefix(paths, "kitchen.md ") {
		t.Fatalf("by word: %q", paths)
	}

	br, err := c.Branch(ctx, db.ID, "try", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if br.Config.SemanticSearch != nil && *br.Config.SemanticSearch {
		t.Fatal("a branch sends its documents too")
	}
}

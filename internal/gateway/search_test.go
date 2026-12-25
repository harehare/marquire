package gateway_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/gateway"
)

const oneHit = `[{"path":"a.md","section":"a","block_type":"code","content":"x","depth":0,"lang":null,"pre":3,"score":1.5}]`

func (r *rig) answers(status int, body string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.reply = func(string) (int, string) { return status, body }
}

func TestSearchQuotesTheWordsAndReturnsTheHits(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.answers(200, oneHit)

	code, body, hdr := r.post(r.path("search"), r.tok(gen.DbRead), `{"query":" it's 5% ","limit":3}`)

	var out struct{ Items []gateway.SearchHit }
	if err := json.Unmarshal([]byte(body), &out); code != 200 || err != nil || hdr.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s %v", code, body, err)
	}

	if len(out.Items) != 1 || out.Items[0] != (gateway.SearchHit{Path: "a.md", Section: "a", BlockType: "code", Content: "x", Pre: 3, Score: 1.5}) {
		t.Fatalf("%+v", out.Items)
	}

	_, bodies := r.seenCopy()

	var sent struct{ Query string }
	if err := json.Unmarshal([]byte(bodies[0]), &sent); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"match(b.content, 'it''s 5%')", `LIKE '%it''s 5\%%' ESCAPE '\'`, "LIMIT 3"} {
		if !strings.Contains(sent.Query, want) {
			t.Errorf("%q is not in %s", want, sent.Query)
		}
	}
}

func TestSearchWithNoMatchIsAnEmptyList(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.answers(200, `[]`)

	if code, body, _ := r.post(r.path("search"), r.tok(gen.DbRead), `{"query":"x"}`); code != 200 || strings.TrimSpace(body) != `{"items":[],"semantic":false}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestSearchOnlyReadsWhateverTheTokenMayDo(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.answers(200, `[]`)

	if code, body, _ := r.post(r.path("search"), r.tok(gen.DbRead, gen.DbWrite, gen.DbAdmin), `{"query":"x"}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}

	seen, _ := r.seenCopy()
	if got, want := seen[0].Get("Authorization"), "Bearer "+datakey.Derive("instance-key", datakey.Reader); got != want {
		t.Fatalf("key %q, want the reader's", got)
	}

	if code, _, _ := r.post(r.path("search"), r.tok(gen.DbWrite), `{"query":"x"}`); code != http.StatusForbidden {
		t.Fatalf("a token that may not read: %d", code)
	}
}

func TestSearchRefusesWhatItCannotRun(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	for _, body := range []string{``, `[]`, `{"query":"  "}`, `{"query":"x","limit":0}`, `{"query":"x","limit":1001}`, `{"query":"x","sort":"a"}`,
		fmt.Sprintf(`{"query":%q}`, strings.Repeat("あ", 1001))} {
		if code, _, _ := r.post(r.path("search"), r.tok(gen.DbRead), body); code != http.StatusBadRequest {
			t.Errorf("%.40s: %d, want 400", body, code)
		}
	}

	if _, bodies := r.seenCopy(); len(bodies) != 0 {
		t.Fatalf("the database was asked: %v", bodies)
	}
}

func TestSearchPassesOnWhatTheDatabaseRefuses(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.answers(400, `{"error":"no such column"}`)

	if code, body, _ := r.post(r.path("search"), r.tok(gen.DbRead), `{"query":"x"}`); code != 400 || !strings.Contains(body, "no such column") {
		t.Fatalf("%d %s", code, body)
	}
}

package gateway_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/gateway"
)

func TestDocumentsAreListedByPageAndQuoted(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.answers(200, `[{"path":"a.md","title":"A","tags":null},{"path":"b.md","title":null,"tags":null},{"path":"c.md","title":null,"tags":null}]`)

	// A token that may write still only reads here.
	code, body, _ := r.do("GET", r.path("documents")+"?limit=2&after="+url.QueryEscape("a'b")+"&prefix="+url.QueryEscape("5%_"), r.tok(gen.DbRead, gen.DbWrite), "")

	var out struct {
		Items     []gateway.DocumentInfo
		NextAfter string `json:"next_after"`
	}
	if err := json.Unmarshal([]byte(body), &out); code != 200 || err != nil || len(out.Items) != 2 || out.Items[0].Title != "A" || out.NextAfter != "b.md" {
		t.Fatalf("%d %s %v", code, body, err)
	}

	_, bodies := r.seenCopy()

	var sent struct{ Query string }
	_ = json.Unmarshal([]byte(bodies[0]), &sent)

	for _, want := range []string{`LIKE '5\%\_%' ESCAPE '\'`, "path > 'a''b'", "LIMIT 3"} {
		if !strings.Contains(sent.Query, want) {
			t.Errorf("%q is not in %s", want, sent.Query)
		}
	}

	r.answers(200, `[]`)

	if code, body, _ := r.do("GET", r.path("documents"), r.tok(gen.DbRead), ""); code != 200 || strings.TrimSpace(body) != `{"items":[]}` {
		t.Fatalf("none: %d %s", code, body)
	}

	for _, q := range []string{"?limit=0", "?limit=1001", "?limit=x", "?prefix=%ff"} {
		if code, _, _ := r.do("GET", r.path("documents")+q, r.tok(gen.DbRead), ""); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}

	if code, _, _ := r.do("GET", r.path("documents"), r.tok(), ""); code != 403 {
		t.Errorf("without a scope: %d", code)
	}
}

func TestADocumentIsReadAsMarkdown(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.mu.Lock()
	r.reply = func(q string) (int, string) {
		if strings.Contains(q, "export_markdown(7)") {
			return 200, `[{"markdown":"# It"}]`
		}

		if strings.Contains(q, "it''s.md") {
			return 200, `[{"id":7}]`
		}

		return 200, `[]`
	}
	r.mu.Unlock()

	if code, body, _ := r.do("GET", r.path("documents/content")+"?path="+url.QueryEscape("it's.md"), r.tok(gen.DbRead), ""); code != 200 || strings.TrimSpace(body) != `{"content":"# It","path":"it's.md"}` {
		t.Fatalf("%d %s", code, body)
	}

	if code, body, _ := r.do("GET", r.path("documents/content")+"?path=none.md", r.tok(gen.DbRead), ""); code != 404 || !strings.Contains(body, "document-not-found") {
		t.Fatalf("%d %s", code, body)
	}

	if code, _, _ := r.do("GET", r.path("documents/content"), r.tok(gen.DbRead), ""); code != 400 {
		t.Fatalf("without a path: %d", code)
	}
}

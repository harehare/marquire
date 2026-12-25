package apidocs_test

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/harehare/marquire/api"
	"github.com/harehare/marquire/internal/apidocs"
)

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))

	return rec
}

// Every operation in the real document is on the page, with its anchor and its path.
func TestEveryOperationIsDocumented(t *testing.T) {
	page, err := apidocs.Render(api.Spec)
	if err != nil {
		t.Fatal(err)
	}

	doc, err := openapi3.NewLoader().LoadFromData(api.Spec)
	if err != nil {
		t.Fatal(err)
	}
	n := 0

	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			n++

			if !strings.Contains(string(page), `id="`+op.OperationID+`"`) {
				t.Errorf("%s %s (%s) is not on the page", method, path, op.OperationID)
			}
		}
	}

	for name := range doc.Components.Schemas {
		if !strings.Contains(string(page), `id="schema-`+name+`"`) {
			t.Errorf("schema %s is not on the page", name)
		}
	}

	if n < 50 {
		t.Fatalf("only %d operations: is the document read?", n)
	}

	for _, want := range []string{"createDatabase", "/sessions", "/oauth/{provider}/callback", "Querying a database", "X-Marquire-Cold-Start", "public"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("page lacks %q", want)
		}
	}

	if n := strings.Count(string(page), "<script"); n != 1 || !strings.Contains(string(page), `<script src="/api/app.js" defer></script>`) {
		t.Errorf("%d scripts: only our own file is allowed", n)
	}
}

// Text from the document is escaped: a description cannot add markup to the page.
func TestDescriptionsAreEscaped(t *testing.T) {
	spec := `openapi: 3.0.3
info: {title: T, version: "1", description: "<script>alert(1)</script>"}
paths:
  /x:
    get:
      operationId: x
      summary: '"><img src=x onerror=alert(1)>'
      responses: {'200': {description: ok}}
`

	page, err := apidocs.Render([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(page), "<script>alert") || strings.Contains(string(page), "<img src=x") {
		t.Fatalf("unescaped markup in the page")
	}
}

func TestHandlerServesThePageStyleAndDocument(t *testing.T) {
	h, err := apidocs.Handler(api.Spec)
	if err != nil {
		t.Fatal(err)
	}

	for path, ct := range map[string]string{"/api": "text/html", "/api/style.css": "text/css", "/api/app.js": "text/javascript", "/v1/openapi.yaml": "application/yaml"} {
		rec := get(t, h, path)
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), ct) {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Header().Get("Content-Type"))
		}

		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "script-src 'self';") || strings.Contains(csp, "unsafe") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: policy %q", path, csp)
		}
	}

	if rec := get(t, h, "/v1/openapi.yaml"); rec.Body.String() != string(api.Spec) {
		t.Error("the served document differs from the embedded one")
	}

	if rec := httptest.NewRecorder(); true {
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api", nil))

		if rec.Code == 200 {
			t.Error("only GET")
		}
	}
}

func TestRenderRejectsAnInvalidDocument(t *testing.T) {
	if _, err := apidocs.Render([]byte("not: [an, openapi")); err == nil {
		t.Fatal("expected an error")
	}
}

// article is the part of the page about one operation.
func article(t *testing.T, id string) string {
	t.Helper()

	page, err := apidocs.Render(api.Spec)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(page), `<article id="`+id+`">`)
	if !ok {
		t.Fatalf("no %s", id)
	}
	out, _, _ := strings.Cut(rest, "</article>")

	return html.UnescapeString(out)
}

func TestExamplesAreCompleteRequests(t *testing.T) {
	for id, want := range map[string][]string{
		"createDatabase": {`curl -s -X POST "$MARQUIRE_URL/v1/databases"`, `Idempotency-Key: $(uuidgen)`, `-d '{"name":"docs"}'`, `crypto.randomUUID()`, `json={"name": "docs"}`, "import uuid"},
		"updateDatabase": {`/v1/databases/DATABASE_ID`, `If-Match: "1"`},
		"querySql":       {`{"query":"SELECT path FROM documents LIMIT 10"}`},
		"deleteDocument": {`/documents?path=PATH`, "requests.delete("},
		"revokeToken":    {"TOKEN_ID", "console.log(res.status);", "print(res.status_code)"},
		"downloadBackup": {"-o backup.tar.gz", "res.content"},
	} {
		got := article(t, id)
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s lacks %q in\n%s", id, w, got)
			}
		}
	}

	if got := article(t, "mergeBranch"); strings.Contains(got, "bypass_review\":") {
		t.Error("the example skips the review")
	}

	if got := article(t, "getStatus"); strings.Contains(got, "MARQUIRE_TOKEN") {
		t.Error("a public operation needs no token")
	}

	if got := article(t, "startOAuth"); strings.Contains(got, "<details") {
		t.Error("a redirect for a browser has no example")
	}
}

func TestOnlyReadsCanBeTried(t *testing.T) {
	page, err := apidocs.Render(api.Spec)
	if err != nil {
		t.Fatal(err)
	}
	tried := 0

	for _, a := range strings.Split(string(page), "<article ")[1:] {
		if strings.Contains(a, `class="try"`) {
			tried++

			if !strings.Contains(a, `<h3><span class="m get">`) {
				t.Errorf("not a read: %.60s", a)
			}
		}
	}

	if tried < 30 {
		t.Errorf("only %d can be tried", tried)
	}

	for _, id := range []string{"downloadBackup", "finishOAuth"} {
		if strings.Contains(article(t, id), `class="try"`) {
			t.Errorf("%s does not answer with JSON", id)
		}
	}
}

func TestBackticksAreCode(t *testing.T) {
	page, err := apidocs.Render([]byte("openapi: 3.0.3\ninfo: {title: T, version: '1'}\npaths:\n  /x:\n    get:\n      operationId: x\n      summary: 'Use `<b>` here, not ` alone'\n      description: 'Needs `<i>`'\n      responses: {'200': {description: ok}}\n"))
	if err != nil {
		t.Fatal(err)
	}

	if s := string(page); !strings.Contains(s, "Needs <code>&lt;i&gt;</code>") || strings.Contains(s, "<b>") {
		t.Fatal("backticks or escaping")
	}
}

// What an example sends is what the document accepts.
func TestExampleBodiesMatchTheirSchemas(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(api.Spec)
	if err != nil {
		t.Fatal(err)
	}
	body := regexp.MustCompile(`(?s)-d '(.*?)'</code>`)
	page, err := apidocs.Render(api.Spec)
	if err != nil {
		t.Fatal(err)
	}
	articles := map[string]string{}

	for _, a := range strings.Split(string(page), `<article id="`)[1:] {
		id, rest, _ := strings.Cut(a, `"`)
		articles[id] = strings.ReplaceAll(html.UnescapeString(rest), `'\''`, "\u2019")
	}

	for _, item := range doc.Paths.Map() {
		for _, op := range item.Operations() {
			if op.RequestBody == nil || op.RequestBody.Value.Content.Get("application/json") == nil {
				continue
			}
			m := body.FindStringSubmatch(articles[op.OperationID])
			if m == nil {
				t.Errorf("%s: no body in the example", op.OperationID)
				continue
			}
			var v any
			if err := json.Unmarshal([]byte(m[1]), &v); err != nil {
				t.Errorf("%s: %v in %s", op.OperationID, err, m[1])
				continue
			}

			if err := op.RequestBody.Value.Content.Get("application/json").Schema.Value.VisitJSON(v); err != nil {
				t.Errorf("%s: %s: %.200v", op.OperationID, m[1], err)
			}
		}
	}
}

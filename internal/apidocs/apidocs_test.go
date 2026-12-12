package apidocs_test

import (
	"net/http"
	"net/http/httptest"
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

	if strings.Contains(string(page), "<script") {
		t.Error("the page must not need script")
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

	for path, ct := range map[string]string{"/api": "text/html", "/api/style.css": "text/css", "/v1/openapi.yaml": "application/yaml"} {
		rec := get(t, h, path)
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), ct) {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Header().Get("Content-Type"))
		}

		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "script-src") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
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

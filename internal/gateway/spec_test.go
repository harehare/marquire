package gateway_test

import (
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/harehare/marquire/api"
)

// The data API is not generated from the OpenAPI document, so this keeps the two from drifting.
func TestDataRoutesAreDocumented(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(api.Spec)
	if err != nil {
		t.Fatal(err)
	}

	if err := doc.Validate(ctx); err != nil {
		t.Fatal(err)
	}

	for path, methods := range map[string][]string{
		"/databases/{id}/sql": {"POST"}, "/databases/{id}/sql/batch": {"POST"}, "/databases/{id}/sql/transaction": {"POST"},
		"/databases/{id}/search": {"POST"}, "/search": {"POST"},
		"/databases/{id}/documents/history": {"GET", "DELETE"}, "/databases/{id}/documents/deleted": {"GET"}, "/databases/{id}/documents/restore": {"POST"}, "/databases/{id}/documents": {"PUT", "DELETE"}, "/databases/{id}/import": {"POST"},
	} {
		item := doc.Paths.Value(path)
		for _, m := range methods {
			if item == nil || item.GetOperation(m) == nil {
				t.Errorf("%s %s is not in api/openapi.yaml", m, path)
			}
		}
	}
}

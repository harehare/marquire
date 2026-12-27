package mcpserver

import (
	"slices"
	"testing"
)

// A client may skip asking about a tool that says it only reads, so none that writes may say so.
func TestOnlyToolsThatReadSayTheyDo(t *testing.T) {
	writers := []string{"create_branch", "put_document", "delete_document", "restore_document", "query_sql"}

	for _, write := range []bool{false, true} {
		for _, tool := range New(nil, Options{Write: write}).tools() {
			if want := !write || !slices.Contains(writers, tool.Name); tool.Annotations.ReadOnly != want {
				t.Errorf("write=%v: %s has readOnlyHint %v", write, tool.Name, tool.Annotations.ReadOnly)
			}
		}
	}
}

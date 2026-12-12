package handler_test

import (
	"testing"

	"github.com/harehare/marquire/internal/api/handler"
)

// A service with nowhere to copy to does not let anyone believe their database is replicated.
func TestReplicationIsRefusedWithoutADestination(t *testing.T) {
	e := newEnv(t, func(c *handler.Config) { c.NoReplication = true })
	tok := e.verifiedUser("replica@example.com").Token

	create := func(on bool, key string) int {
		return e.do("POST", "/databases", tok, map[string]any{"name": "docs", "config": map[string]any{"replicated": on}}, "Idempotency-Key", key).Status
	}

	if code := create(true, "k-replica-0001"); code != 422 {
		t.Fatalf("create replicated: %d", code)
	}

	if code := create(false, "k-replica-0002"); code != 202 {
		t.Fatalf("create without: %d", code)
	}
}

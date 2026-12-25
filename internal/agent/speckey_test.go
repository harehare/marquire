package agent

import (
	"testing"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/store"
)

// A setting that is the control plane's, not the process's, must not restart a running database.
func TestSpecKeyIgnoresWhatTheProcessDoesNotUse(t *testing.T) {
	timeout, never := 30, 0
	base := agentapi.Instance{MqdbVersion: "0.5.0", Config: store.DatabaseConfig{TimeoutS: &timeout}}
	same := base
	yes := true
	same.Config.Replicated = &yes
	same.Config.IdleAfterS = &never
	same.Config.SearchLog = &yes

	if specKey(base) != specKey(same) {
		t.Fatal("replication, the idle time or the search log restarted the database")
	}

	slower := 60
	other := base
	other.Config.TimeoutS = &slower

	if specKey(base) == specKey(other) {
		t.Fatal("a change of the timeout did not restart it")
	}

	newer := base
	newer.MqdbVersion = "0.5.1"

	if specKey(base) == specKey(newer) {
		t.Fatal("a new mq-db version did not restart it")
	}
}

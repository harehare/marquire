//go:build unix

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
	same.Config.Protected, same.Config.RequireReview, same.Config.ReviewByAdmins = &yes, &yes, &yes

	if specKey(mqdb{}, base) != specKey(mqdb{}, same) {
		t.Fatal("a setting the process is not started with restarted it")
	}

	slower := 60
	other := base
	other.Config.TimeoutS = &slower

	if specKey(mqdb{}, base) == specKey(mqdb{}, other) {
		t.Fatal("a change of the timeout did not restart it")
	}

	newer := base
	newer.MqdbVersion = "0.5.1"

	if specKey(mqdb{}, base) == specKey(mqdb{}, newer) {
		t.Fatal("a new mq-db version did not restart it")
	}
}

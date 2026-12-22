//go:build unix

package agent

import (
	"slices"
	"testing"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/store"
)

func TestQueryLimits(t *testing.T) {
	own := func(s int) store.DatabaseConfig { return store.DatabaseConfig{TimeoutS: &s} }
	free := &agentapi.Limits{MemoryBytes: 256 << 20, CPUs: 0.5, QueryTimeoutS: 10}

	for name, c := range map[string]struct {
		in   agentapi.Instance
		want []string
	}{
		"no limits":            {agentapi.Instance{}, nil},
		"the database's own":   {agentapi.Instance{Config: own(3)}, []string{"--timeout", "3"}},
		"the plan's":           {agentapi.Instance{Limits: free}, []string{"--timeout", "10", "--max-concurrent-queries", "4", "--max-intermediate-rows", "1048576"}},
		"shorter than allowed": {agentapi.Instance{Limits: free, Config: own(3)}, []string{"--timeout", "3", "--max-concurrent-queries", "4", "--max-intermediate-rows", "1048576"}},
		"not longer":           {agentapi.Instance{Limits: free, Config: own(300)}, []string{"--timeout", "10", "--max-concurrent-queries", "4", "--max-intermediate-rows", "1048576"}},
	} {
		if got := queryLimits(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

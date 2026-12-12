package store_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func TestPlace(t *testing.T) {
	now := time.Now()
	agent := func(id string, free int64, n, max int) store.Agent {
		return store.Agent{ID: id, LastSeen: now, FreeBytes: free, Databases: n, MaxDatabases: max}
	}
	lost := agent("lost", 1000, 0, 0)
	lost.LastSeen = now.Add(-time.Hour)

	for name, c := range map[string]struct {
		agents []store.Agent
		from   string
		want   string
	}{
		"none":                         {nil, "", ""},
		"the roomiest":                 {[]store.Agent{agent("a", 10, 0, 0), agent("b", 20, 0, 0)}, "", "b"},
		"by disk for each database":    {[]store.Agent{agent("a", 100, 1, 0), agent("b", 200, 9, 0)}, "", "a"},
		"equal ones by name":           {[]store.Agent{agent("b", 10, 0, 0), agent("a", 10, 0, 0)}, "", "a"},
		"not a full one":               {[]store.Agent{agent("a", 100, 2, 2), agent("b", 1, 0, 0)}, "", "b"},
		"not a lost one":               {[]store.Agent{lost, agent("b", 1, 0, 0)}, "", "b"},
		"not where it is":              {[]store.Agent{agent("a", 100, 0, 0), agent("b", 1, 0, 0)}, "a", "b"},
		"one that has not said is fit": {[]store.Agent{agent("a", -1, 0, 0)}, "", "a"},
	} {
		if got := store.Place(c.agents, c.from, now); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

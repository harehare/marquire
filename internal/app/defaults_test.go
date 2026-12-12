package app_test

import (
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/app"
)

// The fake stands in for real databases, so it is chosen unasked only for a service running for
// local use.
func TestFakeProvisionerIsOnlyADefaultForLocalUse(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no mq-db to be found

	for name, c := range map[string]struct {
		s    app.Settings
		fake bool
	}{
		"nothing set":         {app.Settings{}, true},
		"localhost":           {app.Settings{Addr: "localhost:8080"}, true},
		"ipv6 loopback":       {app.Settings{Addr: "[::1]:8080"}, true},
		"all interfaces":      {app.Settings{Addr: "0.0.0.0:8080"}, false},
		"empty host":          {app.Settings{Addr: ":8080"}, false},
		"public url":          {app.Settings{PublicURL: "https://marquire.example.com"}, false},
		"postgres":            {app.Settings{DBURL: "postgres://db/marquire"}, false},
		"agent run elsewhere": {app.Settings{NoAgent: true}, false},
		"asked for":           {app.Settings{Addr: "0.0.0.0:8080", ProvisionerURL: "fake:plane"}, true},
	} {
		got := c.s.Defaults().ProvisionerURL
		if strings.HasPrefix(got, "fake:") != c.fake {
			t.Errorf("%s: provisioner = %q, want fake = %v", name, got, c.fake)
		}
	}
}

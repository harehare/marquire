package sqlstore

import (
	"net/url"
	"testing"
)

func TestPoolConns(t *testing.T) {
	for raw, want := range map[string]struct {
		conns int
		rest  string
	}{
		"postgres://u:p%40ss@h/db":                             {defaultPoolConns, "postgres://u:p%40ss@h/db"},
		"postgres://u:p%40ss@h/db?pool_max_conns=50":           {50, "postgres://u:p%40ss@h/db"},
		"postgres://u:p@h/db?pool_max_conns=5&sslmode=disable": {5, "postgres://u:p@h/db?sslmode=disable"},
		"postgres://u:p@h/db?pool_max_conns=1":                 {},
		"postgres://u:p@h/db?pool_max_conns=many":              {},
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}

		conns, rest, err := poolConns(u)
		if conns != want.conns || rest != want.rest || (err != nil) != (want.conns == 0) {
			t.Errorf("%s: %d %q %v", raw, conns, rest, err)
		}
	}
}

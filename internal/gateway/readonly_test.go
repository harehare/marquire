package gateway_test

import (
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/gateway"
)

func TestARequestCanAskToOnlyRead(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	admin := r.tok(gen.DbRead, gen.DbWrite, gen.DbAdmin)
	reader := "Bearer " + datakey.Derive("instance-key", datakey.Reader)

	for path, body := range map[string]string{
		"sql":             `{"query":"DELETE FROM documents"}`,
		"sql/batch":       `{"queries":["DELETE FROM documents"]}`,
		"sql/transaction": `{"statements":["DELETE FROM documents"]}`,
	} {
		// Whatever is not plainly a no is a yes.
		for value, reads := range map[string]bool{"true": true, "1": true, "ture": true, "false": false, "": false} {
			r.do("POST", r.path(path), admin, body, gateway.ReadOnlyHeader, value)

			if got := r.lastKey() == reader; got != reads {
				t.Errorf("%s with %q: the reader's key was used: %v, want %v", path, value, got, reads)
			}
		}
	}
}

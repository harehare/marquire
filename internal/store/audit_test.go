package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func chain(n int) []store.AuditEvent {
	var out []store.AuditEvent

	prev := ""
	for i := 1; i <= n; i++ {
		e := store.AuditEvent{Seq: int64(i), At: time.Unix(int64(i), 0), OrgID: "o", Actor: "u", Action: "token.create", Target: "tokens/x", Detail: "d", PrevHash: prev}
		e.Hash = store.AuditHash(e)
		prev = e.Hash
		out = append(out, e)
	}

	return out
}

func TestVerifyAuditDetectsEveryKindOfTampering(t *testing.T) {
	if _, err := store.VerifyAudit("", 0, chain(5)); err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		edit func([]store.AuditEvent) []store.AuditEvent
		want string
	}{
		"changed field": {func(e []store.AuditEvent) []store.AuditEvent { e[2].Actor = "someone-else"; return e }, "entry 3 was modified"},
		"changed time":  {func(e []store.AuditEvent) []store.AuditEvent { e[1].At = e[1].At.Add(time.Second); return e }, "entry 2 was modified"},
		"removed entry": {func(e []store.AuditEvent) []store.AuditEvent { return append(e[:2], e[3:]...) }, "missing or reordered"},
		"reordered":     {func(e []store.AuditEvent) []store.AuditEvent { e[1], e[2] = e[2], e[1]; return e }, "missing or reordered"},
		"rehashed after editing": {func(e []store.AuditEvent) []store.AuditEvent {
			e[1].Detail = "forged"
			e[1].Hash = store.AuditHash(e[1])

			return e
		}, "entry 3 does not continue the chain"},
		"truncated head": {func(e []store.AuditEvent) []store.AuditEvent { return e[1:] }, "missing or reordered"},
	}
	for name, c := range cases {
		_, err := store.VerifyAudit("", 0, c.edit(chain(5)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

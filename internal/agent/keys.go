package agent

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/datakey"
)

// accepted is every full key the instance must accept now, with the suffix its entries carry in
// the keys file ("" for the current key).
func accepted(in agentapi.Instance) []struct{ suffix, key string } {
	var out []struct{ suffix, key string }
	for _, k := range []struct{ suffix, key string }{{"", in.DataKey}, {"-next", in.NextDataKey}, {"-prev", in.PrevDataKey}} {
		if k.key != "" {
			out = append(out, k)
		}
	}

	return out
}

// secrets is everything that must never appear in a log: each full key and what is derived from it.
func secrets(in agentapi.Instance) []string {
	var out []string
	for _, k := range accepted(in) {
		out = append(out, k.key)
		for _, t := range datakey.Tiers {
			out = append(out, datakey.Derive(k.key, t))
		}
	}

	return out
}

// keysFingerprint changes exactly when the set of accepted keys does.
func keysFingerprint(in agentapi.Instance) string {
	b, _ := json.Marshal(secrets(in))
	return datakey.Hash(string(b))
}

// reloadKeys makes a running server accept exactly the keys of in, without restarting it, and
// checks that the added keys work and the removed ones do not. An error means the caller should
// restart it.
func (p *proc) reloadKeys(storePath string, in agentapi.Instance, wait time.Duration) error {
	if err := p.engine.replaceKeys(storePath, in, p.cmd.Process); err != nil {
		return err
	}

	now := map[string]bool{}
	for _, k := range accepted(in) {
		now[k.key] = true
	}
	want := map[string]bool{} // key -> must work

	for _, k := range p.keys {
		if !now[k] {
			want[k] = false
		}
	}

	for k := range now {
		want[k] = true
	}
	deadline := time.Now().Add(wait)

	for {
		if p.keysApplied(want) {
			p.keys = keyList(in)
			p.fp = keysFingerprint(in)
			p.tail.setSecrets(secrets(in))

			return nil
		}

		select {
		case <-p.done:
			return errExited
		case <-time.After(50 * time.Millisecond):
		}

		if time.Now().After(deadline) {
			return errReloadTimeout
		}
	}
}

func keyList(in agentapi.Instance) []string {
	var out []string
	for _, k := range accepted(in) {
		out = append(out, k.key)
	}

	return out
}

func (p *proc) keysApplied(want map[string]bool) bool {
	for key, ok := range want {
		if got, err := p.engine.accepts(p.at, key); err != nil || got != ok {
			return false
		}
	}

	return true
}

var (
	errExited        = errors.New("the server exited while reloading keys")
	errReloadTimeout = errors.New("the server did not apply the new keys in time")
)

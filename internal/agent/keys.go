package agent

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"syscall"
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

// writeKeysFile lists the accepted keys by hash, so the file reveals none of them: the instance's
// own key with every scope, and the keys derived from it. It lives beside the store, outside the
// directory mq-db runs in.
func writeKeysFile(dir string, in agentapi.Instance) (string, error) {
	type entry struct {
		ID     string   `json:"id"`
		SHA256 string   `json:"sha256"`
		Scopes []string `json:"scopes"`
	}
	var keys []entry

	for _, k := range accepted(in) {
		for _, t := range append([]datakey.Tier{datakey.Admin}, datakey.Tiers...) {
			keys = append(keys, entry{string(t) + k.suffix, datakey.Hash(datakey.Derive(k.key, t)), t.Scopes()})
		}
	}

	b, err := json.Marshal(map[string]any{"keys": keys})
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "keys.json")

	return path, writeFileAtomic(path, b)
}

// reloadKeys makes a running mq-db accept exactly the keys of in, without restarting it: it
// rewrites the keys file, sends SIGHUP and then checks, with each key's monitor key, that the
// added keys work and the removed ones do not. An error means the caller should restart it.
func (p *proc) reloadKeys(dir string, in agentapi.Instance, wait time.Duration) error {
	if _, err := writeKeysFile(dir, in); err != nil {
		return err
	}

	if err := p.cmd.Process.Signal(sighup); err != nil {
		return err
	}

	now := map[string]bool{}
	for _, k := range accepted(in) {
		now[k.key] = true
	}
	want := map[string]bool{} // monitor key -> must work

	for _, k := range p.keys {
		if !now[k] {
			want[datakey.Derive(k, datakey.Monitor)] = false
		}
	}

	for k := range now {
		want[datakey.Derive(k, datakey.Monitor)] = true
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
	c := &http.Client{Timeout: 2 * time.Second}

	for key, ok := range want {
		req, err := http.NewRequest("GET", "http://"+p.addr+"/version", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+key)

		res, err := c.Do(req)
		if err != nil {
			return false
		}
		res.Body.Close()

		if (res.StatusCode == 200) != ok {
			return false
		}
	}

	return true
}

var (
	sighup           = syscall.SIGHUP
	errExited        = errors.New("mq-db exited while reloading keys")
	errReloadTimeout = errors.New("mq-db did not apply the new keys in time")
)

//go:build unix

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
)

// mqdb is the mq-db engine. Its branches are in mqdb_branch.go.
type mqdb struct{ runner }

var (
	_ engine      = mqdb{}
	_ pointInTime = mqdb{}
	_ compactor   = mqdb{}
	_ brancher    = mqdb{}
)

func (mqdb) name() string      { return "mq-db" }
func (mqdb) storeFile() string { return "store.mq-db" }

// create indexes an empty directory, and turns on the write-ahead log. The tokenizer is fixed
// here: with no files to detect Japanese or Chinese in, mq-db would split on spaces only.
func (m mqdb) create(ctx context.Context, store string) error {
	dir := filepath.Dir(store)
	if err := os.MkdirAll(filepath.Join(dir, "empty"), 0o700); err != nil {
		return err
	}

	if out, err := m.run(ctx, sandbox.Paths{}, dir, "index", "--tokenizer", "bigram", "-o", store, "empty"); err != nil {
		_ = os.Remove(store)
		return fmt.Errorf("%w: %s", err, out)
	}

	if err := m.startLog(ctx, store); err != nil {
		m.a.Log.Warn("new store has no write-ahead log", "dir", dir, "error", err)
	}

	return nil
}

func (mqdb) hasLog(store string) bool { return exists(store + ".wal") }

func (m mqdb) startLog(ctx context.Context, store string) error {
	if out, err := m.run(ctx, sandbox.Paths{}, filepath.Dir(store), "wal", "enable", "--db", store); err != nil {
		return errors.New(out)
	}

	return nil
}

func (m mqdb) backup(ctx context.Context, store, to string) error {
	if out, err := m.run(ctx, sandbox.Paths{Write: []string{filepath.Dir(to)}}, filepath.Dir(store), "backup", "--db", store, "--to", to); err != nil {
		return fmt.Errorf("mq-db backup: %s", out)
	}

	return nil
}

func (m mqdb) archive(ctx context.Context, store, to string) error {
	if out, err := m.run(ctx, sandbox.Paths{Write: []string{to}}, filepath.Dir(store), "wal", "archive", "--db", store, "--to", to); err != nil {
		return fmt.Errorf("mq-db wal archive: %s", out)
	}

	return nil
}

func (m mqdb) restore(ctx context.Context, from, store, toTime string) error {
	_ = os.Remove(store + ".restoring") // an interrupted try

	args := []string{"restore", "--from", from, "--output", store}
	if toTime != "" {
		args = append(args, "--to-time", toTime)
	}

	out, err := m.run(ctx, sandbox.Paths{Write: []string{from}}, filepath.Dir(store), args...)
	switch {
	case err == nil:
		return nil
	case strings.Contains(out, "no base backup was taken before that point"):
		return rejectf("that time is before the backup was taken")
	}

	return fmt.Errorf("mq-db restore: %s", out)
}

// compact runs mq-db vacuum, which replaces the file at the end.
func (m mqdb) compact(ctx context.Context, store, base string) error {
	var grant sandbox.Paths
	if base != "" {
		grant.Read = []string{base}
	}

	if out, err := m.run(ctx, grant, filepath.Dir(store), "vacuum", "--db", store); err != nil {
		return fmt.Errorf("mq-db vacuum: %s", out)
	}

	return nil
}

func (mqdb) processConfig(c store.DatabaseConfig) store.DatabaseConfig {
	return store.DatabaseConfig{TimeoutS: c.TimeoutS, RateLimitRPS: c.RateLimitRPS}
}

func (mqdb) serve(store string, in agentapi.Instance, o serveOptions) ([]string, error) {
	// Port 0: mq-db picks a free port and reports it, so two instances cannot race for one.
	// --writable: a managed database is one its owner can put data into.
	args := []string{"serve", "--db", store, "--host", o.host, "--port", "0",
		"--writable", "--shutdown-timeout", strconv.Itoa(int(o.grace / time.Second))}
	// Keys are only in a file of hashes, never in argv or the environment.
	keys, err := writeKeysFile(filepath.Dir(store), in)
	if err != nil {
		return nil, err
	}

	args = append(args, "--keys-file", keys)
	if o.certFile != "" {
		args = append(args, "--tls-cert", o.certFile, "--tls-key", o.keyFile)
	}

	args = append(args, queryLimits(in)...)

	if in.Config.RateLimitRPS != nil {
		args = append(args, "--rate-limit", strconv.Itoa(*in.Config.RateLimitRPS))
	}

	return args, nil
}

// Bounds of what mq-db takes on at once, per core and per byte of memory it is given.
const (
	queriesPerCPU         = 8
	minConcurrentQueries  = 4
	memoryPerIntermediate = 256 // bytes of the memory limit for each row a join may build
)

// queryTimeout is how long one request may run, in seconds: the database's own setting, within
// what the plan allows. Zero is no limit.
func queryTimeout(in agentapi.Instance) int {
	most := 0
	if in.Limits != nil {
		most = in.Limits.QueryTimeoutS
	}

	if own := in.Config.TimeoutS; own != nil && (most == 0 || *own < most) {
		return *own
	}

	return most
}

// queryLimits are the arguments that keep one query from taking the whole database, or running
// for ever.
func queryLimits(in agentapi.Instance) []string {
	var args []string
	if s := queryTimeout(in); s > 0 {
		args = append(args, "--timeout", strconv.Itoa(s))
	}

	if l := in.Limits; l != nil {
		cpus := l.CPUs
		if cpus <= 0 {
			cpus = 1
		}
		args = append(args, "--max-concurrent-queries", strconv.Itoa(max(minConcurrentQueries, int(cpus*queriesPerCPU))))

		if l.MemoryBytes > 0 {
			args = append(args, "--max-intermediate-rows", strconv.FormatInt(l.MemoryBytes/memoryPerIntermediate, 10))
		}
	}

	return args
}

// listening reads the JSON line mq-db prints on stdout once it is bound.
func (mqdb) listening(line string) (string, bool) {
	var l struct {
		Event string `json:"event"`
		Addr  string `json:"addr"`
	}

	return l.Addr, json.Unmarshal([]byte(line), &l) == nil && l.Event == "listening"
}

// ready asks mq-db's readiness probe, which needs no key and turns 503 once it is shutting down.
func (mqdb) ready(ctx context.Context, at endpoint) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at.url()+"/health/ready", nil)
	if err != nil {
		return err
	}

	res, err := at.client(2 * time.Second).Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the readiness probe answered %d", res.StatusCode)
	}

	return nil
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

// replaceKeys rewrites the keys file, which mq-db reads again on SIGHUP.
func (mqdb) replaceKeys(store string, in agentapi.Instance, server *os.Process) error {
	if _, err := writeKeysFile(filepath.Dir(store), in); err != nil {
		return err
	}

	return server.Signal(syscall.SIGHUP)
}

// version asks /version, which the monitor key may read and which holds no data.
func (mqdb) version(at endpoint, key string, timeout time.Duration) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, at.url()+"/version", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+datakey.Derive(key, datakey.Monitor))

	return at.client(timeout).Do(req)
}

func (m mqdb) accepts(at endpoint, key string) (bool, error) {
	res, err := m.version(at, key, 2*time.Second)
	if err != nil {
		return false, err
	}
	res.Body.Close()

	return res.StatusCode == http.StatusOK, nil
}

func (m mqdb) measure(at endpoint, key string) (bytes, docs int64, err error) {
	res, err := m.version(at, key, 3*time.Second)
	if err != nil {
		return 0, 0, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("/version answered %d", res.StatusCode)
	}

	var v struct {
		StoreBytes *int64 `json:"store_bytes"`
		Documents  *int64 `json:"documents"`
	}
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		return 0, 0, err
	}

	if v.StoreBytes == nil || v.Documents == nil {
		return 0, 0, fmt.Errorf("/version has no size") // an mq-db that does not report it
	}

	return *v.StoreBytes, *v.Documents, nil
}

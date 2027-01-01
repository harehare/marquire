//go:build unix

package agent

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/cgroup"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
)

// engine is the database program behind an instance, at one installed version. It knows the
// program's arguments, output and files. When to run what, locks, markers, copies and confinement
// are the agent's. A store is named by its path, in a directory that is the instance's own. What
// only some programs can do is in pointInTime, compactor and brancher.
type engine interface {
	// name is what people are told failed or exited.
	name() string
	// storeFile is what the store is called in an instance's directory.
	storeFile() string
	// program is the executable; command prepares one confined run of it.
	program() string
	command(ctx context.Context, grant sandbox.Paths, limits cgroup.Limits, args ...string) (*exec.Cmd, *cgroup.Group, error)

	// create makes an empty store, with its log on if it can be.
	create(ctx context.Context, store string) error
	// backup writes a new base backup to the directory to.
	backup(ctx context.Context, store, to string) error
	// restore makes the store from a backup, as of toTime (RFC 3339) or the latest if empty. Only a
	// pointInTime engine is given a toTime.
	restore(ctx context.Context, from, store, toTime string) error

	// processConfig is what of c the server is started with: a change of it means a restart.
	processConfig(c store.DatabaseConfig) store.DatabaseConfig
	// serve writes what the server needs beside the store and returns its arguments.
	serve(store string, in agentapi.Instance, o serveOptions) ([]string, error)
	// listening reads the address the server is bound to from a line of its stdout or stderr.
	listening(line string) (addr string, ok bool)
	ready(ctx context.Context, at endpoint) error
	// replaceKeys makes a running server take up the keys of in, some time soon.
	replaceKeys(store string, in agentapi.Instance, server *os.Process) error
	// accepts says whether the server takes a full key, using only its monitor key.
	accepts(at endpoint, key string) (bool, error)
	measure(at endpoint, key string) (bytes, docs int64, err error)
}

// pointInTime is an engine with a log beside the store, so a backup can be brought forward.
type pointInTime interface {
	// hasLog and startLog are about that log. Nobody may have the store open.
	hasLog(store string) bool
	startLog(ctx context.Context, store string) error
	// archive adds the log since a base backup to it.
	archive(ctx context.Context, store, to string) error
}

// compactor is an engine whose stopped stores can be rewritten without their dead space.
type compactor interface {
	// compact leaves a store it fails on as it was. base is the store it shares pages with, or "":
	// the result has every page of its own.
	compact(ctx context.Context, store, base string) error
}

// brancher is an engine with copy-on-write branches. Except for branch and reset, which may read a
// base that is running, both stores are stopped.
type brancher interface {
	// branch makes the store to share the pages of base.
	branch(ctx context.Context, base, to string) error
	merge(ctx context.Context, branch, base string) (note string, err error)
	// revert undoes the newest merge. key names the attempt: the same one again undoes no other.
	revert(ctx context.Context, branch, base, key string) (note string, err error)
	// reset discards the branch's commits. base is "" if its store is not on this host.
	reset(ctx context.Context, branch, base string, toFork bool) error
}

// serveOptions is what a server is told besides what its instance says.
type serveOptions struct {
	host              string
	grace             time.Duration // to finish requests in when asked to stop
	certFile, keyFile string        // empty for no TLS
}

// endpoint is a running server as the agent reaches it.
type endpoint struct {
	addr      string      // host:port
	tls       *tls.Config // nil for plain text
	transport http.RoundTripper
}

func (e endpoint) url() string {
	if e.tls != nil {
		return "https://" + e.addr
	}

	return "http://" + e.addr
}

func (e endpoint) client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: e.transport, Timeout: timeout}
}

// rejection is a failure that trying again cannot mend.
type rejection string

func (r rejection) Error() string { return string(r) }

func rejectf(format string, args ...any) error { return rejection(fmt.Sprintf(format, args...)) }

// engine returns the program for a version, if it is installed. This is the one place that picks
// the kind of engine.
func (a *Agent) engine(version string) (engine, bool) {
	bin, ok := a.Binaries[version]
	if !ok {
		return nil, false
	}

	return mqdb{runner{a, bin}}, true
}

func (a *Agent) storePath(e engine, databaseID string) string {
	return filepath.Join(a.instDir(databaseID), e.storeFile())
}

// basePath is the store a copy-on-write branch reads shared pages from, or "".
func (a *Agent) basePath(e engine, databaseID string) string {
	if base := a.cowBase(databaseID); base != "" {
		return a.storePath(e, base)
	}

	return ""
}

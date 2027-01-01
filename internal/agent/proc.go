//go:build unix

package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/cgroup"
	"github.com/harehare/marquire/internal/sandbox"
)

// proc is one running database server.
type proc struct {
	engine  engine
	group   *cgroup.Group // nil when nothing is limited
	cmd     *exec.Cmd
	at      endpoint
	addr    string // what the control plane is told
	spec    string
	fp      string   // keysFingerprint of the keys it accepts
	keys    []string // the full keys it accepts, as of the last start or reload
	started time.Time
	done    chan struct{} // closed when the process has exited
	err     error
	tail    *ring
}

func (p *proc) exitErr() error { <-p.done; return p.err }

// terminate asks the process to stop and kills it if it has not within grace.
func (p *proc) terminate(grace time.Duration) {
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)

	t := time.NewTimer(grace)
	defer t.Stop()

	select {
	case <-p.done:
	case <-t.C:
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

// ring keeps the last bytes of output, for error messages.
type ring struct {
	mu      sync.Mutex
	buf     []byte
	secrets []string // keys and what is derived from them
}

func (r *ring) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.buf = append(r.buf, b...)
	if len(r.buf) > 4096 {
		r.buf = r.buf[len(r.buf)-4096:]
	}

	return len(b), nil
}

func (r *ring) setSecrets(s []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.secrets = s
}

func (r *ring) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	s := string(bytes.TrimSpace(r.buf))
	for _, k := range r.secrets {
		s = strings.ReplaceAll(s, k, "[redacted]")
	}

	return s
}

// listenAddress is the address a server is told to listen on. A name is looked up here: a sandboxed
// one cannot ask a name server, which takes UDP.
func (a *Agent) listenAddress(ctx context.Context) string {
	host := a.Data.host()
	if !a.Sandbox || net.ParseIP(host) != nil {
		return host
	}

	// On failure the server gets the name, and reports what it cannot do with it.
	if addrs, err := net.DefaultResolver.LookupHost(ctx, host); err == nil {
		return addrs[0]
	}

	return host
}

func start(ctx context.Context, a *Agent, e engine, in agentapi.Instance) (*proc, error) {
	dir := a.instDir(in.ID)
	o := serveOptions{host: a.listenAddress(ctx), grace: max(a.StopTimeout-time.Second, time.Second), certFile: a.Data.CertFile, keyFile: a.Data.KeyFile}

	args, err := e.serve(a.storePath(e, in.ID), in, o)
	if err != nil {
		return nil, err
	}
	out := &ring{secrets: secrets(in)}
	grant := sandbox.Paths{Write: []string{dir}}
	if in.Limits != nil {
		grant.MaxFileBytes = in.Limits.MaxFileBytes
	}
	// A branch reads the pages it shares from its base's file, and writes none of them.
	if base := a.basePath(e, in.ID); base != "" {
		grant.Read = append(grant.Read, base)
	}
	if a.Data.secure() {
		grant.Read = append(grant.Read, a.Data.CertFile, a.Data.KeyFile)
	}
	// The context does not stop it: terminate does, in order.
	cmd, group, err := e.command(context.Background(), grant, limitsOf(in), args...)
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			group.Release()
		}
	}()
	// Documents have paths a tenant chose, and mq-db 0.4 releases can read files at those paths
	// (its /mq endpoint, which the gateway does not expose). It runs in an empty directory so that
	// nothing on the host is reachable that way.
	files := filepath.Join(dir, "files")
	if err := os.MkdirAll(files, 0o700); err != nil {
		return nil, err
	}
	cmd.Dir, cmd.Env = files, minimalEnv(dir)
	// A watcher for each stream, so that a line of one is not cut by what the other writes.
	addrs := make(chan string, 1)
	cmd.Stdout = &announcement{match: e.listening, found: addrs, rest: out}
	cmd.Stderr = &announcement{match: e.listening, found: addrs, rest: out}
	// Own process group: a Ctrl-C aimed at the agent must not kill children before the agent has
	// stopped them in order.
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	started = true
	p := &proc{engine: e, group: group, cmd: cmd, at: endpoint{tls: a.Data.clientTLS(), transport: a.dataTransport}, spec: specKey(e, in), keys: keyList(in), fp: keysFingerprint(in), started: time.Now(), done: make(chan struct{}), tail: out}
	go func() { p.err = cmd.Wait(); group.Release(); close(p.done) }()
	_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(fmt.Sprintf("%d %s\n", cmd.Process.Pid, e.program())), 0o600)

	deadline := time.Now().Add(a.StartTimeout)
	var notReady error

	for {
		select {
		case <-p.done:
			return nil, fmt.Errorf("exited during start: %v: %s", p.err, out.String())
		case <-ctx.Done():
			p.terminate(a.StopTimeout)
			return nil, ctx.Err()
		case listening := <-addrs:
			if p.at.addr, p.addr, err = a.Data.endpoints(listening); err != nil {
				p.terminate(a.StopTimeout)
				return nil, err
			}
		case <-time.After(100 * time.Millisecond):
		}

		if p.at.addr != "" {
			if notReady = e.ready(ctx, p.at); notReady == nil {
				return p, nil
			}
		}

		if time.Now().After(deadline) {
			p.terminate(a.StopTimeout)
			// The probe's error says why, for example a certificate that does not name the address.
			return nil, fmt.Errorf("not ready within %s: %v: %s", a.StartTimeout, notReady, out.String())
		}
	}
}

// announcement passes a server's output on and looks in it for the line saying where it listens.
type announcement struct {
	match func(line string) (addr string, ok bool)
	found chan<- string // buffered: the first address is the one taken
	rest  io.Writer
	line  []byte
	done  bool
}

// maxLine is the most of one line that is looked at.
const maxLine = 4096

func (w *announcement) Write(b []byte) (int, error) {
	_, _ = w.rest.Write(b)

	for rest := b; !w.done && len(rest) > 0; {
		part, after, whole := bytes.Cut(rest, []byte{'\n'})
		w.line = append(w.line, part[:min(len(part), maxLine-len(w.line))]...)
		rest = after

		if !whole {
			break
		}

		if addr, ok := w.match(string(w.line)); ok {
			w.done = true

			select {
			case w.found <- addr:
			default:
			}
		}
		w.line = w.line[:0]
	}

	return len(b), nil
}

// adopt stops database servers a previous agent left behind (it crashed or was killed), so a
// restarted agent never runs two copies against one store.
func (a *Agent) adopt() {
	files, _ := filepath.Glob(filepath.Join(a.Dir, "*", "pid"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}

		fields := strings.Fields(string(b))
		if len(fields) == 2 {
			if pid, err := strconv.Atoi(fields[0]); err == nil && pid > 1 && sameProgram(pid, fields[1]) {
				a.Log.Warn("stopping a leftover database server", "pid", pid, "file", f)

				_ = syscall.Kill(pid, syscall.SIGTERM)
				for i := 0; i < 50 && syscall.Kill(pid, 0) == nil; i++ {
					time.Sleep(100 * time.Millisecond)
				}

				if syscall.Kill(pid, 0) == nil {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
		_ = os.Remove(f)
	}
}

// sameProgram guards against killing an unrelated process that reused the pid.
func sameProgram(pid int, bin string) bool {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return false
	}

	return filepath.Base(strings.TrimSpace(string(out))) == filepath.Base(bin)
}

// limitsOf is what the control plane says this database may use.
func limitsOf(in agentapi.Instance) cgroup.Limits {
	if in.Limits == nil {
		return cgroup.Limits{}
	}

	return cgroup.Limits{Memory: in.Limits.MemoryBytes, CPUs: in.Limits.CPUs}
}

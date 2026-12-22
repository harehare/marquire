//go:build unix

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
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

// proc is one running mq-db.
type proc struct {
	group   *cgroup.Group // nil when nothing is limited
	cmd     *exec.Cmd
	url     string // where the agent reaches it, such as http://127.0.0.1:1234
	addr    string // what the control plane is told
	client  func(time.Duration) *http.Client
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

// command prepares one run of mq-db that may reach only what grant names, and use only what the
// agent's limits allow. Call release when it is done, whether or not it started.
func (a *Agent) command(ctx context.Context, grant sandbox.Paths, limits cgroup.Limits, bin string, args ...string) (*exec.Cmd, *cgroup.Group, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	if a.Sandbox {
		var err error
		if cmd, err = sandbox.Command(ctx, grant, bin, args...); err != nil {
			return nil, nil, err
		}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}

	g, err := a.Cgroup.Attach(cmd, args[0], limits)
	if err != nil {
		return nil, nil, err
	}

	return cmd, g, nil
}

// minimalEnv is all a child gets: not the agent's environment, which holds the agent token.
// TMPDIR is the database's own directory: mq-db keeps its lock files in the temporary directory,
// and the sandbox lets it write nowhere else.
func minimalEnv(home string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home}
}

// listening is the first line mq-db prints on stdout once it is bound: the address it actually got.
type listening struct {
	Event string `json:"event"`
	Addr  string `json:"addr"`
}

// listenAddress is the address mq-db is told to listen on. A name is looked up here: a sandboxed
// mq-db cannot ask a name server, which takes UDP.
func (a *Agent) listenAddress(ctx context.Context) string {
	host := a.Data.host()
	if !a.Sandbox || net.ParseIP(host) != nil {
		return host
	}

	// On failure mq-db gets the name, and reports what it cannot do with it.
	if addrs, err := net.DefaultResolver.LookupHost(ctx, host); err == nil {
		return addrs[0]
	}

	return host
}

func start(ctx context.Context, a *Agent, bin string, in agentapi.Instance) (*proc, error) {
	dir := a.instDir(in.ID)
	// Port 0: mq-db picks a free port and reports it, so two instances cannot race for one.
	// --writable: a managed database is one its owner can put data into.
	grace := max(int(a.StopTimeout/time.Second)-1, 1)
	args := []string{"serve", "--db", filepath.Join(dir, "store.mq-db"), "--host", a.listenAddress(ctx), "--port", "0",
		"--writable", "--shutdown-timeout", strconv.Itoa(grace)}
	// Keys are only in a file of hashes, never in argv or the environment.
	keys, err := writeKeysFile(dir, in)
	if err != nil {
		return nil, err
	}

	args = append(args, "--keys-file", keys)
	if a.Data.secure() {
		args = append(args, "--tls-cert", a.Data.CertFile, "--tls-key", a.Data.KeyFile)
	}

	args = append(args, queryLimits(in)...)

	if in.Config.RateLimitRPS != nil {
		args = append(args, "--rate-limit", strconv.Itoa(*in.Config.RateLimitRPS))
	}
	out := &ring{secrets: secrets(in)}
	grant := sandbox.Paths{Write: []string{dir}}
	if in.Limits != nil {
		grant.MaxFileBytes = in.Limits.MaxFileBytes
	}
	// A branch reads the pages it shares from its base's file, and writes none of them.
	if base := a.cowBase(in.ID); base != "" {
		grant.Read = append(grant.Read, filepath.Join(a.instDir(base), "store.mq-db"))
	}
	if a.Data.secure() {
		grant.Read = append(grant.Read, a.Data.CertFile, a.Data.KeyFile)
	}
	// The context does not stop it: terminate does, in order.
	cmd, group, err := a.command(context.Background(), grant, limitsOf(in), bin, args...)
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
	cmd.Dir, cmd.Env, cmd.Stderr = files, minimalEnv(dir), out

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// Own process group: a Ctrl-C aimed at the agent must not kill children before the agent has
	// stopped them in order.
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	started = true
	p := &proc{group: group, cmd: cmd, client: a.dataClient, spec: specKey(in), keys: keyList(in), fp: keysFingerprint(in), started: time.Now(), done: make(chan struct{}), tail: out}
	addrs := make(chan string, 1)

	go func() {
		// The first line says where it listens; whatever follows is kept for error messages.
		r := bufio.NewReader(stdout)
		line, _ := r.ReadString('\n')

		var l listening
		if json.Unmarshal([]byte(line), &l) == nil && l.Event == "listening" {
			addrs <- l.Addr
		} else {
			_, _ = out.Write([]byte(line))
		}
		_, _ = io.Copy(out, r)
	}()
	go func() { p.err = cmd.Wait(); group.Release(); close(p.done) }()
	_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(fmt.Sprintf("%d %s\n", cmd.Process.Pid, bin)), 0o600)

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
			if p.url, p.addr, err = a.Data.endpoints(listening); err != nil {
				p.terminate(a.StopTimeout)
				return nil, err
			}
		case <-time.After(100 * time.Millisecond):
		}

		if p.url != "" {
			if notReady = a.ready(ctx, p.url); notReady == nil {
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

// adopt stops mq-db processes a previous agent left behind (it crashed or was killed), so a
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
				a.Log.Warn("stopping a leftover mq-db", "pid", pid, "file", f)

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

// limitsOf is what the control plane says this database may use.
func limitsOf(in agentapi.Instance) cgroup.Limits {
	if in.Limits == nil {
		return cgroup.Limits{}
	}

	return cgroup.Limits{Memory: in.Limits.MemoryBytes, CPUs: in.Limits.CPUs}
}

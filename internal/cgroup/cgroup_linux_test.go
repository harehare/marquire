package cgroup

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// With PROBE set the test binary is the program that runs in the cgroup.
func TestMain(m *testing.M) {
	switch os.Getenv("PROBE") {
	case "":
		os.Exit(m.Run())
	case "sleep":
		time.Sleep(time.Minute)
	case "burn": // holds memory and uses CPU, then waits to be read
		b := make([]byte, 48<<20)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}

		for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); {
		}
		os.Stdout.WriteString("ready\n")
		time.Sleep(time.Minute)
	case "alloc": // more than any limit of the tests, with every page touched
		b := make([]byte, 512<<20)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		os.Stdout.WriteString("survived")
	}
}

// Open moves this process into a cgroup of its own, so these run only where it may: under
// systemd-run -p Delegate=yes, as the workflow does.
func manager(t *testing.T, l Limits, logs *bytes.Buffer) *Manager {
	t.Helper()

	m, err := Open(l, false, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}

	if m == nil {
		t.Skip(logs.String())
	}

	return m
}

func probe(t *testing.T, m *Manager, mode string, l Limits) (*exec.Cmd, *Group) {
	t.Helper()

	self, _ := os.Executable()
	cmd := exec.CommandContext(context.Background(), self)
	cmd.Env = []string{"PROBE=" + mode}

	g, err := m.Attach(cmd, mode, l)
	if err != nil {
		t.Fatal(err)
	}

	return cmd, g
}

func TestLimitsApply(t *testing.T) {
	var logs bytes.Buffer
	m := manager(t, Limits{Memory: 128 << 20, CPUs: 0.5}, &logs)

	cmd, group := probe(t, m, "sleep", Limits{})
	if err := cmd.Start(); err != nil {
		group.Release()
		t.Fatal(err)
	}

	own, _ := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cgroup")
	dir := filepath.Join(mount, strings.TrimSpace(strings.TrimPrefix(string(own), "0::")))
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(b))
	}

	if got := read("memory.max"); got != "134217728" {
		t.Errorf("memory.max %q in %s", got, dir)
	}

	if got := read("cpu.max"); got != "50000 100000" {
		t.Errorf("cpu.max %q", got)
	}

	// A fork bomb stops at the limit instead of taking the host's process table.
	if m.pids {
		if got := read("pids.max"); got != strconv.Itoa(maxPids) {
			t.Errorf("pids.max %q", got)
		}
	}

	// Memory over the limit must not go to swap, or the process is not killed.
	if got := read("memory.swap.max"); got != "0" && !m.noSwapLimit.Load() {
		t.Errorf("memory.swap.max %q", got)
	}

	// A process is given new limits where it runs; zero is the manager's default.
	if err := group.Update(Limits{Memory: 256 << 20, CPUs: 2}); err != nil {
		t.Fatal(err)
	}

	if got := read("memory.max"); got != "268435456" {
		t.Errorf("memory.max after an update %q", got)
	}

	if got := read("cpu.max"); got != "200000 100000" {
		t.Errorf("cpu.max after an update %q", got)
	}

	_ = group.Update(Limits{})

	if got := read("memory.max"); got != "134217728" {
		t.Errorf("memory.max back to the default %q", got)
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	group.Release()

	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the cgroup is still there: %v", err)
	}
}

func TestOverTheMemoryLimitIsKilled(t *testing.T) {
	var logs bytes.Buffer
	m := manager(t, Limits{Memory: 64 << 20}, &logs)

	cmd, group := probe(t, m, "alloc", Limits{})
	out, err := cmd.Output()
	group.Release()

	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL || len(out) != 0 {
		t.Fatalf("it was not killed: %v %q", err, out)
	}

	if !strings.Contains(logs.String(), "killed for using more memory") {
		t.Errorf("not said: %s", logs.String())
	}
}

func TestStatsReadWhatTheProcessUses(t *testing.T) {
	var logs bytes.Buffer
	m := manager(t, Limits{Memory: 256 << 20}, &logs)

	cmd, group := probe(t, m, "burn", Limits{})
	defer group.Release()

	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	buf := make([]byte, 6)
	if _, err := out.Read(buf); err != nil || string(buf) != "ready\n" {
		t.Fatalf("the probe did not get ready: %q %v", buf, err)
	}

	first, ok := group.Stats()
	if !ok {
		t.Fatal("no figures from a running group")
	}

	if first.MemoryBytes < 32<<20 || first.MemoryBytes > 256<<20 {
		t.Errorf("memory = %d, want what the probe holds (about 48 MiB)", first.MemoryBytes)
	}

	if first.CPUMicros < 100_000 { // it spun for 300 ms
		t.Errorf("cpu = %d µs, want at least 100000", first.CPUMicros)
	}

	// CPU time only grows: a later reading is never lower.
	time.Sleep(50 * time.Millisecond)

	if second, ok := group.Stats(); !ok || second.CPUMicros < first.CPUMicros {
		t.Errorf("cpu went from %d to %d", first.CPUMicros, second.CPUMicros)
	}
}

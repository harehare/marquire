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

func probe(t *testing.T, m *Manager, mode string) (*exec.Cmd, func()) {
	t.Helper()

	self, _ := os.Executable()
	cmd := exec.CommandContext(context.Background(), self)
	cmd.Env = []string{"PROBE=" + mode}

	release, err := m.Attach(cmd, mode)
	if err != nil {
		t.Fatal(err)
	}

	return cmd, release
}

func TestLimitsApply(t *testing.T) {
	var logs bytes.Buffer
	m := manager(t, Limits{Memory: 128 << 20, CPUs: 0.5}, &logs)

	cmd, release := probe(t, m, "sleep")
	if err := cmd.Start(); err != nil {
		release()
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

	// Memory over the limit must not go to swap, or the process is not killed.
	if got := read("memory.swap.max"); got != "0" && !m.noSwapLimit.Load() {
		t.Errorf("memory.swap.max %q", got)
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	release()

	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the cgroup is still there: %v", err)
	}
}

func TestOverTheMemoryLimitIsKilled(t *testing.T) {
	var logs bytes.Buffer
	m := manager(t, Limits{Memory: 64 << 20}, &logs)

	cmd, release := probe(t, m, "alloc")
	out, err := cmd.Output()
	release()

	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL || len(out) != 0 {
		t.Fatalf("it was not killed: %v %q", err, out)
	}

	if !strings.Contains(logs.String(), "killed for using more memory") {
		t.Errorf("not said: %s", logs.String())
	}
}

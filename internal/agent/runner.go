//go:build unix

package agent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/harehare/marquire/internal/cgroup"
	"github.com/harehare/marquire/internal/sandbox"
)

// runner runs one engine's program, confined as the agent is set up to.
type runner struct {
	a   *Agent
	bin string
}

func (r runner) program() string { return r.bin }

// command prepares one run of a program that may reach only what grant names, and use only what the
// agent's limits allow. Call release when it is done, whether or not it started.
func (r runner) command(ctx context.Context, grant sandbox.Paths, limits cgroup.Limits, args ...string) (*exec.Cmd, *cgroup.Group, error) {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	if r.a.Sandbox {
		var err error
		if cmd, err = sandbox.Command(ctx, grant, r.bin, args...); err != nil {
			return nil, nil, err
		}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}

	g, err := r.a.Cgroup.Attach(cmd, args[0], limits)
	if err != nil {
		return nil, nil, err
	}

	return cmd, g, nil
}

// run runs one command in dir and returns its output, trimmed to the tail on failure.
// It runs in dir, which it may write, along with whatever grant names.
func (r runner) run(ctx context.Context, grant sandbox.Paths, dir string, args ...string) (string, error) {
	grant.Write = append(grant.Write, dir)
	cmd, group, err := r.command(ctx, grant, cgroup.Limits{}, args...)
	if err != nil {
		return err.Error(), err
	}
	defer group.Release()
	cmd.Dir, cmd.Env = dir, minimalEnv(dir)
	out, err := cmd.CombinedOutput()

	s := strings.TrimSpace(string(out))
	if len(s) > 1500 {
		s = s[len(s)-1500:]
	}

	if err != nil {
		if s == "" {
			s = err.Error()
		}

		return s, err
	}

	return s, nil
}

// maxOutput bounds what output reads from a program's standard output: a merge of a great many
// documents lists every path.
const maxOutput = 8 << 20

// output runs one command that prints an answer on its standard output. Unlike run it keeps the two
// streams apart and does not cut the answer, and it says how the program exited.
func (r runner) output(ctx context.Context, grant sandbox.Paths, dir string, args ...string) (out []byte, stderr string, exit int, err error) {
	grant.Write = append(grant.Write, dir)

	cmd, group, err := r.command(ctx, grant, cgroup.Limits{}, args...)
	if err != nil {
		return nil, err.Error(), -1, err
	}
	defer group.Release()

	var o, e bytes.Buffer

	cmd.Dir, cmd.Env = dir, minimalEnv(dir)
	cmd.Stdout, cmd.Stderr = &limitWriter{w: &o, left: maxOutput}, &limitWriter{w: &e, left: 4096}

	err = cmd.Run()

	var x *exec.ExitError
	if errors.As(err, &x) {
		return o.Bytes(), strings.TrimSpace(e.String()), x.ExitCode(), err
	}

	return o.Bytes(), strings.TrimSpace(e.String()), 0, err
}

// limitWriter keeps the first bytes written and drops the rest, without failing the writer.
type limitWriter struct {
	w    *bytes.Buffer
	left int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.left > 0 {
		n := min(len(p), l.left)
		l.w.Write(p[:n])
		l.left -= n
	}

	return len(p), nil
}

// minimalEnv is all a child gets: not the agent's environment, which holds the agent token.
// TMPDIR is the database's own directory: the sandbox lets it write nowhere else, and mq-db keeps
// its lock files in the temporary directory.
func minimalEnv(home string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home}
}

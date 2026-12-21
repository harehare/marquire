package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
)

// service is a whole control plane in this process, with a signed-in, verified user, and the
// command line pointed at it through the environment variables it reads.
type service struct {
	t   *testing.T
	app *app.App
	c   *client.Client
	dir string
}

func startService(t *testing.T, mutate ...func(*app.Settings)) *service {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	s := app.Settings{DataDir: dir, ProvisionerURL: "fake:" + filepath.Join(dir, "plane")}

	for _, m := range mutate {
		m(&s)
	}

	a, err := app.Open(context.Background(), s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { a.Close() })

	go a.RunJobs(ctx)
	srv := httptest.NewServer(a.Handler)
	t.Cleanup(srv.Close)
	t.Cleanup(cancel) // first, so the agent lets go of the server before it is closed

	// With a real mq-db there is an agent to run the databases.
	if strings.HasPrefix(s.ProvisionerURL, "agent:") {
		go func() { _ = a.RunAgent(ctx, srv.URL) }()
	}

	c := client.New(srv.URL, "")
	c.PollInterval = 20_000_000

	res, err := c.Signup(ctx, "user@example.com", "a long enough pass", "")
	if err != nil {
		t.Fatal(err)
	}
	c.Token = res.Secret()

	files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	if len(files) != 1 {
		t.Fatalf("mailbox = %v", files)
	}
	text, _ := os.ReadFile(files[0])

	tok := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindSubmatch(text)
	if tok == nil {
		t.Fatalf("no verification token in %s", text)
	}

	if err := c.VerifyEmail(ctx, string(tok[1])); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MARQUIRE_URL", srv.URL)
	t.Setenv("MARQUIRE_TOKEN", c.Token)
	t.Setenv("MARQUIRE_CONFIG", filepath.Join(t.TempDir(), "config.json"))

	return &service{t: t, app: a, c: c, dir: dir}
}

// run calls a command the way main does and returns what it wrote to stdout and stderr.
func run(t *testing.T, cmd func([]string) error, args ...string) (stdout, stderr string, err error) {
	t.Helper()

	oldOut, oldErr := os.Stdout, os.Stderr
	ro, wo, _ := os.Pipe()
	re, we, _ := os.Pipe()
	os.Stdout, os.Stderr = wo, we

	var bo, be bytes.Buffer
	done := make(chan struct{}, 2)

	go func() { _, _ = io.Copy(&bo, ro); done <- struct{}{} }()
	go func() { _, _ = io.Copy(&be, re); done <- struct{}{} }()

	func() {
		defer func() {
			os.Stdout, os.Stderr = oldOut, oldErr
			_ = wo.Close()
			_ = we.Close()
		}()
		err = cmd(args)
	}()
	<-done
	<-done

	return bo.String(), be.String(), err
}

func db(t *testing.T, args ...string) (string, string, error) {
	t.Helper()

	return run(t, dbCmd, args...)
}

// mustDB runs a db command that has to work and returns its stdout, trimmed.
func mustDB(t *testing.T, args ...string) string {
	t.Helper()
	out, errOut, err := db(t, args...)

	if err != nil {
		t.Fatalf("db %s: %v\n%s", strings.Join(args, " "), err, errOut)
	}

	return strings.TrimSpace(out)
}

func wantErr(t *testing.T, err error, parts ...string) {
	t.Helper()

	if err == nil {
		t.Fatalf("no error, wanted one with %q", parts)
	}

	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Fatalf("error %q lacks %q", err, p)
		}
	}
}

// startReal is a service that runs real mq-db, or skips the test where there is none that has what
// the commands need (branch merge --json). Point MARQUIRE_MQDB_BIN at a build of mq-db.
func startReal(t *testing.T) *service {
	t.Helper()

	bin := os.Getenv("MARQUIRE_MQDB_BIN")
	if bin == "" {
		bin, _ = exec.LookPath("mq-db")
	}

	if bin == "" {
		t.Skip("mq-db is not installed; set MARQUIRE_MQDB_BIN to run this test against the real thing")
	}

	if out, err := exec.Command(bin, "branch", "merge", "--help").CombinedOutput(); err != nil || !strings.Contains(string(out), "--json") {
		t.Skipf("this mq-db has no branch merge --json: %s", out)
	}

	return startService(t, func(s *app.Settings) {
		s.ProvisionerURL = "agent:"
		s.MqdbBin = bin
		s.ArchiveEvery = 100 * time.Millisecond
		s.BranchCOW = true
	})
}

// files writes a folder of documents and returns its path.
func files(t *testing.T, docs map[string]string) string {
	t.Helper()
	dir := t.TempDir()

	for name, body := range docs {
		p := filepath.Join(dir, name)

		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

// cmd runs a command that has to work and returns its stdout.
func must(t *testing.T, cmd func([]string) error, args ...string) string {
	t.Helper()
	out, errOut, err := run(t, cmd, args...)

	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, errOut)
	}

	return out
}

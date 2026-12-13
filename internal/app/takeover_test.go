package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/agent"
	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/app"
)

// A replicated database is taken over by another host and keeps its id and data; the old host
// sets its copy aside when it comes back, and can take it over again.
func TestRealMqdbTakeover(t *testing.T) {
	bin := mqdbBin(t)
	offsite := "file:" + t.TempDir()
	dir, dirB := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "b")
	every := 200 * time.Millisecond
	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, BackupURL: offsite, ArchiveEvery: every, AgentToken: "takeover-test-agent-token"})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()

	// run starts something in the background and returns how to stop it.
	run := func(f func(context.Context)) func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f(ctx) }()

		return func() { cancel(); <-done }
	}
	defer run(a.RunJobs)()

	startLocal := func() func() { return run(func(ctx context.Context) { _ = a.RunAgent(ctx, srv.URL) }) }
	stopLocal := startLocal()
	defer func() { stopLocal() }()

	tok := signupVerified(t, a, dir)
	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if done := waitOp(t, a, tok, op); code != 202 || done["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, done)
	}
	id := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")

	bins, err := app.Binaries(bin)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := app.OpenBackupURL(offsite)
	if err != nil {
		t.Fatal(err)
	}
	defer run(func(ctx context.Context) {
		_ = agent.New(agent.Config{ID: "b", Dir: dirB, Remote: remote, Binaries: bins, ArchiveEvery: every,
			Control: &agentapi.Client{Base: srv.URL, Token: "takeover-test-agent-token"}}).Run(ctx)
	})()

	put := func(path string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"path": path, "content": "# " + path + "\n"})
		req, _ := http.NewRequest("PUT", srv.URL+"/v1/databases/"+id+"/documents", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()

		if res.StatusCode >= 300 {
			t.Fatalf("put %s: %d", path, res.StatusCode)
		}
	}
	copied := func() {
		t.Helper()
		after, deadline := time.Now(), time.Now().Add(20*time.Second)
		for time.Now().Before(deadline) {
			_, body := callKey(t, a, "GET", "/databases/"+id, tok, "", nil)
			if at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(body["replicated_time"])); err == nil && at.After(after) {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("not copied in time")
	}
	// has waits for the database to answer with exactly these documents.
	has := func(paths ...string) {
		t.Helper()
		var code int
		var body string
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			code, body, _ = query(t, srv.URL, tok, "/v1/databases/"+id+"/sql", `{"query":"SELECT path FROM documents"}`)
			n := 0
			for _, p := range paths {
				if strings.Contains(body, p) {
					n++
				}
			}

			if code == 200 && n == len(paths) && strings.Count(body, ".md") == len(paths) {
				return
			}
		}
		t.Fatalf("want %v: %d %s", paths, code, body)
	}
	takeOver := func(to string, force bool) (app.Takeover, error) {
		return app.TakeOver(context.Background(), a.Store, ids.DatabaseID(id), to, force, time.Now())
	}

	put("one.md")

	if _, err := takeOver("b", true); err == nil || !strings.Contains(err.Error(), "not replicated") {
		t.Fatalf("taking over a database with no copy: %v", err)
	}
	code, op = callKey(t, a, "PATCH", "/databases/"+id, tok, "k-replicate-0001", map[string]any{"config": map[string]any{"replicated": true}})
	if done := waitOp(t, a, tok, op); code != 202 || done["state"] != "succeeded" {
		t.Fatalf("replicate: %d %v", code, done)
	}
	put("two.md")
	copied()

	if _, err := takeOver("", false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("taking over from an agent in touch: %v", err)
	}
	stopLocal() // the host is gone

	done, err := takeOver("", true)
	if err != nil || done.From != "local" || done.To != "b" {
		t.Fatalf("takeover: %+v %v", done, err)
	}
	has("one.md", "two.md")
	put("three.md")
	copied()

	stopLocal = startLocal() // it comes back

	gone := func() bool {
		aside, _ := filepath.Glob(filepath.Join(dir, "agent", "set-aside", id+".*", "instance", "store.mq-db"))
		_, err := os.Stat(filepath.Join(dir, "agent", id))

		return len(aside) == 1 && os.IsNotExist(err)
	}
	for deadline := time.Now().Add(15 * time.Second); !gone(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the old host did not set its data aside")
		}
	}
	has("one.md", "two.md", "three.md")

	if done, err = takeOver("local", true); err != nil || done.To != "local" {
		t.Fatalf("takeover back: %+v %v", done, err)
	}
	// Wait for the hosts to have changed places before asking: b stops, local rebuilds.
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		epoch, _ := os.ReadFile(filepath.Join(dir, "agent", id, "epoch"))
		_, err := os.Stat(filepath.Join(dirB, id))

		if string(epoch) == "2" && os.IsNotExist(err) {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("not handed back: epoch %q", epoch)
		}
	}
	has("one.md", "two.md", "three.md")
	copied()

	// The server is made anew: the agent keeps its name and has lost its disk. It rebuilds the
	// database instead of starting an empty one, and goes on copying it.
	stopLocal()

	if err := os.RemoveAll(filepath.Join(dir, "agent")); err != nil {
		t.Fatal(err)
	}
	stopLocal = startLocal()
	has("one.md", "two.md", "three.md")
	put("four.md")
	copied()
	stopLocal()

	if err := os.RemoveAll(filepath.Join(dir, "agent")); err != nil {
		t.Fatal(err)
	}
	stopLocal = startLocal()
	has("one.md", "two.md", "three.md", "four.md")

	// Moving loses nothing: not even what was written just before, never copied by the timer.
	on := func(agentID, dataDir string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			in, err := a.Store.GetInstance(context.Background(), ids.DatabaseID(id))
			if err != nil {
				t.Fatal(err)
			}
			other := filepath.Join(dirB, id)
			if agentID == "b" {
				other = filepath.Join(dir, "agent", id)
			}
			_, gone := os.Stat(other)

			if in.AgentID == agentID && in.MoveTo == "" && in.Phase == "running" && os.IsNotExist(gone) {
				if _, err := os.Stat(filepath.Join(dataDir, id, "store.mq-db")); err == nil {
					return
				}
			}

			if time.Now().After(deadline) {
				t.Fatalf("not moved to %s: %+v", agentID, in)
			}
		}
	}
	put("five.md")

	if moving, err := app.Move(context.Background(), a.Store, ids.DatabaseID(id), "", time.Now()); err != nil || moving.To != "b" {
		t.Fatalf("move: %+v %v", moving, err)
	}
	on("b", dirB)
	has("one.md", "two.md", "three.md", "four.md", "five.md")

	// A database that is not replicated moves too, and its copy does not stay behind.
	code, op = callKey(t, a, "PATCH", "/databases/"+id, tok, "k-replicate-0002", map[string]any{"config": map[string]any{"replicated": false}})
	if done := waitOp(t, a, tok, op); code != 202 || done["state"] != "succeeded" {
		t.Fatalf("stop replicating: %d %v", code, done)
	}
	put("six.md")

	if _, err := app.Move(context.Background(), a.Store, ids.DatabaseID(id), "local", time.Now()); err != nil {
		t.Fatal(err)
	}
	on("local", filepath.Join(dir, "agent"))
	has("one.md", "two.md", "three.md", "four.md", "five.md", "six.md")

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		left, _ := filepath.Glob(filepath.Join(strings.TrimPrefix(offsite, "file:"), id, "replica-*", "*"))
		if len(left) == 0 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the copy made for the move is still there: %v", left)
		}
	}
}

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/app"
)

// A replicated database can be rebuilt from the copy alone, up to its last writes (ADR-0038);
// turning replication off, or deleting the database, removes the copy.
func TestRealMqdbReplica(t *testing.T) {
	bin := mqdbBin(t)
	offsite := t.TempDir()
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, BackupURL: "file:" + offsite, ArchiveEvery: 200 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if done := waitOp(t, a, tok, op); code != 202 || done["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, done)
	}
	id := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	get := func(path string) map[string]any {
		t.Helper()
		code, body := callKey(t, a, "GET", path, tok, "", nil)
		if code != 200 {
			t.Fatalf("GET %s: %d %v", path, code, body)
		}

		return body
	}
	put := func(path, content string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"path": path, "content": content})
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
	replicate := func(on bool, key string) {
		t.Helper()
		code, op := callKey(t, a, "PATCH", "/databases/"+id, tok, key, map[string]any{"config": map[string]any{"replicated": on}})
		if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
			t.Fatalf("replicated=%v: %d %v", on, code, op)
		}
	}

	put("before.md", "# Before\n\nwritten before replication\n")
	replicate(true, "k-replicate-on1")

	// copied waits until the database says its data as of after is off the host.
	copied := func(after time.Time) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			body := get("/databases/" + id)
			if s, _ := body["replicated_time"].(string); s != "" {
				if at, err := time.Parse(time.RFC3339Nano, s); err == nil && at.After(after) {
					return
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		files, _ := filepath.Glob(filepath.Join(offsite, "*", "*", "*"))
		t.Fatalf("not copied in time; off the host: %v", files)
	}
	copied(time.Now())
	put("after.md", "# After\n\nwritten while replicating\n")
	copied(time.Now())

	dirs, _ := filepath.Glob(filepath.Join(offsite, id, "replica-*"))
	if len(dirs) != 1 {
		t.Fatalf("replicas off the host: %v", dirs)
	}

	// Only what left the host is used to rebuild it.
	out := filepath.Join(t.TempDir(), "rebuilt.mq-db")
	if b, err := exec.CommandContext(context.Background(), bin, "restore", "--from", dirs[0], "--output", out).CombinedOutput(); err != nil {
		t.Fatalf("restore: %v %s", err, b)
	}
	listed, err := exec.Command(bin, "sql", "SELECT path FROM documents ORDER BY path", "--db", out).CombinedOutput()

	if err != nil || !strings.Contains(string(listed), "before.md") || !strings.Contains(string(listed), "after.md") {
		t.Fatalf("rebuilt: %v %s", err, listed)
	}

	if body := get("/databases/" + id + "/backups"); len(body["items"].([]any)) != 0 {
		t.Fatalf("the replica is listed as a backup: %v", body)
	}

	replicate(false, "k-replicate-off")

	deadline := time.Now().Add(20 * time.Second)
	for {
		var left []string
		_ = filepath.Walk(filepath.Join(offsite, id), func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				left = append(left, p)
			}

			return nil
		})

		if len(left) == 0 {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("the copy is still there: %v", left)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

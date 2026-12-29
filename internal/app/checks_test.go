package app_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/ids"
)

// Checks run by themselves on a real mq-db, find what is wrong with the documents, and say so once.
func TestRealMqdbChecks(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, ArchiveEvery: 100 * time.Millisecond, ChecksEvery: 100 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	alice := signupVerified(t, a, dir)
	call := func(want int, method, path string, body any) map[string]any {
		t.Helper()
		code, m := callKey(t, a, method, path, alice, ids.New(), body)

		if code != want {
			t.Fatalf("%s %s: %d, want %d: %v", method, path, code, want, m)
		}

		if code == 202 {
			if op := waitOp(t, a, alice, m); op["state"] != "succeeded" {
				t.Fatalf("%s %s: %v", method, path, op)
			}
		}

		return m
	}
	db := "/" + fmt.Sprint(call(202, "POST", "/databases", map[string]any{"name": "docs"})["resource"])

	for path, text := range map[string]string{"README.md": "# Home\n\n[a](guide/a.md)\n", "guide/a.md": "---\ntags: [x]\n---\n\n# A\n\n[home](../README.md) and [gone](gone.md)\n", "lost.md": "just text\n"} {
		call(200, "PUT", db+"/documents", map[string]any{"path": path, "content": text})
	}
	private := call(201, "POST", db+"/queries", map[string]any{"name": "private", "query": "SELECT 1"})["id"].(string)
	call(409, "PUT", db+"/checks/"+private, map[string]any{"every": "day"})
	call(404, "PUT", db+"/checks/nonsense", map[string]any{"every": "day"})
	shared := func(name, query string) string {
		return call(201, "POST", db+"/queries", map[string]any{"name": name, "query": query, "visibility": "organization"})["id"].(string)
	}
	titles, writes := shared("titles", "SELECT path FROM documents WHERE title = 'Home'"), shared("writes", "CREATE TABLE t (n INTEGER)")

	for _, id := range []string{"unlinked", "no-heading", "no-tags", titles, writes} {
		call(200, "PUT", db+"/checks/"+id, map[string]any{"every": "manual"})
	}
	call(200, "PUT", db+"/checks/broken-links", map[string]any{"every": "day"})

	state := func(m map[string]any, id string) (state string, found float64, rows string) {
		t.Helper()

		for _, x := range m["items"].([]any) {
			if c := x.(map[string]any); c["id"] == id {
				return c["state"].(string), c["found"].(float64), fmt.Sprint(c["rows"])
			}
		}
		t.Fatalf("no %s in %v", id, m)

		return
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()

		for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	alerts := func() string { return fmt.Sprint(call(200, "GET", "/alerts", nil)["items"]) }

	ran := call(200, "POST", db+"/checks/run", nil)

	for id, want := range map[string]struct {
		state, row string
		found      float64
	}{
		"broken-links": {"found", "gone.md", 1}, "unlinked": {"found", "lost.md", 1}, "no-heading": {"found", "lost.md", 1}, "no-tags": {"found", "README.md", 2},
		titles: {"found", "README.md", 1}, writes: {"failed", "", 0},
	} {
		if s, n, rows := state(ran, id); s != want.state || n != want.found || !strings.Contains(rows, want.row) {
			t.Errorf("%s: %s %v %s, want %+v", id, s, n, rows, want)
		}
	}

	if got := alerts(); !strings.Contains(got, "check.found") || !strings.Contains(got, "Broken links: 1") {
		t.Fatalf("alerts: %s", got)
	}

	// A branch is asked for itself, and keeps nothing.
	br := "/" + fmt.Sprint(call(202, "POST", db+"/branches", map[string]any{"name": "fix"})["resource"])
	call(409, "PUT", br+"/checks/no-tags", map[string]any{"every": "day"})
	call(200, "PUT", br+"/documents", map[string]any{"path": "guide/gone.md", "content": "# Gone\n"})

	if s, _, _ := state(call(200, "POST", br+"/checks/run", nil), "broken-links"); s != "passed" {
		t.Errorf("the branch: %s", s)
	}

	if s, _, _ := state(call(200, "GET", db+"/checks", nil), "broken-links"); s != "found" {
		t.Errorf("the source after a run on the branch: %s", s)
	}

	if s, _, _ := state(call(200, "GET", br+"/checks", nil), "broken-links"); s != "never_run" {
		t.Errorf("the branch, listed: %s", s)
	}

	// Mended, it is over; and a check that is new runs by itself.
	call(200, "PUT", db+"/documents", map[string]any{"path": "guide/gone.md", "content": "# Gone\n"})
	call(200, "PUT", db+"/checks/no-tags", map[string]any{"every": "week"})

	if s, _, _ := state(call(200, "POST", db+"/checks/run", nil), "broken-links"); s != "passed" {
		t.Errorf("mended: %s", s)
	}

	if got := alerts(); strings.Contains(got, "Broken links") {
		t.Errorf("alerts: %s", got)
	}
	call(204, "DELETE", db+"/checks/no-tags", nil)
	call(200, "PUT", db+"/checks/no-tags", map[string]any{"every": "week"})
	eventually("the new check never ran by itself", func() bool {
		s, n, _ := state(call(200, "GET", db+"/checks", nil), "no-tags")
		return s == "found" && n == 3
	})

	// Someone who may only read sees what was found, and runs nothing.
	reader := call(201, "POST", "/tokens", map[string]any{"name": "r", "scopes": []string{"db:read"}})["secret"].(string)

	for path, want := range map[string]int{"GET " + db + "/checks": 200, "POST " + db + "/checks/run": 403, "DELETE " + db + "/checks/no-tags": 403} {
		method, p, _ := strings.Cut(path, " ")
		if code, m := callKey(t, a, method, p, reader, ids.New(), nil); code != want {
			t.Errorf("%s: %d %v", path, code, m)
		}
	}
	call(204, "DELETE", db+"/queries/"+titles, nil)

	if got := fmt.Sprint(call(200, "GET", db+"/checks", nil)); strings.Contains(got, "titles") {
		t.Errorf("a check of a deleted query is left: %s", got)
	}
}

package app_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/ids"
)

// What a member may do with a database holds on the query path too, where mq-db itself refuses
// the writes of one who may only read, and in a search of every database.
func TestRealMqdbAccessPerDatabase(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, ArchiveEvery: 100 * time.Millisecond})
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
	ok := func(method, path, token string, body any) map[string]any {
		t.Helper()
		code, m := callKey(t, a, method, path, token, ids.New(), body)

		if code >= 300 {
			t.Fatalf("%s %s: %d %v", method, path, code, m)
		}

		if code == 202 {
			if op := waitOp(t, a, alice, m); op["state"] != "succeeded" {
				t.Fatalf("%s %s: %v", method, path, op)
			}
		}

		return m
	}

	org := orgOf(t, a, alice)
	ok("POST", "/orgs/"+org+"/invitations", alice, map[string]any{"email": "b@example.com", "role": "member"})
	signup := ok("POST", "/signup", "", map[string]any{"email": "b@example.com", "password": "a long enough pass"})
	own := signup["token"].(map[string]any)["secret"].(string)
	bobID := signup["user"].(map[string]any)["id"].(string)
	var verify, invitation string

	mails, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	for _, f := range mails {
		m, _ := os.ReadFile(f)
		tok := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindSubmatch(m)

		switch {
		case !strings.Contains(string(m), "b@example.com") || tok == nil:
		case strings.Contains(string(m), "invit"):
			invitation = string(tok[1])
		default:
			verify = string(tok[1])
		}
	}
	ok("POST", "/verify-email", "", map[string]any{"token": verify})
	ok("POST", "/invitations/accept", own, map[string]any{"token": invitation})
	bob := ok("POST", "/tokens", own, map[string]any{"name": "s", "org_id": org, "scopes": []string{"db:read", "db:write"}})["secret"].(string)

	docs := strings.TrimPrefix(fmt.Sprint(ok("POST", "/databases", alice, map[string]any{"name": "docs"})["resource"]), "databases/")
	db := "/databases/" + docs
	ok("PUT", db+"/documents", alice, map[string]any{"path": "a.md", "content": "# rollback\n"})
	ok("POST", db+"/sql", alice, map[string]any{"query": "CREATE TABLE notes (n INTEGER)"})

	check := func(access string, read, write int, found bool) {
		t.Helper()

		if access != "" {
			ok("PUT", db+"/access/"+bobID, alice, map[string]any{"access": access})
		}

		for _, c := range []struct {
			want         int
			method, path string
			body         any
		}{
			{read, "POST", db + "/sql", map[string]any{"query": "SELECT path FROM documents"}},
			{read, "POST", db + "/search", map[string]any{"query": "rollback"}},
			{read, "GET", db + "/documents", nil},
			{write, "POST", db + "/sql", map[string]any{"query": "INSERT INTO notes VALUES (1)"}},
			{write, "PUT", db + "/documents", map[string]any{"path": "b.md", "content": "# b\n"}},
			{write, "DELETE", db + "/documents?path=b.md", nil},
		} {
			if code, m := callKey(t, a, c.method, c.path, bob, ids.New(), c.body); code != c.want {
				t.Fatalf("%q: %s %s %v: %d, want %d: %v", access, c.method, c.path, c.body, code, c.want, m)
			}
		}

		all := ok("POST", "/search", bob, map[string]any{"query": "rollback", "wake": true})
		if got := strings.Contains(fmt.Sprint(all), docs); got != found {
			t.Fatalf("%q: a search of every database: %v", access, all)
		}
	}
	check("", 200, 200, true)
	check("read", 200, 403, true)
	check("none", 404, 404, false)
	check("write", 200, 200, true)
}

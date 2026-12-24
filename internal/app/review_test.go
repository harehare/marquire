package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/ids"
)

// A database that requires review takes a branch only as another member saw and approved it, and
// nothing else writes to it.
func TestRealMqdbReviewBeforeMerge(t *testing.T) {
	bin := mqdbBin(t)

	if out, err := exec.Command(bin, "branch", "merge", "--help").CombinedOutput(); err != nil {
		t.Skipf("this mq-db cannot merge a branch: %s", out)
	}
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

	// The token from signing up is an API token; signing in makes a person's session.
	signedUp := signupVerified(t, a, dir)
	login := func(email, token string) string {
		t.Helper()
		_, b := call(t, a.Handler, "POST", "/login", token, map[string]any{"email": email, "password": "a long enough pass"})
		var res struct{ Token struct{ Secret string } }

		if err := json.Unmarshal(b, &res); err != nil || res.Token.Secret == "" {
			t.Fatalf("login: %s", b)
		}

		return res.Token.Secret
	}
	alice := login("a@example.com", "")

	// do sends a request and returns the status and body; ok also wants a status and finishes an
	// operation.
	do := func(method, path, token string, body any) (int, map[string]any) {
		t.Helper()
		return callKey(t, a, method, path, token, ids.New(), body)
	}
	ok := func(method, path, token string, body any) map[string]any {
		t.Helper()
		code, m := do(method, path, token, body)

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
	want := func(status int, method, path, token string, body any) {
		t.Helper()

		if code, m := do(method, path, token, body); code != status {
			t.Fatalf("%s %s: %d, want %d: %v", method, path, code, status, m)
		}
	}

	// Bob is a member of Alice's organization, signed in to it.
	me := ok("GET", "/me", alice, nil)
	org := me["org"].(map[string]any)["id"].(string)
	ok("POST", "/orgs/"+org+"/invitations", alice, map[string]any{"email": "b@example.com", "role": "member"})
	signup := ok("POST", "/signup", "", map[string]any{"email": "b@example.com", "password": "a long enough pass"})
	own := signup["token"].(map[string]any)["secret"].(string)
	var verify, invitation string

	mails, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	for _, f := range mails {
		m, _ := os.ReadFile(f)
		tok := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindSubmatch(m)

		if !strings.Contains(string(m), "b@example.com") || tok == nil {
			continue
		}

		if strings.Contains(string(m), "invit") {
			invitation = string(tok[1])
		} else {
			verify = string(tok[1])
		}
	}
	ok("POST", "/verify-email", "", map[string]any{"token": verify})
	ok("POST", "/invitations/accept", own, map[string]any{"token": invitation})
	// A session made from a person's session is a person's too: this is how the console moves.
	bob := ok("POST", "/tokens", login("b@example.com", ""), map[string]any{"name": "s", "kind": "session", "expires_in_days": 1, "org_id": org, "scopes": []string{"db:read", "db:write"}})["secret"].(string)
	// One an API token made is not.
	minted := ok("POST", "/tokens", signedUp, map[string]any{"name": "s", "kind": "session", "expires_in_days": 1, "scopes": []string{"db:read", "db:write"}})["secret"].(string)
	apiToken := ok("POST", "/tokens", alice, map[string]any{"name": "ci", "scopes": []string{"db:read", "db:write", "db:admin"}})["secret"].(string)

	idOf := func(m map[string]any) string { return strings.TrimPrefix(fmt.Sprint(m["resource"]), "databases/") }
	docs := idOf(ok("POST", "/databases", alice, map[string]any{"name": "docs"}))
	put := func(db, token, path, content string, status int) {
		t.Helper()
		want(status, "PUT", "/databases/"+db+"/documents", token, map[string]any{"path": path, "content": content})
	}
	put(docs, alice, "a.md", "# one\n", 200)

	// Only a signed-in owner or admin turns review on or off.
	on := map[string]any{"config": map[string]any{"require_review": true}}
	want(403, "PATCH", "/databases/"+docs, apiToken, on)
	want(403, "PATCH", "/databases/"+docs, bob, on)
	ok("PATCH", "/databases/"+docs, alice, on)
	put(docs, alice, "a.md", "# direct\n", 403)
	want(403, "PATCH", "/databases/"+docs, apiToken, map[string]any{"config": map[string]any{"require_review": false}})

	br := idOf(ok("POST", "/databases/"+docs+"/branches", bob, map[string]any{"name": "pr"}))
	put(br, bob, "a.md", "# two\n", 200)
	merge := "/databases/" + br + "/merge"
	review := "/databases/" + br + "/review"

	want(409, "POST", merge, alice, nil) // nobody asked
	ok("POST", review, bob, map[string]any{"title": "second edition"})
	want(409, "POST", review, alice, nil)
	want(409, "POST", merge, alice, nil) // nobody approved

	// While it is open, SQL only reads: what a merge takes cannot change behind the reviewer.
	want(200, "POST", "/databases/"+br+"/sql", bob, map[string]any{"query": "SELECT path FROM documents"})
	want(403, "POST", "/databases/"+br+"/sql", bob, map[string]any{"query": "CREATE TABLE t (n INTEGER)"})

	revision := func() any { return ok("GET", review, alice, nil)["revision"] }
	seen := revision()
	want(403, "POST", review+"/approve", bob, map[string]any{"revision": seen})      // asked for it
	want(403, "POST", review+"/approve", apiToken, map[string]any{"revision": seen}) // not a person
	want(403, "POST", review+"/approve", minted, map[string]any{"revision": seen})   // nor by way of a session

	// A write after the reviewer looked: what they saw is not what would be approved.
	put(br, bob, "a.md", "# three\n", 200)
	want(409, "POST", review+"/approve", alice, map[string]any{"revision": seen})

	// A write after approval leaves it behind.
	ok("POST", review+"/approve", alice, map[string]any{"revision": revision()})
	put(br, bob, "a.md", "# four\n", 200)
	want(409, "POST", merge, bob, nil)

	got := ok("POST", review+"/approve", alice, map[string]any{"revision": revision()})
	if got["approved"] != true || got["approved_by"] != "a@example.com" {
		t.Fatalf("approved: %v", got)
	}
	ok("POST", merge, bob, nil)

	content := func() string {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"query": "SELECT content FROM blocks"})
		_, body := call(t, a.Handler, "POST", "/databases/"+docs+"/sql", alice, json.RawMessage(b))

		return string(body)
	}
	if c := content(); !strings.Contains(c, "four") {
		t.Fatalf("not merged: %s", c)
	}

	// The approval was spent with the merge, and the review is over.
	want(404, "GET", review, alice, nil)
	want(409, "POST", merge, bob, nil)
	ok("POST", "/databases/"+br+"/reset", bob, nil)
	put(br, bob, "a.md", "# five\n", 200)

	// Past the review: not for a member, nor for a token; an owner who says so.
	past := map[string]any{"bypass_review": true}
	want(403, "POST", merge, bob, past)
	want(403, "POST", merge, apiToken, past)
	want(403, "POST", "/databases/"+br+"/revert-merge", bob, nil)
	ok("POST", merge, alice, past)

	if c := content(); !strings.Contains(c, "five") {
		t.Fatalf("not merged past review: %s", c)
	}

	// Nobody approves what they changed, whoever asked.
	ok("POST", review, alice, nil)

	if got := ok("GET", review, alice, nil); fmt.Sprint(got["changed_by"]) != "[b@example.com]" {
		t.Fatalf("changed by: %v", got)
	}
	want(403, "POST", review+"/approve", bob, map[string]any{"revision": revision()})

	// Reading is not changing, before the review is asked for either; changing by SQL is.
	br2 := idOf(ok("POST", "/databases/"+docs+"/branches", alice, map[string]any{"name": "pr-two"}))
	want(200, "POST", "/databases/"+br2+"/sql", bob, map[string]any{"query": "SELECT path FROM documents"})
	want(200, "POST", "/databases/"+br2+"/sql", signedUp, map[string]any{"query": "CREATE TABLE notes (n INTEGER)"})
	review = "/databases/" + br2 + "/review"
	ok("POST", review, alice, nil)

	if got := ok("POST", review+"/approve", bob, map[string]any{"revision": revision()}); got["approved_by"] != "b@example.com" || fmt.Sprint(got["changed_by"]) != "[a@example.com]" {
		t.Fatalf("approved: %v", got)
	}

	// Those who could approve were mailed, and whoever asked was told of the approval.
	mailed := func(to, subject string) bool {
		files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
		for _, f := range files {
			if m, _ := os.ReadFile(f); strings.Contains(string(m), to) && strings.Contains(string(m), subject) {
				return true
			}
		}

		return false
	}
	for _, m := range [][2]string{{"To: a@example.com", "Review requested: pr"}, {"To: b@example.com", "Review requested: pr-two"}, {"To: a@example.com", "Approved: pr-two"}} {
		for end := time.Now().Add(5 * time.Second); !mailed(m[0], m[1]); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no mail %v", m)
			}
		}
	}

	if mailed("To: a@example.com", "Review requested: pr-two") {
		t.Fatal("mailed to whoever asked")
	}
}

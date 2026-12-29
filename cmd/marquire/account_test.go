package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/harehare/marquire/client"
)

func TestTokenCreateListAndRevoke(t *testing.T) {
	startService(t)

	_, _, err := run(t, tokenCmd)
	wantErr(t, err, "usage: marquire token")

	_, _, err = run(t, tokenCmd, "frob")
	wantErr(t, err, "unknown token command")

	// A name is required, and a database the token is limited to has to exist.
	_, _, err = run(t, tokenCmd, "create")
	wantErr(t, err, "give the token a name")

	_, _, err = run(t, tokenCmd, "create", "-name", "ci", "-db", "ghost")
	wantErr(t, err)

	mustDB(t, "create", "docs")

	secret, errOut, err := run(t, tokenCmd, "create", "-name", "ci", "-scope", "db:read,db:write", "-days", "30", "-db", "docs")
	if err != nil || len(strings.TrimSpace(secret)) < 20 || !strings.Contains(errOut, "only once") {
		t.Fatalf("create: %q %q %v", secret, errOut, err)
	}

	if out, _, err := run(t, tokenCmd, "create", "named"); err != nil || len(strings.TrimSpace(out)) < 20 {
		t.Fatalf("name first: %q %v", out, err)
	}

	out, _, err := run(t, tokenCmd, "ls")
	if err != nil || !strings.Contains(out, "ci") || !strings.Contains(out, "db:read,db:write") || !strings.Contains(out, "SCOPES") {
		t.Fatalf("ls: %q %v", out, err)
	}

	// Revoke it by the id the list shows.
	var id string

	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 2 && f[0] == "ci" {
			id = f[1]
		}
	}

	if id == "" {
		t.Fatalf("no id in %q", out)
	}

	if _, _, err := run(t, tokenCmd, "rm", id); err != nil {
		t.Fatal(err)
	}

	if out, _, _ := run(t, tokenCmd, "ls"); strings.Contains(out, "\nci ") {
		t.Fatalf("still listed: %q", out)
	}

	_, _, err = run(t, tokenCmd, "rm")
	wantErr(t, err, "usage: marquire token rm")
}

func TestABackupIsMadeAndListed(t *testing.T) {
	startService(t)

	_, _, err := run(t, backupCmd, "ls")
	wantErr(t, err, "usage: marquire backup")

	_, _, err = run(t, backupCmd, "ls", "ghost")
	wantErr(t, err)

	mustDB(t, "create", "docs")

	out, _, err := run(t, backupCmd, "ls", "docs")
	if err != nil || !strings.HasPrefix(out, "ID") {
		t.Fatalf("an empty list is still a table: %q %v", out, err)
	}

	_, _, err = run(t, backupCmd, "frob", "docs")
	wantErr(t, err, "unknown backup command")

	_, _, err = run(t, backupCmd, "restore", "docs", "only-an-id")
	wantErr(t, err, "usage: marquire backup restore")

	_, _, err = run(t, backupCmd, "download", "docs")
	wantErr(t, err, "usage: marquire backup download")
}

func TestSessionsAreListedAndSignedOut(t *testing.T) {
	startService(t)

	_, _, err := run(t, sessionCmd)
	wantErr(t, err, "usage: marquire session")

	out, _, err := run(t, sessionCmd, "ls")
	if err != nil || !strings.Contains(out, "SIGNED IN") {
		t.Fatalf("ls: %q %v", out, err)
	}

	out, _, err = run(t, sessionCmd, "rm-others")
	if err != nil || !strings.Contains(out, "signed out") {
		t.Fatalf("rm-others: %q %v", out, err)
	}

	_, _, err = run(t, sessionCmd, "rm")
	wantErr(t, err, "usage: marquire session rm")

	_, _, err = run(t, sessionCmd, "frob")
	wantErr(t, err, "unknown session command")
}

func TestAccessOfMembers(t *testing.T) {
	s := startService(t)
	ctx := t.Context()
	mustDB(t, "create", "docs")

	if out, _, err := run(t, memberCmd, "access"); err != nil || strings.TrimSpace(out) != "write" {
		t.Fatalf("member access: %q %v", out, err)
	}

	if _, _, err := run(t, memberCmd, "access", "read"); err != nil {
		t.Fatal(err)
	}

	me, err := s.c.Me(ctx)
	if err != nil || me.Org.MemberAccess != client.AccessRead {
		t.Fatalf("%+v %v", me.Org, err)
	}

	if out := mustDB(t, "access", "docs"); !strings.Contains(out, "user@example.com") || !strings.Contains(out, "the role") {
		t.Fatalf("db access: %q", out)
	}

	// An owner may change every database, whatever is asked for.
	_, _, err = db(t, "access", "docs", "user@example.com", "read")
	wantErr(t, err, "owner")

	_, _, err = db(t, "access")
	wantErr(t, err, "usage: marquire db access")
}

func TestMembersAndInvitations(t *testing.T) {
	startService(t)

	out, _, err := run(t, memberCmd, "ls")
	if err != nil || !strings.Contains(out, "user@example.com") || !strings.Contains(out, "owner") {
		t.Fatalf("member ls: %q %v", out, err)
	}

	_, _, err = run(t, memberCmd)
	wantErr(t, err, "usage: marquire member")

	_, _, err = run(t, memberCmd, "rm")
	wantErr(t, err, "usage: marquire member rm")

	_, _, err = run(t, memberCmd, "role", "user@example.com", "member")
	wantErr(t, err, "at least one owner")

	if out, _, err := run(t, memberCmd, "role", "USER@example.com", "owner"); err != nil || !strings.Contains(out, "user@example.com is now owner") {
		t.Fatalf("member role: %q %v", out, err)
	}

	_, _, err = run(t, memberCmd, "rm", "nobody@example.com")
	wantErr(t, err, "is not a member")

	_, _, err = run(t, inviteCmd)
	wantErr(t, err, "usage: marquire invite")

	if _, _, err := run(t, inviteCmd, "create", "friend@example.com", "-role", "admin"); err != nil {
		t.Fatalf("invite create: %v", err)
	}

	out, _, err = run(t, inviteCmd, "ls")
	if err != nil || !strings.Contains(out, "friend@example.com") {
		t.Fatalf("invite ls: %q %v", out, err)
	}

	_, _, err = run(t, inviteCmd, "create", "x@example.com", "-role", "emperor")
	wantErr(t, err)
}

func TestActivityShowsWhatWasDone(t *testing.T) {
	startService(t)
	mustDB(t, "create", "docs")
	mustDB(t, "protect", "docs")

	out, _, err := run(t, activityCmd)
	if err != nil || !strings.HasPrefix(out, "TIME") || !strings.Contains(out, "database.create") || !strings.Contains(out, "database.update") {
		t.Fatalf("activity: %q %v", out, err)
	}

	out, _, err = run(t, activityCmd, "-action", "database.update", "-n", "5")
	if err != nil || strings.Contains(out, "database.create") || !strings.Contains(out, "database.update") {
		t.Fatalf("filtered: %q %v", out, err)
	}
}

func TestUsageIsPrintedAsJSON(t *testing.T) {
	startService(t)
	mustDB(t, "create", "docs")

	out, _, err := run(t, usageCmd)
	if err != nil || !strings.Contains(out, `"month"`) {
		t.Fatalf("usage: %q %v", out, err)
	}

	_, _, err = run(t, usageCmd, "-month", "not-a-month")
	wantErr(t, err)
}

func TestWebhooksAreManaged(t *testing.T) {
	startService(t)

	_, _, err := run(t, webhookCmd)
	wantErr(t, err, "usage: marquire webhook")

	_, _, err = run(t, webhookCmd, "pause")
	wantErr(t, err, "usage: marquire webhook pause")

	out, _, err := run(t, webhookCmd, "ls")
	if err != nil || !strings.HasPrefix(out, "ID") {
		t.Fatalf("ls: %q %v", out, err)
	}

	_, _, err = run(t, webhookCmd, "frob")
	wantErr(t, err, "unknown webhook command")
}

func TestVerifyEmail(t *testing.T) {
	sv := startService(t)
	c := client.New(os.Getenv("MARQUIRE_URL"), "")
	res, err := c.Signup(t.Context(), "new@example.com", "a long enough pass", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MARQUIRE_TOKEN", res.Secret())

	if _, _, err := run(t, verifyCmd, "-resend"); err != nil {
		t.Fatal(err)
	}
	_, _, err = run(t, verifyCmd, strings.Repeat("a", 26))
	wantErr(t, err, "wrong, used or expired")

	mails, _ := filepath.Glob(filepath.Join(sv.dir, "mailbox", "*.txt"))
	slices.Sort(mails)
	text, err := os.ReadFile(mails[len(mails)-1])
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`marquire verify ([a-z2-7]{26})`).FindSubmatch(text)
	if m == nil {
		t.Fatalf("no command in %s", text)
	}

	if out, _, err := run(t, verifyCmd, string(m[1])); err != nil || !strings.Contains(out, "confirmed") {
		t.Fatalf("verify: %q %v", out, err)
	}
}

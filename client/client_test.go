package client_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
)

// start runs the real service (fake provisioner, SQLite) and returns a client with a verified account.
func start(t *testing.T) *client.Client {
	c, _ := startAt(t)
	return c
}

// startAt also returns the mailbox directory.
func startAt(t *testing.T) (*client.Client, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")

	a, err := app.Open(context.Background(), app.Settings{DataDir: dir, ProvisionerURL: "fake:" + filepath.Join(dir, "plane")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); a.Close() })

	go a.RunJobs(ctx)
	srv := httptest.NewServer(a.Handler)
	t.Cleanup(srv.Close)

	c := client.New(srv.URL, "")
	c.PollInterval = 20 * time.Millisecond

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

	return c, dir
}

func TestLifecycle(t *testing.T) {
	c := start(t)
	ctx := context.Background()

	me, err := c.Me(ctx)
	if err != nil || me.User.Email != "user@example.com" {
		t.Fatalf("me = %+v, %v", me, err)
	}

	db, err := c.CreateDatabase(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}

	if db.State != "active" || db.Name != "notes" {
		t.Fatalf("db = %+v", db)
	}

	if got, err := c.FindDatabase(ctx, "notes"); err != nil || got.ID != db.ID {
		t.Fatalf("find by name = %+v, %v", got, err)
	}

	if got, err := c.FindDatabase(ctx, db.ID); err != nil || got.Name != "notes" {
		t.Fatalf("find by id = %+v, %v", got, err)
	}

	tok, err := c.CreateToken(ctx, "reader", []string{"db:read"}, 7, []string{db.ID})
	if err != nil || tok.Secret == "" {
		t.Fatalf("token = %+v, %v", tok, err)
	}

	toks, err := c.ListTokens(ctx)
	if err != nil || len(toks) < 2 {
		t.Fatalf("tokens = %+v, %v", toks, err)
	}

	if err := c.RevokeToken(ctx, tok.Token.ID); err != nil {
		t.Fatal(err)
	}

	if err := c.DeleteDatabase(ctx, db.ID); err != nil {
		t.Fatal(err)
	}

	dbs, err := c.ListDatabases(ctx)
	if err != nil || len(dbs) != 0 {
		t.Fatalf("after delete: %+v, %v", dbs, err)
	}
}

func TestProblemsAreTyped(t *testing.T) {
	c := start(t)
	_, err := c.GetDatabase(context.Background(), "00000000-0000-7000-8000-000000000000")

	var e *client.Error
	if !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("err = %v", err)
	}

	if _, err := (&client.Client{BaseURL: c.BaseURL}).Me(context.Background()); !errors.As(err, &e) || e.Status != 401 {
		t.Fatalf("unauthenticated: %v", err)
	}
}

// mailToken returns the token in the newest mail to the address whose subject contains subject.
func mailToken(t *testing.T, dir, to, subject string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	var found string

	for _, f := range files { // names start with a timestamp: later files are newer
		b, _ := os.ReadFile(f)

		text := string(b)
		if strings.Contains(text, "To: "+to+"\n") && strings.Contains(text, "Subject: ") && strings.Contains(strings.SplitN(text, "\n", 3)[1], subject) {
			if m := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindStringSubmatch(text); m != nil {
				found = m[1]
			}
		}
	}

	if found == "" {
		t.Fatalf("no %q mail with a token for %s", subject, to)
	}

	return found
}

func TestPasswordResetAndChange(t *testing.T) {
	c, dir := startAt(t)
	ctx := context.Background()
	anon := client.New(c.BaseURL, "")

	if err := anon.RequestPasswordReset(ctx, "nobody@example.com"); err != nil {
		t.Fatalf("an unknown address must look the same: %v", err)
	}

	if err := anon.RequestPasswordReset(ctx, "user@example.com"); err != nil {
		t.Fatal(err)
	}

	tok := mailToken(t, dir, "user@example.com", "Reset")
	if err := anon.ConfirmPasswordReset(ctx, tok, "a brand new passphrase", ""); err != nil {
		t.Fatal(err)
	}

	var e *client.Error
	if _, err := c.Me(ctx); !errors.As(err, &e) || e.Status != 401 {
		t.Fatalf("the old token should be revoked: %v", err)
	}

	res, err := anon.Login(ctx, "user@example.com", "a brand new passphrase", "", "")
	if err != nil {
		t.Fatal(err)
	}

	c.Token = res.Secret()
	if err := c.ChangePassword(ctx, "wrong password!!", "yet another passphrase"); !errors.As(err, &e) || e.Status != 403 {
		t.Fatalf("wrong current password: %v", err)
	}

	if err := c.ChangePassword(ctx, "a brand new passphrase", "yet another passphrase"); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Me(ctx); err != nil {
		t.Fatalf("the calling token should survive a change: %v", err)
	}
}

func TestInvitations(t *testing.T) {
	c, dir := startAt(t)
	ctx := context.Background()
	me, _ := c.Me(ctx)

	inv, err := c.Invite(ctx, me.Org.ID, "guest@example.com", "member")
	if err != nil || inv.Role != "member" {
		t.Fatalf("%+v %v", inv, err)
	}

	if got, err := c.ListInvitations(ctx, me.Org.ID); err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}

	guest := client.New(c.BaseURL, "")

	res, err := guest.Signup(ctx, "guest@example.com", "a long enough pass", "")
	if err != nil {
		t.Fatal(err)
	}

	guest.Token = res.Secret()
	if err := guest.VerifyEmail(ctx, mailToken(t, dir, "guest@example.com", "Confirm")); err != nil {
		t.Fatal(err)
	}

	org, err := guest.AcceptInvitation(ctx, mailToken(t, dir, "guest@example.com", "invited"))
	if err != nil || org.ID != me.Org.ID || org.Role != "member" {
		t.Fatalf("%+v %v", org, err)
	}

	ms, err := c.ListMembers(ctx, me.Org.ID)
	if err != nil || len(ms) != 2 {
		t.Fatalf("%+v %v", ms, err)
	}

	for _, m := range ms {
		if m.Email == "guest@example.com" {
			if err := c.RemoveMember(ctx, me.Org.ID, m.UserID); err != nil {
				t.Fatal(err)
			}
		}
	}

	evs, err := c.AuditLog(ctx, me.Org.ID, "invitation.", 10)
	if err != nil || len(evs) != 2 || evs[0].Action != "invitation.accept" || evs[1].Action != "invitation.create" {
		t.Fatalf("audit log: %+v %v", evs, err)
	}

	inv2, err := c.Invite(ctx, me.Org.ID, "other@example.com", "admin")
	if err != nil {
		t.Fatal(err)
	}

	if err := c.RevokeInvitation(ctx, me.Org.ID, inv2.ID); err != nil {
		t.Fatal(err)
	}
}

func TestWebhooks(t *testing.T) {
	c, _ := startAt(t)
	ctx := context.Background()
	me, _ := c.Me(ctx)

	made, err := c.CreateWebhook(ctx, me.Org.ID, "https://hooks.example.com/x", []string{"operation.failed"}, "ops")
	if err != nil || !strings.HasPrefix(made.Secret, "whsec_") || made.Webhook.Description != "ops" {
		t.Fatalf("%+v %v", made, err)
	}

	var e *client.Error
	if _, err := c.CreateWebhook(ctx, me.Org.ID, "http://insecure.example.com", []string{"*"}, ""); !errors.As(err, &e) || e.Status != 422 {
		t.Fatalf("an http URL should be refused: %v", err)
	}

	ws, err := c.ListWebhooks(ctx, me.Org.ID)
	if err != nil || len(ws) != 1 || !ws[0].Enabled {
		t.Fatalf("%+v %v", ws, err)
	}

	if w, err := c.SetWebhookEnabled(ctx, me.Org.ID, made.Webhook.ID, false); err != nil || w.Enabled {
		t.Fatalf("%+v %v", w, err)
	}

	if d, err := c.TestWebhook(ctx, me.Org.ID, made.Webhook.ID); err != nil || d.EventType != "webhook.test" {
		t.Fatalf("%+v %v", d, err)
	}

	if ds, err := c.WebhookDeliveries(ctx, me.Org.ID, made.Webhook.ID); err != nil || len(ds) != 1 {
		t.Fatalf("%+v %v", ds, err)
	}

	if err := c.DeleteWebhook(ctx, me.Org.ID, made.Webhook.ID); err != nil {
		t.Fatal(err)
	}
}

func TestStatusNeedsNoToken(t *testing.T) {
	c, _ := startAt(t)
	anon := client.New(c.BaseURL, "")

	st, err := anon.Status(context.Background())
	if err != nil || st.Status != "operational" || len(st.Components) < 4 {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestSessions(t *testing.T) {
	c := start(t)
	ctx := context.Background()

	laptop, err := c.Login(ctx, "user@example.com", "a long enough pass", "", "")
	if err != nil {
		t.Fatal(err)
	}
	c.UserAgent = "marquire-test/1"

	phone, err := c.Login(ctx, "user@example.com", "a long enough pass", "", "")
	if err != nil {
		t.Fatal(err)
	}
	here := client.New(c.BaseURL, phone.Secret())

	ss, err := here.ListSessions(ctx)
	if err != nil || len(ss) != 2 {
		t.Fatalf("%+v %v", ss, err)
	}
	var cur, other client.Session

	for _, s := range ss {
		if s.Current {
			cur = s
		} else {
			other = s
		}
	}

	if cur.ID != phone.Token.Token.ID || cur.UserAgent != "marquire-test/1" || other.ID != laptop.Token.Token.ID || other.UserAgent != "marquire-go-client" {
		t.Fatalf("which is which: %+v / %+v", cur, other)
	}

	if err := here.RevokeSession(ctx, other.ID); err != nil {
		t.Fatal(err)
	}

	var e *client.Error
	if err := here.RevokeSession(ctx, other.ID); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("a second revoke: %v", err)
	}

	if n, err := here.RevokeOtherSessions(ctx); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}

	if err := here.RevokeSession(ctx, cur.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := here.Me(ctx); !errors.As(err, &e) || e.Status != 401 {
		t.Fatalf("after logging out: %v", err)
	}
}

func TestOAuthWithoutAProviderConfigured(t *testing.T) {
	c := start(t)

	ctx := context.Background()
	if ps, err := c.OAuthProviders(ctx); err != nil || len(ps) != 0 {
		t.Fatalf("%+v %v", ps, err)
	}

	if ids, err := c.ListIdentities(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("%+v %v", ids, err)
	}

	var e *client.Error
	if _, err := c.ExchangeOAuthCode(ctx, "nonsense", ""); !errors.As(err, &e) || e.Status != 400 {
		t.Fatalf("a bad code: %v", err)
	}

	if err := c.UnlinkOAuthProvider(ctx, "github"); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("nothing to unlink: %v", err)
	}
}

func TestDatabaseSettings(t *testing.T) {
	c := start(t)
	ctx := context.Background()
	timeout, rps, logged := 30, 100, true

	db, err := c.CreateDatabaseWith(ctx, client.DatabaseSpec{Name: "notes", Config: &client.DatabaseConfig{TimeoutS: &timeout, AccessLog: &logged}})
	if err != nil {
		t.Fatal(err)
	}

	if db.Config.TimeoutS == nil || *db.Config.TimeoutS != timeout {
		t.Fatalf("created config = %+v", db.Config)
	}

	got, err := c.UpdateDatabase(ctx, db.ID, client.DatabasePatch{Name: "renamed", Config: &client.DatabaseConfig{RateLimitRPS: &rps}})
	if err != nil {
		t.Fatal(err)
	}

	if got.ID != db.ID || got.Name != "renamed" {
		t.Fatalf("updated = %+v", got)
	}

	// A field the patch leaves out keeps its value.
	if got.Config.TimeoutS == nil || *got.Config.TimeoutS != timeout || got.Config.RateLimitRPS == nil || *got.Config.RateLimitRPS != rps {
		t.Fatalf("updated config = %+v", got.Config)
	}
}

func TestBranchAndAnIdleTime(t *testing.T) {
	c := start(t)
	ctx := context.Background()

	idle := 600
	src, err := c.CreateDatabaseWith(ctx, client.DatabaseSpec{Name: "docs", Config: &client.DatabaseConfig{IdleAfterS: &idle}})
	if err != nil {
		t.Fatal(err)
	}

	if src.Config.IdleAfterS == nil || *src.Config.IdleAfterS != 600 {
		t.Fatalf("config = %+v", src.Config)
	}

	br, err := c.Branch(ctx, src.ID, "preview", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if br.State != "active" || br.Branch == nil || br.Branch.DatabaseID != src.ID || br.Config.IdleAfterS != nil {
		t.Fatalf("branch = %+v", br)
	}

	if exp, err := time.Parse(time.RFC3339, br.Branch.ExpireTime); err != nil || time.Until(exp) > time.Hour || time.Until(exp) < 55*time.Minute {
		t.Fatalf("expires %q: %v", br.Branch.ExpireTime, err)
	}

	// The source is where it was, and the branch is a database of its own that can go early.
	if got, _ := c.GetDatabase(ctx, src.ID); got.State != "active" || got.Branch != nil {
		t.Fatalf("source = %+v", got)
	}

	// The fake provisioner has no instance to start: the answer says so, as the data path would.
	if _, err := c.Wake(ctx, src.ID); err == nil {
		t.Fatal("waking a database that has no instance succeeded")
	}

	if err := c.DeleteDatabase(ctx, br.ID); err != nil {
		t.Fatal(err)
	}
}

func TestProtectAndUnprotectADatabase(t *testing.T) {
	c := start(t)
	ctx := context.Background()
	on, off := true, false

	db, err := c.CreateDatabaseWith(ctx, client.DatabaseSpec{Name: "prod"})
	if err != nil {
		t.Fatal(err)
	}

	if db.Config.Protected != nil {
		t.Fatalf("protected from the start: %+v", db.Config)
	}

	got, err := c.UpdateDatabase(ctx, db.ID, client.DatabasePatch{Config: &client.DatabaseConfig{Protected: &on}})
	if err != nil || got.Config.Protected == nil || !*got.Config.Protected {
		t.Fatalf("protect: %+v %v", got.Config, err)
	}

	// Another change leaves it as it is.
	rps := 10

	got, err = c.UpdateDatabase(ctx, db.ID, client.DatabasePatch{Config: &client.DatabaseConfig{RateLimitRPS: &rps}})
	if err != nil || got.Config.Protected == nil || !*got.Config.Protected {
		t.Fatalf("an unrelated update: %+v %v", got.Config, err)
	}

	// It cannot be deleted while it is.
	if err := c.DeleteDatabase(ctx, db.ID); err == nil {
		t.Fatal("a protected database was deleted")
	}

	got, err = c.UpdateDatabase(ctx, db.ID, client.DatabasePatch{Config: &client.DatabaseConfig{Protected: &off}})
	if err != nil || got.Config.Protected == nil || *got.Config.Protected {
		t.Fatalf("unprotect: %+v %v", got.Config, err)
	}

	if err := c.DeleteDatabase(ctx, db.ID); err != nil {
		t.Fatalf("delete after unprotecting: %v", err)
	}
}

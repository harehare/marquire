package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/store"
)

func TestFullFlowMatchesOpenAPI(t *testing.T) {
	e := newEnv(t)

	alice := e.signup("Alice@Example.com")
	if alice.Email != "alice@example.com" {
		t.Fatalf("email not normalized: %q", alice.Email)
	}

	// Until the email is confirmed the account can read but not change anything.
	problem(t, e.do("POST", "/databases", alice.Token, map[string]any{"name": "docs"}, "Idempotency-Key", key()), 403, "email-not-verified")

	if r := e.do("GET", "/databases", alice.Token, nil); r.Status != 200 {
		t.Fatalf("unverified read: %d", r.Status)
	}
	e.verify(alice)

	id, op := e.createDB(alice.Token, "docs")
	if op.State != "pending" || op.Target != "databases/"+id || op.Type != "create_database" {
		t.Fatalf("op = %+v", op)
	}

	d, etag := e.getDB(alice.Token, id)
	if d.State != "creating" || d.Version != 1 || etag != `"1"` || d.Name != "docs" {
		t.Fatalf("db = %+v etag %s", d, etag)
	}

	// Update: rename and config in one change; needs If-Match; bumps version and generation.
	r := e.do("PATCH", "/databases/"+id, alice.Token, map[string]any{"name": "handbook", "config": map[string]any{"timeout_s": 20}},
		"If-Match", etag, "Idempotency-Key", key())
	if r.Status != 202 || !strings.HasPrefix(r.Header.Get("Location"), "/v1/operations/") {
		t.Fatalf("patch: %d %v %s", r.Status, r.Header, r.Body)
	}

	d, etag = e.getDB(alice.Token, id)
	if d.Name != "handbook" || d.Version != 2 || d.Generation != 2 || *d.Config.TimeoutS != 20 || etag != `"2"` {
		t.Fatalf("after patch: %+v", d)
	}

	// Backups.
	r = e.do("POST", "/databases/"+id+"/backups", alice.Token, nil, "Idempotency-Key", key())
	var bop gen.Operation
	r.decode(t, &bop)

	if r.Status != 202 || bop.Type != "create_backup" || !strings.HasPrefix(*bop.Resource, "backups/") {
		t.Fatalf("backup op: %d %+v", r.Status, bop)
	}
	var bl gen.BackupList
	e.do("GET", "/databases/"+id+"/backups", alice.Token, nil).decode(t, &bl)

	if len(bl.Items) != 1 || bl.Items[0].State != "pending" || bl.Items[0].DatabaseId != id {
		t.Fatalf("backups = %+v", bl)
	}

	if r := e.do("GET", "/backups/"+bl.Items[0].Id, alice.Token, nil); r.Status != 200 {
		t.Fatalf("get backup: %d", r.Status)
	}

	// Operations: list by target, cancel a pending one, no second cancel.
	var ol gen.OperationList
	e.do("GET", "/operations?target=databases/"+id, alice.Token, nil).decode(t, &ol)

	if len(ol.Items) != 3 {
		t.Fatalf("operations = %d", len(ol.Items))
	}

	if r := e.do("POST", "/operations/"+op.Id+"/cancel", alice.Token, nil); r.Status != 200 {
		t.Fatalf("cancel: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("POST", "/operations/"+op.Id+"/cancel", alice.Token, nil), 409, "conflict")

	// Delete: afterwards it is deleting and read-only.
	if r := e.do("DELETE", "/databases/"+id, alice.Token, nil, "If-Match", etag, "Idempotency-Key", key()); r.Status != 202 {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}

	d, etag = e.getDB(alice.Token, id)
	if d.State != "deleting" {
		t.Fatalf("state = %s", d.State)
	}
	problem(t, e.do("PATCH", "/databases/"+id, alice.Token, map[string]any{"mqdb_version": "0.5.0"}, "If-Match", etag, "Idempotency-Key", key()), 409, "conflict")
	problem(t, e.do("POST", "/databases/"+id+"/backups", alice.Token, nil, "Idempotency-Key", key()), 409, "conflict")
	// A backup that is still being taken cannot be deleted: its job would lose the record.
	problem(t, e.do("DELETE", "/backups/"+bl.Items[0].Id, alice.Token, nil), 409, "conflict")
	var me gen.Me
	e.do("GET", "/me", alice.Token, nil).decode(t, &me)

	if err := e.store.SetBackupStatus(context.Background(), ids.OrgID(me.Org.Id), bl.Items[0].Id, "available", 10); err != nil {
		t.Fatal(err)
	}

	if r := e.do("DELETE", "/backups/"+bl.Items[0].Id, alice.Token, nil); r.Status != 204 {
		t.Fatalf("delete backup: %d", r.Status)
	}
	problem(t, e.do("GET", "/backups/"+bl.Items[0].Id, alice.Token, nil), 404, "not-found")
}

func TestRenameKeepsIDAndRejectsTakenName(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	a, _ := e.createDB(u.Token, "alpha")
	b, _ := e.createDB(u.Token, "beta")
	_, etag := e.getDB(u.Token, b)
	problem(t, e.do("PATCH", "/databases/"+b, u.Token, map[string]any{"name": "alpha"}, "If-Match", etag, "Idempotency-Key", key()), 409, "conflict")

	d, _ := e.getDB(u.Token, a)
	if d.Id != a || d.Name != "alpha" {
		t.Fatalf("db = %+v", d)
	}
	// A failed rename changed nothing.
	if d, _ := e.getDB(u.Token, b); d.Version != 1 || d.Name != "beta" {
		t.Fatalf("beta = %+v", d)
	}
}

func TestIdempotency(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	const k = "same-key-0001"
	body := map[string]any{"name": "docs"}

	first := e.do("POST", "/databases", u.Token, body, "Idempotency-Key", k)

	second := e.do("POST", "/databases", u.Token, body, "Idempotency-Key", k)
	if first.Status != 202 || second.Status != 202 {
		t.Fatalf("status %d / %d", first.Status, second.Status)
	}
	var a, b gen.Operation
	first.decode(t, &a)
	second.decode(t, &b)

	if a.Id != b.Id {
		t.Fatalf("replay created a second operation: %s vs %s", a.Id, b.Id)
	}
	var dl gen.DatabaseList
	var ol gen.OperationList
	e.do("GET", "/databases", u.Token, nil).decode(t, &dl)
	e.do("GET", "/operations", u.Token, nil).decode(t, &ol)

	if len(dl.Items) != 1 || len(ol.Items) != 1 {
		t.Fatalf("databases=%d operations=%d, want 1 and 1", len(dl.Items), len(ol.Items))
	}
	problem(t, e.do("POST", "/databases", u.Token, map[string]any{"name": "other"}, "Idempotency-Key", k), 422, "idempotency-key-reused")
	problem(t, e.do("POST", "/databases", u.Token, body, "Idempotency-Key", "another-key-02"), 409, "conflict")
	e.advance(25 * time.Hour)
	problem(t, e.do("POST", "/databases", u.Token, body, "Idempotency-Key", k), 409, "conflict") // expired key runs again
	problem(t, e.do("POST", "/databases", u.Token, body), 400, "bad-request")                    // missing key
}

func TestIdempotencyConcurrent(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	var wg sync.WaitGroup

	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := e.do("POST", "/databases", u.Token, map[string]any{"name": "docs"}, "Idempotency-Key", "concurrent-key-1")
			var op gen.Operation
			_ = json.Unmarshal(r.Body, &op)
			got[i] = op.Id
		}()
	}
	wg.Wait()

	for _, id := range got {
		if id == "" || id != got[0] {
			t.Fatalf("operation ids differ: %v", got)
		}
	}
	var dl gen.DatabaseList
	e.do("GET", "/databases", u.Token, nil).decode(t, &dl)

	if len(dl.Items) != 1 {
		t.Fatalf("created %d databases", len(dl.Items))
	}
}

func TestOptimisticLocking(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	id, _ := e.createDB(u.Token, "docs")
	_, etag := e.getDB(u.Token, id)
	patch := map[string]any{"config": map[string]any{"rate_limit_rps": 10}}

	problem(t, e.do("PATCH", "/databases/"+id, u.Token, patch, "Idempotency-Key", key()), 428, "precondition-required")

	if r := e.do("PATCH", "/databases/"+id, u.Token, patch, "If-Match", etag, "Idempotency-Key", key()); r.Status != 202 {
		t.Fatalf("first writer: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("PATCH", "/databases/"+id, u.Token, patch, "If-Match", etag, "Idempotency-Key", key()), 412, "precondition-failed")
	problem(t, e.do("DELETE", "/databases/"+id, u.Token, nil, "If-Match", `"garbage"`, "Idempotency-Key", key()), 412, "precondition-failed")

	if d, _ := e.getDB(u.Token, id); d.Version != 2 || d.State == "deleting" {
		t.Fatalf("db = %+v", d)
	}
}

func TestTenantIsolation(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.verifiedUser("alice@example.com"), e.verifiedUser("bob@example.com")

	dbID, op := e.createDB(alice.Token, "secret-docs")
	e.do("POST", "/databases/"+dbID+"/backups", alice.Token, nil, "Idempotency-Key", key())
	var bl gen.BackupList
	e.do("GET", "/databases/"+dbID+"/backups", alice.Token, nil).decode(t, &bl)
	_, etag := e.getDB(alice.Token, dbID)
	var al gen.TokenList
	e.do("GET", "/tokens", alice.Token, nil).decode(t, &al)

	// Bob sees none of it and cannot change it; every probe looks like "not found".
	problem(t, e.do("GET", "/databases/"+dbID, bob.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/operations/"+op.Id, bob.Token, nil), 404, "not-found")
	problem(t, e.do("POST", "/operations/"+op.Id+"/cancel", bob.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/backups/"+bl.Items[0].Id, bob.Token, nil), 404, "not-found")
	problem(t, e.do("DELETE", "/backups/"+bl.Items[0].Id, bob.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/databases/"+dbID+"/backups", bob.Token, nil), 404, "not-found")
	problem(t, e.do("POST", "/databases/"+dbID+"/backups", bob.Token, nil, "Idempotency-Key", key()), 404, "not-found")
	problem(t, e.do("PATCH", "/databases/"+dbID, bob.Token, map[string]any{"mqdb_version": "9.9.9"}, "If-Match", etag, "Idempotency-Key", key()), 404, "not-found")
	problem(t, e.do("DELETE", "/databases/"+dbID, bob.Token, nil, "If-Match", etag, "Idempotency-Key", key()), 404, "not-found")
	problem(t, e.do("DELETE", "/tokens/"+al.Items[0].Id, bob.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/orgs/"+string(alice.OrgID), bob.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/orgs/"+string(alice.OrgID)+"/members", bob.Token, nil), 404, "not-found")
	problem(t, e.do("POST", "/tokens", bob.Token, map[string]any{"name": "x", "scopes": []string{"db:read"}, "org_id": alice.OrgID}), 403, "forbidden")

	for _, p := range []string{"/databases", "/operations", "/tokens", "/orgs"} {
		r := e.do("GET", p, bob.Token, nil)
		for _, secret := range []string{"secret-docs", op.Id, al.Items[0].Id, string(alice.OrgID), alice.Email} {
			if strings.Contains(string(r.Body), secret) {
				t.Fatalf("GET %s leaked %q: %s", p, secret, r.Body)
			}
		}
	}
	// The same database name and the same Idempotency-Key are independent per org.
	var ops [2]gen.Operation

	for i, tok := range []string{alice.Token, bob.Token} {
		r := e.do("POST", "/databases", tok, map[string]any{"name": "shared-name"}, "Idempotency-Key", "same-key-for-both")
		if r.Status != 202 {
			t.Fatalf("create shared-name: %d %s", r.Status, r.Body)
		}
		r.decode(t, &ops[i])
	}

	if ops[0].Id == ops[1].Id {
		t.Fatal("two orgs shared one operation")
	}

	if d, _ := e.getDB(alice.Token, dbID); d.Version != 1 {
		t.Fatalf("alice's database was modified: %+v", d)
	}
}

func TestOneUserInTwoOrgsSeesOnlyTheTokensOrg(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	e.createDB(u.Token, "in-first-org")

	var org2 gen.Org
	e.do("POST", "/orgs", u.Token, map[string]any{"name": "second-org"}).decode(t, &org2)
	problem(t, e.do("POST", "/orgs", u.Token, map[string]any{"name": "second-org"}), 409, "conflict")
	var tok gen.TokenCreated
	r := e.do("POST", "/tokens", u.Token, map[string]any{"name": "t2", "scopes": []string{"db:read", "db:write"}, "org_id": org2.Id})
	r.decode(t, &tok)

	if r.Status != 201 || tok.Token.OrgId != org2.Id {
		t.Fatalf("token for org 2: %d %s", r.Status, r.Body)
	}
	var dl gen.DatabaseList
	e.do("GET", "/databases", tok.Secret, nil).decode(t, &dl)

	if len(dl.Items) != 0 {
		t.Fatalf("second org sees the first org's databases: %+v", dl)
	}
	e.createDB(tok.Secret, "in-first-org") // the same name is free in another org
	var orgs gen.OrgList
	e.do("GET", "/orgs", u.Token, nil).decode(t, &orgs)

	if len(orgs.Items) != 2 {
		t.Fatalf("orgs = %+v", orgs)
	}
	// Login can choose the org.
	var res gen.AuthResult
	e.do("POST", "/login", "", map[string]any{"email": u.Email, "password": testPassword, "org_id": org2.Id}).decode(t, &res)

	if res.Org.Id != org2.Id {
		t.Fatalf("login org = %s", res.Org.Id)
	}
}

func TestAuthentication(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	// Change the last character to a different one: a fixed "x" is no change when the token ends in x.
	last := "x"
	if strings.HasSuffix(u.Token, "x") {
		last = "y"
	}

	for name, hdr := range map[string][]string{
		"no header":      nil,
		"wrong scheme":   {"Authorization", "Basic abc"},
		"garbage":        {"Authorization", "Bearer nope"},
		"right shape":    {"Authorization", "Bearer mqr_aaaaaaaa_" + strings.Repeat("b", 32)},
		"tampered token": {"Authorization", "Bearer " + u.Token[:len(u.Token)-1] + last},
	} {
		r := e.do("GET", "/databases", "", nil, hdr...)
		problem(t, r, 401, "unauthorized")

		if r.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("%s: missing WWW-Authenticate", name)
		}
	}
	// A failed login does not reveal whether the email exists.
	r1 := e.do("POST", "/login", "", map[string]string{"email": "a@example.com", "password": "wrong password!"})

	r2 := e.do("POST", "/login", "", map[string]string{"email": "nobody@example.com", "password": "wrong password!"})
	if !bytes.Equal(r1.Body, r2.Body) || r1.Status != 401 {
		t.Fatalf("login errors differ: %s / %s", r1.Body, r2.Body)
	}
	var res gen.AuthResult
	r := e.do("POST", "/login", "", map[string]string{"email": "A@example.com", "password": testPassword})
	r.decode(t, &res)

	if r.Status != 200 || res.Token.Token.ExpireTime == nil {
		t.Fatalf("login: %d %s", r.Status, r.Body)
	}

	if r := e.do("GET", "/me", res.Token.Secret, nil); r.Status != 200 {
		t.Fatalf("me: %d", r.Status)
	}
	// Revoking stops the token at once.
	if r := e.do("DELETE", "/tokens/"+res.Token.Token.Id, u.Token, nil); r.Status != 204 {
		t.Fatalf("revoke: %d", r.Status)
	}
	problem(t, e.do("GET", "/me", res.Token.Secret, nil), 401, "unauthorized")
	// Expiry.
	var short gen.TokenCreated
	e.do("POST", "/tokens", u.Token, map[string]any{"name": "short", "scopes": []string{"db:read"}, "expires_in_days": 1}).decode(t, &short)
	e.advance(25 * time.Hour)
	problem(t, e.do("GET", "/me", short.Secret, nil), 401, "unauthorized")
}

func TestEmailVerification(t *testing.T) {
	e := newEnv(t)
	u := e.signup("a@example.com")

	m, ok := e.mail.Last("a@example.com")
	if !ok || !strings.Contains(m.Subject, "Confirm") {
		t.Fatalf("no verification mail: %+v", m)
	}
	var me gen.Me
	e.do("GET", "/me", u.Token, nil).decode(t, &me)

	if me.User.EmailVerified {
		t.Fatal("verified before confirming")
	}
	problem(t, e.do("POST", "/verify-email", "", map[string]string{"token": "not-a-real-token"}), 400, "invalid-token")

	tok := verifyToken.FindStringSubmatch(m.Body)[1]
	if r := e.do("POST", "/verify-email", "", map[string]string{"token": tok}); r.Status != 204 {
		t.Fatalf("verify: %d", r.Status)
	}
	problem(t, e.do("POST", "/verify-email", "", map[string]string{"token": tok}), 400, "invalid-token") // single use
	e.do("GET", "/me", u.Token, nil).decode(t, &me)

	if !me.User.EmailVerified {
		t.Fatal("not verified after confirming")
	}

	// An expired token is refused, and a resend gives a fresh one (limited to 3 per hour).
	u2 := e.signup("b@example.com")
	e.advance(25 * time.Hour)
	old := verifyToken.FindStringSubmatch(func() string { m, _ := e.mail.Last("b@example.com"); return m.Body }())[1]
	problem(t, e.do("POST", "/verify-email", "", map[string]string{"token": old}), 400, "invalid-token")

	for i := 0; i < 3; i++ {
		if r := e.do("POST", "/verify-email/resend", u2.Token, nil); r.Status != 204 {
			t.Fatalf("resend %d: %d", i, r.Status)
		}
	}
	problem(t, e.do("POST", "/verify-email/resend", u2.Token, nil), 429, "too-many-requests")
	e.verify(u2)
}

func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")

	bad := map[string]string{"email": u.Email, "password": "wrong password!"}
	for i := 0; i < 5; i++ {
		problem(t, e.do("POST", "/login", "", bad), 401, "invalid-credentials")
	}
	// Locked out: even the right password is refused, with how long to wait.
	r := e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword})

	p := problem(t, r, 429, "too-many-requests")
	if r.Header.Get("Retry-After") == "" || p.RetryAfterSeconds == nil || *p.RetryAfterSeconds < 800 || *p.RetryAfterSeconds > 900 {
		t.Fatalf("Retry-After = %q, body %s", r.Header.Get("Retry-After"), r.Body)
	}
	// The owner, coming from elsewhere, is not locked out by someone else's guesses.
	attacker := e.ip
	e.ip = "198.51.100.77:5000"
	if r := e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}); r.Status != 200 {
		t.Fatalf("locked out by another caller: %d %s", r.Status, r.Body)
	}
	e.ip = attacker
	// Another client is not locked out of its own account.
	other := e.verifiedUser("b@example.com")
	if r := e.do("POST", "/login", "", map[string]string{"email": other.Email, "password": testPassword}); r.Status != 200 {
		t.Fatalf("unrelated login: %d", r.Status)
	}
	e.advance(16 * time.Minute)

	if r := e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}); r.Status != 200 {
		t.Fatalf("login after the window: %d %s", r.Status, r.Body)
	}
	// A success resets the count.
	for i := 0; i < 4; i++ {
		e.do("POST", "/login", "", bad)
	}
	e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword})

	for i := 0; i < 4; i++ {
		problem(t, e.do("POST", "/login", "", bad), 401, "invalid-credentials")
	}
}

// Guesses spread over many addresses are still bounded for one account.
func TestLoginRateLimitAcrossCallers(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	bad := map[string]string{"email": u.Email, "password": "wrong password!"}

	for i := 0; i < 100; i++ {
		e.ip = fmt.Sprintf("[2001:db8:%x::1]:5000", i)
		problem(t, e.do("POST", "/login", "", bad), 401, "invalid-credentials")
	}
	e.ip = "198.51.100.77:5000"
	problem(t, e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}), 429, "too-many-requests")
}

func TestLoginRateLimitPerIP(t *testing.T) {
	e := newEnv(t)
	// Guessing across many emails from one address is stopped too.
	var last resp
	for i := 0; i < 31; i++ {
		last = e.do("POST", "/login", "", map[string]string{"email": fmt.Sprintf("guess%d@example.com", i), "password": "wrong password!"})
	}
	problem(t, last, 429, "too-many-requests")
	e.ip = "198.51.100.9:5000"
	problem(t, e.do("POST", "/login", "", map[string]string{"email": "guess1@example.com", "password": "wrong password!"}), 401, "invalid-credentials")
}

func TestSignupRateLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 10; i++ {
		e.signup(fmt.Sprintf("u%d@example.com", i))
	}
	problem(t, e.do("POST", "/signup", "", map[string]string{"email": "late@example.com", "password": testPassword}), 429, "too-many-requests")
}

// One subscriber holds a whole IPv6 /64, so its addresses share a limit and the next network has its own.
func TestLimitsCountAnIPv6NetworkAsOneCaller(t *testing.T) {
	e := newEnv(t)

	for i := 0; i < 10; i++ {
		e.ip = fmt.Sprintf("[2001:db8:1:1::%x]:5000", i+1)
		e.signup(fmt.Sprintf("u%d@example.com", i))
	}
	e.ip = "[2001:db8:1:1:ffff::1]:5000"
	problem(t, e.do("POST", "/signup", "", map[string]string{"email": "late@example.com", "password": testPassword}), 429, "too-many-requests")

	e.ip = "[2001:db8:1:2::1]:5000"
	e.signup("neighbour@example.com")
}

func TestMFA(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")

	var setup gen.TotpSetup
	e.do("POST", "/mfa/totp/setup", u.Token, nil).decode(t, &setup)

	if !strings.HasPrefix(setup.OtpauthUri, "otpauth://totp/") || !strings.Contains(setup.OtpauthUri, setup.Secret) {
		t.Fatalf("setup = %+v", setup)
	}
	// Not enabled until confirmed: login still works without a code.
	if r := e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}); r.Status != 200 {
		t.Fatalf("login before confirm: %d", r.Status)
	}
	problem(t, e.do("POST", "/mfa/totp/confirm", u.Token, map[string]string{"code": "000000"}), 422, "invalid-request")
	var rc gen.RecoveryCodes
	r := e.do("POST", "/mfa/totp/confirm", u.Token, map[string]string{"code": e.totp(setup.Secret)})
	r.decode(t, &rc)

	if r.Status != 200 || len(rc.RecoveryCodes) != 10 {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("POST", "/mfa/totp/setup", u.Token, nil), 409, "conflict")
	var me gen.Me
	e.do("GET", "/me", u.Token, nil).decode(t, &me)

	if !me.MfaEnabled {
		t.Fatal("mfa_enabled = false")
	}

	login := func(code string) resp {
		body := map[string]string{"email": u.Email, "password": testPassword}
		if code != "" {
			body["mfa_code"] = code
		}

		return e.do("POST", "/login", "", body)
	}
	problem(t, login(""), 401, "mfa-required")
	problem(t, login("123456"), 401, "invalid-mfa-code")
	// The code used to confirm cannot also log in; the next time step's code can, once.
	problem(t, login(e.totp(setup.Secret)), 401, "invalid-mfa-code")
	e.advance(30 * time.Second)

	code := e.totp(setup.Secret)
	if r := login(code); r.Status != 200 {
		t.Fatalf("login with totp: %d %s", r.Status, r.Body)
	}
	problem(t, login(code), 401, "invalid-mfa-code") // replay

	// A recovery code works once, in any case or dash style.
	rec := strings.ToUpper(rc.RecoveryCodes[0])
	if r := login(rec); r.Status != 200 {
		t.Fatalf("login with recovery code: %d %s", r.Status, r.Body)
	}
	problem(t, login(rc.RecoveryCodes[0]), 401, "invalid-mfa-code")

	// New recovery codes replace the old ones.
	e.advance(30 * time.Second)
	var fresh gen.RecoveryCodes
	e.do("POST", "/mfa/recovery-codes/regenerate", u.Token, map[string]string{"code": e.totp(setup.Secret)}).decode(t, &fresh)

	if len(fresh.RecoveryCodes) != 10 {
		t.Fatalf("regenerate: %+v", fresh)
	}
	problem(t, login(rc.RecoveryCodes[1]), 401, "invalid-mfa-code")

	if r := login(fresh.RecoveryCodes[0]); r.Status != 200 {
		t.Fatalf("login with new recovery code: %d", r.Status)
	}

	// Disabling needs the password and a code.
	e.advance(30 * time.Second)
	problem(t, e.do("POST", "/mfa/totp/disable", u.Token, map[string]string{"password": "wrong password!", "code": e.totp(setup.Secret)}), 401, "invalid-credentials")

	if r := e.do("POST", "/mfa/totp/disable", u.Token, map[string]string{"password": testPassword, "code": e.totp(setup.Secret)}); r.Status != 204 {
		t.Fatalf("disable: %d %s", r.Status, r.Body)
	}

	if r := login(""); r.Status != 200 {
		t.Fatalf("login after disable: %d", r.Status)
	}
	problem(t, e.do("POST", "/mfa/totp/disable", u.Token, map[string]string{"password": testPassword, "code": "123456"}), 409, "conflict")
}

func TestMFACodesAreRateLimited(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	var setup gen.TotpSetup
	e.do("POST", "/mfa/totp/setup", u.Token, nil).decode(t, &setup)
	e.do("POST", "/mfa/totp/confirm", u.Token, map[string]string{"code": e.totp(setup.Secret)})
	e.advance(30 * time.Second)

	for i := 0; i < 5; i++ {
		problem(t, e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword, "mfa_code": "000000"}), 401, "invalid-mfa-code")
	}
	// Guessing the six digits is locked out, so the right code is refused too.
	problem(t, e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword, "mfa_code": e.totp(setup.Secret)}), 429, "too-many-requests")
}

func TestQuotas(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	var org gen.Org
	e.do("GET", "/orgs/"+string(u.OrgID), u.Token, nil).decode(t, &org)

	if org.Limits.MaxDatabases != 3 || org.Usage.Databases != 0 || org.Usage.Members != 1 || org.Usage.Tokens != 1 {
		t.Fatalf("org = %+v %+v", org.Limits, org.Usage)
	}
	var ids []string

	for i := 0; i < 3; i++ {
		id, _ := e.createDB(u.Token, fmt.Sprintf("db-%d0", i))
		ids = append(ids, id)
	}

	p := problem(t, e.do("POST", "/databases", u.Token, map[string]any{"name": "one-too-many"}, "Idempotency-Key", key()), 403, "quota-exceeded")
	if !strings.Contains(*p.Detail, "3 databases") {
		t.Fatalf("detail = %q", *p.Detail)
	}
	e.do("GET", "/orgs/"+string(u.OrgID), u.Token, nil).decode(t, &org)

	if org.Usage.Databases != 3 {
		t.Fatalf("usage = %+v", org.Usage)
	}

	for i := 0; i < 5; i++ {
		if r := e.do("POST", "/databases/"+ids[0]+"/backups", u.Token, nil, "Idempotency-Key", key()); r.Status != 202 {
			t.Fatalf("backup %d: %d", i, r.Status)
		}
	}
	problem(t, e.do("POST", "/databases/"+ids[0]+"/backups", u.Token, nil, "Idempotency-Key", key()), 403, "quota-exceeded")

	if r := e.do("POST", "/databases/"+ids[1]+"/backups", u.Token, nil, "Idempotency-Key", key()); r.Status != 202 {
		t.Fatalf("another database has its own backup quota: %d", r.Status)
	}
	// Tokens: one already exists from signup.
	for i := 0; i < 19; i++ {
		if r := e.do("POST", "/tokens", u.Token, map[string]any{"name": "t", "scopes": []string{"db:read"}}); r.Status != 201 {
			t.Fatalf("token %d: %d %s", i, r.Status, r.Body)
		}
	}
	problem(t, e.do("POST", "/tokens", u.Token, map[string]any{"name": "t", "scopes": []string{"db:read"}}), 403, "quota-exceeded")
}

func TestMembersAndRoles(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	member := e.verifiedUser("member@example.com")
	third := e.verifiedUser("third@example.com")
	e.signup("fourth@example.com")
	base := "/orgs/" + string(owner.OrgID) + "/members"
	invites := "/orgs/" + string(owner.OrgID) + "/invitations"

	e.join(owner, member, "Member@Example.com", "member")
	problem(t, e.do("POST", string(invites), owner.Token, map[string]any{"email": "member@example.com", "role": "admin"}), 409, "conflict")

	// The member logs into the owner's org with member-level scopes only.
	var res gen.AuthResult
	e.do("POST", "/login", "", map[string]any{"email": member.Email, "password": testPassword, "org_id": owner.OrgID}).decode(t, &res)

	mt := res.Token.Secret
	if res.Org.Id != string(owner.OrgID) || fmt.Sprint(res.Token.Token.Scopes) != "[db:read db:write]" {
		t.Fatalf("member login: org %s scopes %v", res.Org.Id, res.Token.Token.Scopes)
	}
	id, _ := e.createDB(mt, "team-docs")
	_, etag := e.getDB(mt, id)
	problem(t, e.do("DELETE", "/databases/"+id, mt, nil, "If-Match", etag, "Idempotency-Key", key()), 403, "forbidden")
	problem(t, e.do("POST", string(invites), mt, map[string]any{"email": "third@example.com", "role": "member"}), 403, "forbidden")
	problem(t, e.do("POST", "/tokens", mt, map[string]any{"name": "x", "scopes": []string{"db:admin"}}), 403, "forbidden")

	if r := e.do("GET", string(base), mt, nil); r.Status != 200 {
		t.Fatalf("member lists members: %d", r.Status)
	}
	// Members cannot see each other's tokens.
	var tl gen.TokenList
	e.do("GET", "/tokens", owner.Token, nil).decode(t, &tl)

	for _, tk := range tl.Items {
		if tk.Id == res.Token.Token.Id {
			t.Fatal("owner's token list includes the member's token")
		}
	}

	// Plan limit: 3 members on the free plan (owner + member + one more).
	e.join(owner, third, "third@example.com", "admin")
	problem(t, e.do("POST", string(invites), owner.Token, map[string]any{"email": "fourth@example.com", "role": "member"}), 403, "quota-exceeded")

	// An admin cannot add or remove owners; the last owner cannot leave.
	var adm gen.AuthResult
	e.do("POST", "/login", "", map[string]any{"email": "third@example.com", "password": testPassword, "org_id": owner.OrgID}).decode(t, &adm)
	problem(t, e.do("POST", string(invites), adm.Token.Secret, map[string]any{"email": "fourth@example.com", "role": "owner"}), 403, "forbidden")
	problem(t, e.do("DELETE", base+"/"+string(owner.ID), adm.Token.Secret, nil), 403, "forbidden")
	problem(t, e.do("DELETE", base+"/"+string(owner.ID), owner.Token, nil), 409, "conflict")
	// Removing a member cuts their access immediately.
	if r := e.do("DELETE", base+"/"+string(member.ID), owner.Token, nil); r.Status != 204 {
		t.Fatalf("remove: %d", r.Status)
	}
	problem(t, e.do("GET", "/databases", mt, nil), 401, "unauthorized")
	problem(t, e.do("DELETE", base+"/"+string(member.ID), owner.Token, nil), 404, "not-found")
}

func TestChangingRolesAndLeaving(t *testing.T) {
	e := newEnv(t)
	owner, bob, carol := e.verifiedUser("owner@example.com"), e.verifiedUser("bob@example.com"), e.verifiedUser("carol@example.com")
	base := "/orgs/" + string(owner.OrgID) + "/members/"
	e.join(owner, bob, "bob@example.com", "member")
	e.join(owner, carol, "carol@example.com", "admin")

	login := func(u user) string {
		var res gen.AuthResult
		e.do("POST", "/login", "", map[string]any{"email": u.Email, "password": testPassword, "org_id": owner.OrgID}).decode(t, &res)

		return res.Token.Secret
	}
	role := func(token string, who user, to string) resp {
		return e.do("PATCH", base+string(who.ID), token, map[string]string{"role": to})
	}
	bt, ct := login(bob), login(carol)

	problem(t, role(bt, bob, "admin"), 403, "forbidden")           // a member raises nobody
	problem(t, role(ct, carol, "owner"), 403, "forbidden")         // an admin makes no owner
	problem(t, role(ct, owner, "member"), 403, "forbidden")        // nor unmakes one
	problem(t, role(owner.Token, owner, "admin"), 409, "conflict") // the last owner stays
	problem(t, role(owner.Token, bob, "emperor"), 400, "bad-request")
	problem(t, e.do("PATCH", "/orgs/"+string(bob.OrgID)+"/members/"+string(bob.ID), owner.Token, map[string]string{"role": "member"}), 404, "not-found")

	var m gen.Member
	role(ct, bob, "admin").decode(t, &m)

	if m.Email != "bob@example.com" || m.Role != "admin" {
		t.Fatalf("%+v", m)
	}
	// The session from before has the new role at once.

	// Taking a role away works on the next request, for a token made with more.
	if r := role(bt, carol, "member"); r.Status != 200 {
		t.Fatalf("bob is an admin: %d %s", r.Status, r.Body)
	}
	problem(t, role(ct, bob, "member"), 403, "forbidden")

	// Leaving needs no more than being a member who signed in, and takes nobody else out.
	problem(t, e.do("DELETE", base+string(bob.ID), ct, nil), 403, "forbidden")
	var api gen.TokenCreated
	e.do("POST", "/tokens", ct, map[string]any{"name": "ci", "scopes": []string{"db:read"}}).decode(t, &api)
	problem(t, e.do("DELETE", base+string(carol.ID), api.Secret, nil), 403, "forbidden")

	if r := e.do("DELETE", base+string(carol.ID), ct, nil); r.Status != 204 {
		t.Fatalf("leave: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("GET", "/databases", ct, nil), 401, "unauthorized")

	// With a second owner the first can step down, and is no owner any more.
	role(owner.Token, bob, "owner")

	if r := role(owner.Token, owner, "member"); r.Status != 200 {
		t.Fatalf("step down: %d %s", r.Status, r.Body)
	}
	problem(t, role(owner.Token, owner, "owner"), 403, "forbidden")

	var log gen.AuditEventList
	e.do("GET", "/orgs/"+string(owner.OrgID)+"/audit-log?action=member.role", login(bob), nil).decode(t, &log)

	if len(log.Items) != 4 {
		t.Fatalf("audit: %+v", log.Items)
	}
}

// A session holds what the sign-in did, whatever the role was where it was made.
func TestMovingBetweenOrganizationsWithDifferentRoles(t *testing.T) {
	e := newEnv(t)
	owner, bob := e.verifiedUser("owner@example.com"), e.verifiedUser("bob@example.com")
	e.join(owner, bob, "bob@example.com", "member")

	session := func(from string, org any, scopes ...string) resp {
		return e.do("POST", "/tokens", from, map[string]any{"name": "console", "kind": "session", "expires_in_days": 1, "org_id": org, "scopes": scopes})
	}
	all := []string{"db:read", "db:write", "db:admin", "org:admin"}
	var there, back, narrow gen.TokenCreated
	session(e.session(bob), owner.OrgID, all...).decode(t, &there)

	if fmt.Sprint(there.Token.Scopes) != "[db:read db:write]" {
		t.Fatalf("shown as %v", there.Token.Scopes)
	}
	problem(t, e.do("GET", "/orgs/"+string(owner.OrgID)+"/invitations", there.Secret, nil), 403, "forbidden")

	// From where he is a member to where he is the owner.
	session(there.Secret, bob.OrgID, all...).decode(t, &back)

	if r := e.do("GET", "/orgs/"+string(bob.OrgID)+"/invitations", back.Secret, nil); r.Status != 200 {
		t.Fatalf("his own organization: %d %s", r.Status, r.Body)
	}

	// An API token still gets no more than the role, and a narrow session makes no wider one.
	problem(t, e.do("POST", "/tokens", there.Secret, map[string]any{"name": "x", "scopes": []string{"db:admin"}}), 403, "forbidden")
	session(back.Secret, bob.OrgID, "db:read").decode(t, &narrow)
	problem(t, session(narrow.Secret, bob.OrgID, all...), 403, "forbidden")
	// Neither does an API token, by way of a session.
	var api gen.TokenCreated
	e.do("POST", "/tokens", back.Secret, map[string]any{"name": "x", "scopes": []string{"db:read"}}).decode(t, &api)
	problem(t, session(api.Secret, bob.OrgID, all...), 403, "forbidden")
}

// What someone held in an organization they were removed from stays dead when they come back.
func TestRemovalEndsTokensForGood(t *testing.T) {
	e := newEnv(t)
	owner, bob := e.verifiedUser("owner@example.com"), e.verifiedUser("bob@example.com")
	e.join(owner, bob, "bob@example.com", "member")

	var made gen.TokenCreated
	e.do("POST", "/tokens", e.session(bob), map[string]any{"name": "console", "kind": "session", "expires_in_days": 1, "org_id": owner.OrgID, "scopes": []string{"db:read"}}).decode(t, &made)
	var api gen.TokenCreated
	e.do("POST", "/tokens", made.Secret, map[string]any{"name": "ci", "scopes": []string{"db:read"}}).decode(t, &api)
	var me gen.Me
	e.do("GET", "/me", api.Secret, nil).decode(t, &me)

	if r := e.do("DELETE", "/orgs/"+string(owner.OrgID)+"/members/"+me.User.Id, owner.Token, nil); r.Status != 204 {
		t.Fatalf("remove: %d %s", r.Status, r.Body)
	}
	e.join(owner, bob, "bob@example.com", "member")

	problem(t, e.do("GET", "/me", api.Secret, nil), 401, "unauthorized")
	problem(t, e.do("GET", "/me", made.Secret, nil), 401, "unauthorized")
}

func TestCreatingAnOrgTakesASignInOrOrgAdmin(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")

	var narrow gen.TokenCreated
	e.do("POST", "/tokens", owner.Token, map[string]any{"name": "ci", "scopes": []string{"db:read", "db:write", "db:admin"}}).decode(t, &narrow)
	problem(t, e.do("POST", "/orgs", narrow.Secret, map[string]any{"name": "junk"}), 403, "forbidden")

	for name, token := range map[string]string{"by-token": owner.Token, "by-session": e.session(owner)} {
		if r := e.do("POST", "/orgs", token, map[string]any{"name": name}); r.Status != 201 {
			t.Fatalf("%s: %d %s", name, r.Status, r.Body)
		}
	}
}

func TestValidationAndErrorShape(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")

	p := problem(t, e.do("POST", "/databases", u.Token, map[string]any{"name": "Bad_Name"}, "Idempotency-Key", key()), 400, "bad-request")
	if p.Errors == nil || len(*p.Errors) == 0 || (*p.Errors)[0].Field != "/name" {
		t.Fatalf("field errors = %+v", p.Errors)
	}
	nope := "0192f3b0-7c1e-7a4b-9d3e-5f6a7b8c9d0e"
	problem(t, e.do("PATCH", "/databases/"+nope, u.Token, map[string]any{}, "If-Match", `"1"`, "Idempotency-Key", key()), 422, "invalid-request")
	problem(t, e.do("GET", "/databases/"+nope, u.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/databases/not-a-uuid", u.Token, nil), 400, "bad-request")
	problem(t, e.do("GET", "/databases?page_size=0", u.Token, nil), 400, "bad-request")
	problem(t, e.do("GET", "/databases?page_token=!!!", u.Token, nil), 422, "invalid-request")
	problem(t, e.do("POST", "/signup", "", map[string]string{"email": "x@example.com", "password": "short"}), 400, "bad-request")
	problem(t, e.do("POST", "/signup", "", map[string]string{"email": "not-an-email", "password": testPassword}), 400, "bad-request")
	problem(t, e.do("POST", "/signup", "", map[string]string{"email": "a@example.com", "password": testPassword}), 409, "conflict")
	problem(t, e.do("POST", "/signup", "", map[string]string{"email": "z@example.com", "password": testPassword, "org_name": "Bad Name"}), 400, "bad-request")

	r := e.do("POST", "/signup", "", map[string]string{"email": "y@example.com", "password": "tooshort"})
	if strings.Contains(string(r.Body), "tooshort") {
		t.Fatalf("response echoes the password: %s", r.Body)
	}
}

func TestPaging(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	// Free plan allows 3 databases; page through them 2 at a time.
	for i := 0; i < 3; i++ {
		e.createDB(u.Token, fmt.Sprintf("db-%d0", i))
	}
	var names []string
	token := ""

	for pages := 0; pages < 10; pages++ {
		path := "/databases?page_size=2"
		if token != "" {
			path += "&page_token=" + token
		}
		var l gen.DatabaseList
		e.do("GET", path, u.Token, nil).decode(t, &l)

		for _, d := range l.Items {
			names = append(names, d.Name)
		}

		if l.NextPageToken == nil {
			break
		}
		token = *l.NextPageToken
	}

	if fmt.Sprint(names) != "[db-00 db-10 db-20]" {
		t.Fatalf("names = %v", names)
	}
}

func TestSecretsAreNotStoredInTheClear(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")

	stored, _ := e.store.GetUserByEmail(ctx, u.Email)
	if strings.Contains(stored.PasswordHash, testPassword) || !strings.HasPrefix(stored.PasswordHash, "$argon2id$") {
		t.Fatalf("password hash = %q", stored.PasswordHash)
	}

	tl, _, _ := e.store.ListTokens(ctx, u.OrgID, u.ID, store.Page{Size: 10})
	if len(tl) != 1 || tl[0].Hash == "" || strings.Contains(u.Token, tl[0].Hash) || tl[0].Hash == u.Token {
		t.Fatalf("token hash = %+v", tl)
	}
	// The verification token was stored as a hash: the mailed value is not a lookup key.
	var setup gen.TotpSetup
	e.do("POST", "/mfa/totp/setup", u.Token, nil).decode(t, &setup)

	stored, _ = e.store.GetUserByEmail(ctx, u.Email)
	if stored.MFASecret == "" || strings.Contains(stored.MFASecret, setup.Secret) {
		t.Fatalf("mfa secret not sealed: %q", stored.MFASecret)
	}
	var rc gen.RecoveryCodes
	e.do("POST", "/mfa/totp/confirm", u.Token, map[string]string{"code": e.totp(setup.Secret)}).decode(t, &rc)

	if ok, _ := e.store.UseRecoveryCode(ctx, u.ID, rc.RecoveryCodes[0], e.now()); ok {
		t.Fatal("recovery codes are stored in the clear")
	}

	if _, err := e.store.ConsumeEmailToken(ctx, "anything", "verify-email", e.now()); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("unexpected token match")
	}

	for _, p := range []string{"/me", "/tokens", "/orgs"} {
		b := string(e.do("GET", p, u.Token, nil).Body)
		for _, secret := range []string{u.Token, setup.Secret, stored.PasswordHash, stored.MFASecret} {
			if strings.Contains(b, secret) {
				t.Fatalf("GET %s exposes a secret: %s", p, b)
			}
		}
	}
}

// Infrastructure is replaceable: the handlers only see interfaces.

type failingMailer struct{}

func (failingMailer) Send(context.Context, mail.Message) error { return errors.New("smtp down") }

func TestMailFailureDoesNotFailSignup(t *testing.T) {
	e := newEnv(t, func(c *handler.Config) { c.Mailer = failingMailer{} })
	u := e.signup("a@example.com") // still 201
	// The user can ask for another message once mail works; resend does not fail either.
	if r := e.do("POST", "/verify-email/resend", u.Token, nil); r.Status != 204 {
		t.Fatalf("resend: %d", r.Status)
	}
}

type denyAll struct{}

func (denyAll) Allow(string) (bool, time.Duration) { return false, 7 * time.Second }
func (denyAll) Fail(string)                        {}
func (denyAll) Reset(string)                       {}

func TestCustomRateLimiterIsUsed(t *testing.T) {
	e := newEnv(t, func(c *handler.Config) {
		c.NewLimiter = func(int, time.Duration) handler.RateLimiter { return denyAll{} }
	})
	r := e.do("POST", "/login", "", map[string]string{"email": "a@example.com", "password": testPassword})

	p := problem(t, r, 429, "too-many-requests")
	if r.Header.Get("Retry-After") != "7" || *p.RetryAfterSeconds != 7 {
		t.Fatalf("Retry-After = %q", r.Header.Get("Retry-After"))
	}
}

func TestDatabaseNameLength(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("names@example.com")

	for _, name := range []string{"a", strings.Repeat("a", 63)} {
		if r := e.do("POST", "/databases", u.Token, map[string]any{"name": name}, "Idempotency-Key", key()); r.Status != 202 {
			t.Fatalf("%q: %d %s", name, r.Status, r.Body)
		}
	}

	problem(t, e.do("POST", "/databases", u.Token, map[string]any{"name": strings.Repeat("a", 64)}, "Idempotency-Key", key()), 400, "bad-request")
}

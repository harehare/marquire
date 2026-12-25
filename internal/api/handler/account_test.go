package handler_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func (e *env) session(u user) string {
	e.t.Helper()

	r := e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword})
	if r.Status != 200 {
		e.t.Fatalf("login: %d %s", r.Status, r.Body)
	}
	var a gen.AuthResult
	r.decode(e.t, &a)

	return a.Token.Secret
}

func (e *env) deleteAccount(token string, body map[string]string) resp {
	return e.do("POST", "/me/delete", token, body)
}

// mintedSession is a session made with an API token: nobody signed in for it.
func (e *env) mintedSession(u user) string {
	e.t.Helper()

	r := e.do("POST", "/tokens", u.Token, map[string]any{"name": "s", "scopes": []string{"db:read"}, "kind": "session", "expires_in_days": 1})
	if r.Status != 201 {
		e.t.Fatalf("make a session: %d %s", r.Status, r.Body)
	}
	var t gen.TokenCreated
	r.decode(e.t, &t)

	return t.Secret
}

// A leaked API token must not be able to let an application in by making itself a session.
func TestApplicationsAreManagedByAPersonWhoSignedIn(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")

	if r := e.do("GET", "/grants", e.session(u), nil); r.Status != 200 {
		t.Fatalf("signed in: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("GET", "/grants", u.Token, nil), 403, "forbidden")
	problem(t, e.do("GET", "/grants", e.mintedSession(u), nil), 403, "forbidden")
}

func TestDeleteAccountNeedsASessionTheAddressAndThePassword(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	ses := e.session(u)

	good := map[string]string{"confirm_email": u.Email, "password": testPassword}
	for name, c := range map[string]struct {
		token string
		body  map[string]string
		want  int
	}{
		"anonymous":                   {"", good, 401},
		"an API token":                {u.Token, good, 403},
		"a session an API token made": {e.mintedSession(u), good, 403},
		"another email":               {ses, map[string]string{"confirm_email": "b@example.com", "password": testPassword}, 409},
		"wrong password":              {ses, map[string]string{"confirm_email": u.Email, "password": "not the password at all"}, 403},
		"no password":                 {ses, map[string]string{"confirm_email": u.Email}, 403},
	} {
		if r := e.deleteAccount(c.token, c.body); r.Status != c.want {
			t.Errorf("%s: %d %s, want %d", name, r.Status, r.Body, c.want)
		}
	}

	if r := e.do("GET", "/me", ses, nil); r.Status != 200 {
		t.Fatalf("a refused deletion changed something: %d", r.Status)
	}
}

func TestDeleteAccountRemovesItAndFreesTheAddress(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	ses := e.session(u)

	org, err := e.store.GetOrg(ctx, u.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	// A backup left over from a database that was deleted earlier.
	d := store.Database{ID: ids.NewDatabaseID(), OrgID: u.OrgID, Name: "old", MqdbVersion: "0.4.2", State: "deleted", Version: 1, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	gone := time.Now()

	d.DeletedAt = &gone
	if err := e.store.CreateDatabase(ctx, d); err != nil {
		t.Fatal(err)
	}

	if err := e.store.CreateBackup(ctx, store.Backup{ID: ids.New(), OrgID: u.OrgID, DatabaseID: d.ID, Kind: "manual", State: "succeeded", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	if r := e.deleteAccount(ses, map[string]string{"confirm_email": "A@Example.com", "password": testPassword}); r.Status != 204 {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}

	for name, token := range map[string]string{"the session": ses, "the API token": u.Token} {
		if r := e.do("GET", "/me", token, nil); r.Status != 401 {
			t.Errorf("%s still works: %d", name, r.Status)
		}
	}

	if r := e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}); r.Status != 401 {
		t.Errorf("can still sign in: %d", r.Status)
	}

	if _, err := e.store.GetUser(ctx, u.ID); err != store.ErrNotFound {
		t.Errorf("the user is still stored: %v", err)
	}

	if left, _ := e.store.ListOrgBackups(ctx, u.OrgID); len(left) != 0 {
		t.Errorf("backups left: %+v", left)
	}

	ops, _, err := e.store.ListOperations(ctx, u.OrgID, "", store.Page{Size: 10})
	if err != nil || len(ops) != 1 || ops[0].Type != "delete_backup" {
		t.Errorf("removal of the stored backup is not queued: %+v %v", ops, err)
	}

	if o, err := e.store.GetOrg(ctx, u.OrgID); err != nil || o.Name == org.Name || !strings.HasPrefix(o.Name, "deleted-") {
		t.Errorf("org = %+v, %v", o, err)
	}

	if m, ok := e.mail.Last(u.Email); !ok || !strings.Contains(m.Subject, "deleted") {
		t.Errorf("no notice: %+v", m)
	}

	if again := e.signup(u.Email); again.ID == u.ID {
		t.Error("the same account came back")
	}
}

func TestDeleteAccountRefusesWhileDatabasesExist(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	e.createDB(u.Token, "docs")

	r := e.deleteAccount(e.session(u), map[string]string{"confirm_email": u.Email, "password": testPassword})
	if r.Status != 409 || !strings.Contains(string(r.Body), "delete them first") {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

func TestDeleteAccountAndSharedOrganizations(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	owner, member := e.verifiedUser("owner@example.com"), e.verifiedUser("member@example.com")
	if err := e.store.CreateMembership(ctx, store.Membership{OrgID: owner.OrgID, UserID: member.ID, Role: "member", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	e.createDB(owner.Token, "shared")
	body := func(u user) map[string]string {
		return map[string]string{"confirm_email": u.Email, "password": testPassword}
	}

	r := e.deleteAccount(e.session(owner), body(owner))
	if r.Status != 409 || !strings.Contains(string(r.Body), "only owner") {
		t.Fatalf("the only owner of a shared organization: %d %s", r.Status, r.Body)
	}
	// The member leaves nothing behind in the shared organization, which carries on.
	if r := e.deleteAccount(e.session(member), body(member)); r.Status != 204 {
		t.Fatalf("member: %d %s", r.Status, r.Body)
	}

	if n, _ := e.store.CountMembers(ctx, owner.OrgID); n != 1 {
		t.Fatalf("members = %d", n)
	}

	if n, _ := e.store.CountDatabases(ctx, owner.OrgID); n != 1 {
		t.Fatalf("databases = %d", n)
	}

	if r := e.do("GET", "/me", owner.Token, nil); r.Status != 200 {
		t.Fatalf("the owner was affected: %d", r.Status)
	}
}

func TestDeleteAccountWithMFANeedsACode(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	ses := e.session(u)
	r := e.do("POST", "/mfa/totp/setup", ses, nil)
	var setup gen.TotpSetup
	r.decode(t, &setup)

	r = e.do("POST", "/mfa/totp/confirm", ses, map[string]string{"code": e.totp(setup.Secret)})
	if r.Status != 200 {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}
	var codes gen.RecoveryCodes
	r.decode(t, &codes)

	body := map[string]string{"confirm_email": u.Email, "password": testPassword}
	if r := e.deleteAccount(ses, body); r.Status != 403 {
		t.Fatalf("without a code: %d %s", r.Status, r.Body)
	}

	body["code"] = codes.RecoveryCodes[0]
	if r := e.deleteAccount(ses, body); r.Status != 204 {
		t.Fatalf("with a recovery code: %d %s", r.Status, r.Body)
	}
}

func TestRenameAndDeleteOrganization(t *testing.T) {
	e := newEnv(t)
	owner, bob := e.verifiedUser("owner@example.com"), e.verifiedUser("bob@example.com")
	path := "/orgs/" + string(owner.OrgID)
	e.join(owner, bob, "bob@example.com", "admin")

	login := func(u user) string {
		var res gen.AuthResult
		e.do("POST", "/login", "", map[string]any{"email": u.Email, "password": testPassword, "org_id": owner.OrgID}).decode(t, &res)

		return res.Token.Secret
	}
	st, bt := login(owner), login(bob)

	var o gen.Org
	e.do("PATCH", path, bt, map[string]string{"name": "docs-team"}).decode(t, &o)

	if o.Name != "docs-team" || o.Id != string(owner.OrgID) {
		t.Fatalf("%+v", o)
	}
	problem(t, e.do("PATCH", path, bt, map[string]string{"name": "Not A Name"}), 400, "bad-request")
	e.do("POST", "/orgs", st, map[string]string{"name": "taken-name"})
	problem(t, e.do("PATCH", path, st, map[string]string{"name": "taken-name"}), 409, "conflict")

	del := func(token, name string) resp {
		return e.do("POST", path+"/delete", token, map[string]string{"confirm_name": name})
	}
	problem(t, del(bt, "docs-team"), 403, "forbidden")          // an admin
	problem(t, del(owner.Token, "docs-team"), 403, "forbidden") // an API token
	problem(t, del(st, "docs"), 409, "conflict")                // the wrong name

	e.createDB(st, "notes")

	if r := del(st, "docs-team"); r.Status != 409 || !strings.Contains(string(r.Body), "1 database") {
		t.Fatalf("with a database: %d %s", r.Status, r.Body)
	}
}

func TestDeletingAnOrganizationLetsEveryoneGoOn(t *testing.T) {
	e := newEnv(t)
	owner, bob := e.verifiedUser("owner@example.com"), e.verifiedUser("bob@example.com")
	e.join(owner, bob, "bob@example.com", "member")
	// Bob has no other organization.
	if err := e.store.DeleteMembership(t.Context(), bob.OrgID, bob.ID); err != nil {
		t.Fatal(err)
	}
	org, err := e.store.GetOrg(t.Context(), owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	st, bt := e.session(owner), e.session(bob)

	if r := e.do("POST", "/orgs/"+string(owner.OrgID)+"/delete", st, map[string]string{"confirm_name": org.Name}); r.Status != 204 {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}

	for _, token := range []string{st, bt, owner.Token} {
		problem(t, e.do("GET", "/databases", token, nil), 401, "unauthorized")
	}

	if m, _ := e.mail.Last("bob@example.com"); !strings.Contains(m.Subject, "was deleted") || !strings.Contains(m.Body, "owner@example.com") {
		t.Fatalf("mail: %+v", m)
	}

	// Both sign in again, each to an organization of their own.
	seen := map[string]bool{string(owner.OrgID): true}

	for _, u := range []user{owner, bob} {
		var me gen.Me
		e.do("GET", "/me", e.session(u), nil).decode(t, &me)

		if seen[me.Org.Id] || me.Role != "owner" {
			t.Fatalf("%s is in %+v as %s", u.Email, me.Org, me.Role)
		}
		seen[me.Org.Id] = true
	}

	// The name is free again.
	if r := e.do("POST", "/orgs", e.session(owner), map[string]string{"name": org.Name}); r.Status != 201 {
		t.Fatalf("the name again: %d %s", r.Status, r.Body)
	}
}

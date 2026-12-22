package handler_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
)

func (e *env) makeAdmin(u user, withMFA bool) {
	e.t.Helper()

	if withMFA {
		var setup gen.TotpSetup
		e.do("POST", "/mfa/totp/setup", u.Token, nil).decode(e.t, &setup)

		if r := e.do("POST", "/mfa/totp/confirm", u.Token, map[string]string{"code": e.totp(setup.Secret)}); r.Status != 200 {
			e.t.Fatalf("mfa: %d %s", r.Status, r.Body)
		}
	}

	if err := e.store.SetPlatformAdmin(context.Background(), u.Email, true); err != nil {
		e.t.Fatal(err)
	}
}

func TestAdminEndpointsAreForPlatformAdministratorsWithMFA(t *testing.T) {
	e := newEnv(t)
	boss := e.verifiedUser("boss@example.com")
	plain := e.verifiedUser("plain@example.com")
	nomfa := e.verifiedUser("nomfa@example.com")
	e.makeAdmin(boss, true)
	e.makeAdmin(nomfa, false)

	paths := []string{"/admin/overview", "/admin/orgs", "/admin/operations?state=failed", "/admin/agents"}
	for _, p := range paths {
		problem(t, e.do("GET", p, plain.Token, nil), 404, "not-found") // a customer is not told it exists
		problem(t, e.do("GET", p, nomfa.Token, nil), 403, "forbidden")
		problem(t, e.do("GET", p, "", nil), 401, "unauthorized")

		if r := e.do("GET", p, boss.Token, nil); r.Status != 200 {
			t.Fatalf("%s: %d %s", p, r.Status, r.Body)
		}
	}
	problem(t, e.do("PATCH", "/admin/orgs/"+string(plain.OrgID), plain.Token, map[string]string{"plan": "pro"}), 404, "not-found")

	// A token restricted to one database cannot act as the administrator, even for the right user.
	id, _ := e.createDB(boss.Token, "docs")
	var made gen.TokenCreated
	e.do("POST", "/tokens", boss.Token, map[string]any{"name": "scoped", "scopes": []string{"db:read", "org:admin"}, "database_ids": []string{id}}).decode(t, &made)

	if made.Secret != "" {
		if r := e.do("GET", "/admin/overview", made.Secret, nil); r.Status == 200 {
			t.Fatalf("a database-scoped token reached the admin API: %s", r.Body)
		}
	}
}

func TestAdminOverviewOrgsAndPlanChange(t *testing.T) {
	e := newEnv(t)
	boss := e.verifiedUser("boss@example.com")
	cust := e.verifiedUser("cust@example.com")
	e.makeAdmin(boss, true)
	e.createDB(cust.Token, "docs")

	var ov gen.AdminOverview
	e.do("GET", "/admin/overview", boss.Token, nil).decode(t, &ov)

	if ov.Users != 2 || ov.Orgs != 2 || ov.Databases["creating"]+ov.Databases["active"] != 1 {
		t.Fatalf("%+v", ov)
	}
	var list gen.AdminOrgList
	e.do("GET", "/admin/orgs", boss.Token, nil).decode(t, &list)
	var mine *gen.AdminOrg

	for i := range list.Items {
		if list.Items[i].Id == string(cust.OrgID) {
			mine = &list.Items[i]
		}
	}

	if len(list.Items) != 2 || mine == nil || mine.Databases != 1 || mine.Members != 1 || mine.Plan != "free" || mine.StorageBytes != 0 || mine.MaxStorageBytes != 100_000_000 {
		t.Fatalf("%+v", list)
	}

	var upd gen.AdminOrg
	r := e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]string{"plan": "pro"})
	r.decode(t, &upd)

	if r.Status != 200 || upd.Plan != "pro" || upd.MaxStorageBytes != 10_000_000_000 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	// The customer sees the change and who is behind it in their own audit log.
	log := e.do("GET", "/orgs/"+string(cust.OrgID)+"/audit-log?action=org.plan_change", cust.Token, nil)
	if !strings.Contains(string(log.Body), "free -") || !strings.Contains(string(log.Body), "pro (platform administrator)") {
		t.Fatalf("audit: %s", log.Body)
	}
	problem(t, e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]string{"plan": "enterprise"}), 422, "invalid-request")
	problem(t, e.do("PATCH", "/admin/orgs/0192f3b0-7c1e-7a4b-9d3e-5f6a7b8c9d0e", boss.Token, map[string]string{"plan": "pro"}), 404, "not-found")
}

func TestAdminSetsLimitsOfOneOrganization(t *testing.T) {
	e := newEnv(t)
	boss := e.verifiedUser("boss@example.com")
	cust := e.verifiedUser("cust@example.com")
	e.makeAdmin(boss, true)

	var plans gen.AdminPlanList
	e.do("GET", "/admin/plans", boss.Token, nil).decode(t, &plans)

	if len(plans.Items) != 2 || plans.Items[0].Name != "free" || plans.Items[1].Name != "pro" || plans.Items[1].Limits.MaxDatabases != 50 {
		t.Fatalf("plans: %+v", plans)
	}
	problem(t, e.do("GET", "/admin/plans", cust.Token, nil), 404, "not-found")

	// One database only, and a database that may use 512 MiB.
	var upd gen.AdminOrg
	r := e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]any{"limit_overrides": map[string]any{"max_databases": 1, "db_memory_bytes": 512 << 20}})
	r.decode(t, &upd)

	if r.Status != 200 || upd.Limits.MaxDatabases != 1 || *upd.Limits.DbMemoryBytes != 512<<20 || upd.Limits.MaxMembers != 3 || *upd.LimitOverrides.MaxDatabases != 1 || upd.Plan != "free" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	e.createDB(cust.Token, "one")
	problem(t, e.do("POST", "/databases", cust.Token, map[string]string{"name": "two"}, "Idempotency-Key", "two-0001"), 403, "quota-exceeded")

	// The organization sees its limits, and the change in its log.
	var org gen.Org
	e.do("GET", "/orgs/"+string(cust.OrgID), cust.Token, nil).decode(t, &org)

	if org.Limits == nil || org.Limits.MaxDatabases != 1 || *org.Limits.DbMemoryBytes != 512<<20 {
		t.Fatalf("org: %+v", org)
	}
	log := e.do("GET", "/orgs/"+string(cust.OrgID)+"/audit-log?action=org.limits_change", cust.Token, nil)

	if !strings.Contains(string(log.Body), "none -") || !strings.Contains(string(log.Body), "max_databases") || !strings.Contains(string(log.Body), "(platform administrator)") {
		t.Fatalf("audit: %s", log.Body)
	}

	// Changing the plan keeps what was set for the organization; an empty set removes it.
	e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]string{"plan": "pro"}).decode(t, &upd)

	if upd.Limits.MaxDatabases != 1 || upd.Limits.MaxMembers != 50 {
		t.Fatalf("after the plan changed: %+v", upd.Limits)
	}

	var cleared gen.AdminOrg
	e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]any{"limit_overrides": map[string]any{}}).decode(t, &cleared)

	if cleared.Limits.MaxDatabases != 50 || cleared.LimitOverrides.MaxDatabases != nil || cleared.LimitOverrides.DbMemoryBytes != nil {
		t.Fatalf("not removed: %+v", cleared)
	}

	// What no organization could run with is refused, and nothing changes.
	for _, bad := range []map[string]any{{"db_memory_bytes": 1}, {"db_cpus": 0.01}} {
		problem(t, e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]any{"limit_overrides": bad}), 422, "invalid-request")
	}
	problem(t, e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]any{"limit_overrides": map[string]any{"max_databases": -1}}), 400, "bad-request")
}

func TestStatusIsPublicAndReflectsBacklog(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	var st gen.ServiceStatus
	r := e.do("GET", "/status", "", nil)
	r.decode(t, &st)

	if r.Status != 200 || st.Status != gen.ServiceStatusStatusOperational || len(st.Components) < 4 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	if strings.Contains(string(r.Body), string(u.OrgID)) || strings.Contains(string(r.Body), "a@example.com") {
		t.Fatalf("status leaks tenant data: %s", r.Body)
	}
	// A creation nobody processes for a long time makes the service degraded, then an outage.
	e.createDB(u.Token, "docs")
	e.advance(6 * time.Minute)
	e.do("GET", "/status", "", nil).decode(t, &st)

	if st.Status != gen.ServiceStatusStatusDegraded {
		t.Fatalf("after 6 minutes: %+v", st)
	}
	e.advance(31 * time.Minute)
	e.do("GET", "/status", "", nil).decode(t, &st)

	if st.Status != gen.ServiceStatusStatusOutage {
		t.Fatalf("after 37 minutes: %+v", st)
	}
}

func TestAdminSuspendsAnOrganization(t *testing.T) {
	e := newEnv(t)
	boss := e.verifiedUser("boss@example.com")
	cust := e.verifiedUser("cust@example.com")
	e.makeAdmin(boss, true)
	id, _ := e.createDB(cust.Token, "docs")

	// What signup returns is an API token; signing in makes a session, which is what the console holds.
	api, session := cust.Token, e.session(cust)
	problem(t, e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]any{}), 400, "bad-request")

	var upd gen.AdminOrg
	r := e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]bool{"suspended": true})
	r.decode(t, &upd)

	if r.Status != 200 || !upd.Suspended || upd.Plan != "free" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	// Someone signed in can still look around, and sees why.
	var org gen.Org
	r = e.do("GET", "/orgs/"+string(cust.OrgID), session, nil)
	r.decode(t, &org)

	if org.Suspended == nil || !*org.Suspended {
		t.Fatalf("the organization does not say it is suspended: %d %s", r.Status, r.Body)
	}

	for _, path := range []string{"/databases", "/databases/" + id, "/databases/" + id + "/backups", "/me"} {
		if r := e.do("GET", path, session, nil); r.Status != 200 {
			t.Fatalf("GET %s while suspended: %d %s", path, r.Status, r.Body)
		}
	}
	// Nothing is written, and the contents of backups stay closed.
	problem(t, e.do("POST", "/databases", session, map[string]string{"name": "more"}), 403, "org-suspended")
	problem(t, e.do("POST", "/databases/"+id+"/backups", session, nil), 403, "org-suspended")
	problem(t, e.do("GET", "/backups/"+ids.New()+"/download", session, nil), 403, "org-suspended")
	// An API token gets nothing at all.
	problem(t, e.do("GET", "/databases", api, nil), 403, "org-suspended")
	// The gateway checks tokens the same way and lets neither in.
	for _, tok := range []string{api, session} {
		req := httptest.NewRequest("GET", "/v1/databases/"+id+"/query", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()

		if _, ok := e.authn.Authenticate(w, req); ok || w.Code != 403 || !strings.Contains(w.Body.String(), "org-suspended") {
			t.Fatalf("the gateway let a suspended organization in: %v %d %s", ok, w.Code, w.Body)
		}
	}
	// Deleting is open.
	if r := e.do("DELETE", "/databases/"+id, session, nil); r.Status == 403 {
		t.Fatalf("deleting while suspended: %s", r.Body)
	}

	log := e.do("GET", "/orgs/"+string(cust.OrgID)+"/audit-log?action=org.suspend", session, nil)
	if !strings.Contains(string(log.Body), "org.suspend") {
		t.Fatalf("audit: %s", log.Body)
	}

	e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]bool{"suspended": false}).decode(t, &upd)

	if upd.Suspended {
		t.Fatalf("still suspended: %+v", upd)
	}

	if r := e.do("GET", "/databases", api, nil); r.Status != 200 {
		t.Fatalf("after the suspension is lifted: %d %s", r.Status, r.Body)
	}
}

func TestAdminSuspendsAUser(t *testing.T) {
	e := newEnv(t)
	boss := e.verifiedUser("boss@example.com")
	cust := e.verifiedUser("cust@example.com")
	e.makeAdmin(boss, true)
	session := e.session(cust)

	var found gen.AdminUser
	e.do("GET", "/admin/users?email=Cust@Example.com", boss.Token, nil).decode(t, &found)

	if found.Id != cust.ID || found.Suspended || !found.EmailVerified {
		t.Fatalf("%+v", found)
	}
	problem(t, e.do("GET", "/admin/users?email=nobody@example.com", boss.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/admin/users?email=cust@example.com", cust.Token, nil), 404, "not-found")
	problem(t, e.do("PATCH", "/admin/users/"+boss.ID, boss.Token, map[string]bool{"suspended": true}), 409, "conflict")
	// Nobody who is not a platform administrator can find a user, or even tell the endpoint exists,
	// whatever they sign in with. Their answers match those of a path that does not exist.
	other := e.verifiedUser("other@example.com")
	var made gen.TokenCreated
	e.do("POST", "/tokens", other.Token, map[string]any{"name": "narrow", "scopes": []string{"db:read"}}).decode(t, &made)

	for _, tok := range []string{cust.Token, session, other.Token, e.session(other), made.Secret, ""} {
		want := 404
		if tok == "" {
			want = 401
		}

		for _, c := range [][]string{{"GET", "/admin/users?email=boss@example.com"}, {"PATCH", "/admin/users/" + boss.ID}} {
			r := e.do(c[0], c[1], tok, map[string]bool{"suspended": true})

			if r.Status != want || strings.Contains(string(r.Body), "boss@example.com") {
				t.Fatalf("%s %s with %q: %d %s", c[0], c[1], tok, r.Status, r.Body)
			}
		}
	}

	if b, _ := e.store.GetUser(context.Background(), boss.ID); b.Suspended {
		t.Fatal("a customer suspended the administrator")
	}

	// The answer carries what an operator needs and no credentials.
	raw := e.do("GET", "/admin/users?email=cust@example.com", boss.Token, nil)

	for _, leak := range []string{"password", "mfa", "hash"} {
		if strings.Contains(strings.ToLower(string(raw.Body)), leak) {
			t.Fatalf("a user lookup returns %q: %s", leak, raw.Body)
		}
	}

	log := e.do("GET", "/orgs/"+string(boss.OrgID)+"/audit-log?action=admin.user_lookup", boss.Token, nil)
	if !strings.Contains(string(log.Body), "users/"+cust.ID) {
		t.Fatalf("the lookup is not in the audit log: %s", log.Body)
	}

	var upd gen.AdminUser
	r := e.do("PATCH", "/admin/users/"+cust.ID, boss.Token, map[string]bool{"suspended": true})
	r.decode(t, &upd)

	if r.Status != 200 || !upd.Suspended {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	// Every token of theirs stops, the session and the API token alike, and so does signing in.
	for _, tok := range []string{session, cust.Token} {
		problem(t, e.do("GET", "/me", tok, nil), 403, "user-suspended")
	}
	problem(t, e.do("POST", "/login", "", map[string]string{"email": cust.Email, "password": testPassword}), 403, "user-suspended")
	// The wrong password still says nothing about the account.
	problem(t, e.do("POST", "/login", "", map[string]string{"email": cust.Email, "password": "not the password"}), 401, "invalid-credentials")

	req := httptest.NewRequest("GET", "/v1/databases/"+ids.New()+"/query", nil)
	req.Header.Set("Authorization", "Bearer "+cust.Token)
	w := httptest.NewRecorder()

	if _, ok := e.authn.Authenticate(w, req); ok || w.Code != 403 {
		t.Fatalf("the gateway let a suspended user in: %v %d %s", ok, w.Code, w.Body)
	}
	// Somebody else in the same organization is not affected.
	if r := e.do("GET", "/me", boss.Token, nil); r.Status != 200 {
		t.Fatalf("another user: %d %s", r.Status, r.Body)
	}

	e.do("PATCH", "/admin/users/"+cust.ID, boss.Token, map[string]bool{"suspended": false}).decode(t, &upd)

	if upd.Suspended {
		t.Fatalf("still suspended: %+v", upd)
	}

	if r := e.do("GET", "/me", session, nil); r.Status != 200 {
		t.Fatalf("after the suspension is lifted: %d %s", r.Status, r.Body)
	}
	// Both changes are recorded against the user's id, without their address.
	for _, action := range []string{"user.suspend", "user.resume"} {
		log := e.do("GET", "/orgs/"+string(boss.OrgID)+"/audit-log?action="+action, boss.Token, nil)
		if body := string(log.Body); !strings.Contains(body, "users/"+cust.ID) || strings.Contains(body, cust.Email) {
			t.Fatalf("the %s entry: %s", action, body)
		}
	}
}

func TestAdminUserLookupsAreLimited(t *testing.T) {
	e := newEnv(t)
	boss := e.verifiedUser("boss@example.com")
	e.makeAdmin(boss, true)

	var last resp
	n := 0

	for ; n < 100; n++ {
		last = e.do("GET", "/admin/users?email=nobody"+strings.Repeat("x", n%5)+"@example.com", boss.Token, nil)

		if last.Status == 429 {
			break
		}
	}

	if last.Status != 429 || n < 30 {
		t.Fatalf("lookups stopped after %d: %d %s", n, last.Status, last.Body)
	}
	// The limit is the operator's own; the rest of the API is unaffected.
	if r := e.do("GET", "/me", boss.Token, nil); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

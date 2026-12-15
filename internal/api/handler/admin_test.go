package handler_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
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
	problem(t, e.do("PATCH", "/admin/orgs/"+string(cust.OrgID), boss.Token, map[string]string{"plan": "enterprise"}), 400, "bad-request")
	problem(t, e.do("PATCH", "/admin/orgs/0192f3b0-7c1e-7a4b-9d3e-5f6a7b8c9d0e", boss.Token, map[string]string{"plan": "pro"}), 404, "not-found")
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

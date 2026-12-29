package handler_test

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// access sets what bob may do with a database; "" takes his own access back.
func (v reviewed) access(t *testing.T, id ids.DatabaseID, a string) {
	t.Helper()

	path, r := "/databases/"+string(id)+"/access/"+v.bob.ID, resp{}
	if a == "" {
		r = v.e.do("DELETE", path, v.owner.Token, nil)
	} else {
		r = v.e.do("PUT", path, v.owner.Token, map[string]string{"access": a})
	}

	if r.Status >= 300 {
		t.Fatalf("access %q: %d %s", a, r.Status, r.Body)
	}
}

func (v reviewed) members(t *testing.T, a string) {
	t.Helper()

	if r := v.e.do("PUT", "/orgs/"+string(v.owner.OrgID)+"/member-access", v.owner.Token, map[string]string{"access": a}); r.Status != 200 {
		t.Fatalf("member access: %d %s", r.Status, r.Body)
	}
}

// sees is what the list of databases holds for a token: name to access.
func (v reviewed) sees(t *testing.T, token string, want map[string]string) {
	t.Helper()

	var l gen.DatabaseList
	v.e.do("GET", "/databases", token, nil).decode(t, &l)
	got := map[string]string{}

	for _, d := range l.Items {
		got[d.Name] = string(*d.Access)
	}

	if !maps.Equal(got, want) {
		t.Fatalf("sees %v, want %v", got, want)
	}
}

func TestAccessToADatabaseIsPerMember(t *testing.T) {
	v := reviewEnv(t)
	src, br := v.src.Name, v.br.Name

	// Nothing changes until someone changes it.
	v.sees(t, v.bobIn, map[string]string{src: "write", br: "write"})
	v.access(t, v.src.ID, "read")
	v.sees(t, v.bobIn, map[string]string{src: "read", br: "read"})
	v.access(t, v.src.ID, "none")
	v.sees(t, v.bobIn, map[string]string{})
	v.access(t, v.src.ID, "")
	v.sees(t, v.bobIn, map[string]string{src: "write", br: "write"})

	// The default goes for all, and what is a member's own goes before it.
	v.members(t, "none")
	v.sees(t, v.bobIn, map[string]string{})
	v.access(t, v.src.ID, "write")
	v.sees(t, v.bobIn, map[string]string{src: "write", br: "write"})
	v.sees(t, v.carolIn, map[string]string{src: "write", br: "write"})
	v.sees(t, v.ownerIn, map[string]string{src: "write", br: "write"})

	var o gen.Org
	v.e.do("GET", "/orgs/"+string(v.owner.OrgID), v.bobIn, nil).decode(t, &o)

	if o.MemberAccess == nil || *o.MemberAccess != "none" {
		t.Fatalf("%+v", o)
	}

	for _, id := range []ids.DatabaseID{v.src.ID, v.br.ID} {
		var l gen.DatabaseAccessList
		v.e.do("GET", "/databases/"+string(id)+"/access", v.owner.Token, nil).decode(t, &l)
		got := map[string]bool{}

		for _, m := range l.Items {
			got[m.Email+" "+string(m.Role)+" "+string(m.Access)] = m.Own
		}

		if !maps.Equal(got, map[string]bool{"owner@example.com owner write": false, "carol@example.com admin write": false, "bob@example.com member write": true}) {
			t.Fatalf("%v", got)
		}
	}

	if a := v.e.auditActions(); !strings.Contains(a, "database.access") || !strings.Contains(a, "org.member_access") {
		t.Fatal(a)
	}
}

func TestWhoAndWhatAccessCanBeSetOn(t *testing.T) {
	v := reviewEnv(t)
	path := func(id ids.DatabaseID, user string) string { return "/databases/" + string(id) + "/access/" + user }
	read := map[string]string{"access": "read"}

	problem(t, v.e.do("PUT", path(v.src.ID, v.bob.ID), v.bobIn, read), 403, "forbidden")
	problem(t, v.e.do("GET", "/databases/"+string(v.src.ID)+"/access", v.bobIn, nil), 403, "forbidden")
	problem(t, v.e.do("PUT", "/orgs/"+string(v.owner.OrgID)+"/member-access", v.bobIn, read), 403, "forbidden")
	problem(t, v.e.do("PUT", path(v.br.ID, v.bob.ID), v.owner.Token, read), 409, "conflict")
	problem(t, v.e.do("PUT", path(v.src.ID, v.owner.ID), v.owner.Token, read), 409, "conflict")
	problem(t, v.e.do("PUT", path(v.src.ID, ids.New()), v.owner.Token, read), 404, "not-found")
	problem(t, v.e.do("DELETE", path(v.src.ID, v.bob.ID), v.owner.Token, nil), 404, "not-found")

	// Another organization's administrator reaches none of it.
	problem(t, v.e.do("PUT", path(v.src.ID, v.bob.ID), v.bob.Token, read), 404, "not-found")
	problem(t, v.e.do("PUT", "/orgs/"+string(v.owner.OrgID)+"/member-access", v.bob.Token, read), 404, "not-found")
}

// Every route of a database, those added later too, answers as if it did not exist.
func TestADatabaseWithoutAccessDoesNotExist(t *testing.T) {
	v := reviewEnv(t)
	v.access(t, v.src.ID, "none")

	spec, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	n := 0

	for path, item := range spec.Paths.Map() {
		if !strings.HasPrefix(path, "/databases/{id}") {
			continue
		}

		for method := range item.Operations() {
			for _, id := range []ids.DatabaseID{v.src.ID, v.br.ID} {
				p := strings.NewReplacer("{id}", string(id), "{user_id}", v.bob.ID, "{query_id}", ids.New()).Replace(path)
				problem(t, v.e.do(method, p, v.bobIn, nil), 404, "not-found")
				n++
			}
		}
	}

	if n < 60 {
		t.Fatalf("only %d requests", n)
	}
}

func TestReadAccessDoesNotChange(t *testing.T) {
	v := reviewEnv(t)
	bk := v.e.readyBackup(v.owner, v.src.ID, "available")
	v.access(t, v.src.ID, "read")

	src, br := "/databases/"+string(v.src.ID), "/databases/"+string(v.br.ID)
	d, tag := v.e.getDB(v.bobIn, string(v.src.ID))

	if *d.Access != "read" {
		t.Fatalf("%+v", d)
	}

	for _, p := range []string{src + "/backups", src + "/insights", src + "/queries", "/backups/" + bk} {
		if r := v.e.do("GET", p, v.bobIn, nil); r.Status != 200 {
			t.Errorf("GET %s: %d %s", p, r.Status, r.Body)
		}
	}

	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"PATCH", src, map[string]any{"name": "mine"}},
		{"POST", src + "/branches", map[string]any{"name": "b2"}},
		{"POST", src + "/backups", nil},
		{"POST", src + "/restore", map[string]any{"name": "copy", "backup_id": bk}},
		{"POST", src + "/queries", map[string]any{"name": "q", "query": "SELECT 1"}},
		{"POST", br + "/merge", nil},
		{"POST", br + "/reset", nil},
		{"POST", br + "/revert-merge", nil},
		{"POST", br + "/review", nil},
	} {
		r := v.e.do(c.method, c.path, v.bobIn, c.body, "Idempotency-Key", key(), "If-Match", tag)

		if p := problem(t, r, 403, "forbidden"); p.Detail == nil || !strings.Contains(*p.Detail, "only read") {
			t.Errorf("%s %s: %s", c.method, c.path, r.Body)
		}
	}
}

func TestAccessCoversWhatIsNotUnderTheDatabase(t *testing.T) {
	v := reviewEnv(t)
	open, op := v.e.createDB(v.owner.Token, "open")
	hidden, hop := v.e.createDB(v.owner.Token, "hidden")
	bk := v.e.readyBackup(v.owner, ids.DatabaseID(hidden), "available")
	v.access(t, ids.DatabaseID(hidden), "none")
	v.access(t, v.src.ID, "none")

	var ops gen.OperationList
	v.e.do("GET", "/operations", v.bobIn, nil).decode(t, &ops)

	if len(ops.Items) != 1 || ops.Items[0].Id != op.Id {
		t.Fatalf("%+v", ops.Items)
	}
	problem(t, v.e.do("GET", "/operations/"+hop.Id, v.bobIn, nil), 404, "not-found")
	problem(t, v.e.do("POST", "/operations/"+hop.Id+"/cancel", v.bobIn, nil), 404, "not-found")
	problem(t, v.e.do("GET", "/backups/"+bk, v.bobIn, nil), 404, "not-found")
	v.access(t, ids.DatabaseID(open), "read")
	problem(t, v.e.do("POST", "/operations/"+op.Id+"/cancel", v.bobIn, nil), 403, "forbidden")

	// The totals are the organization's; which databases there are is not told.
	day := v.e.now().Format("2006-01-02")
	for _, id := range []string{open, hidden} {
		if err := v.e.store.AddUsage(context.Background(), []store.UsageRow{{OrgID: v.owner.OrgID, DatabaseID: ids.DatabaseID(id), Day: day, Queries: 5}}); err != nil {
			t.Fatal(err)
		}
	}
	var u gen.UsageReport
	r := v.e.do("GET", "/usage", v.bobIn, nil)
	r.decode(t, &u)

	if u.Totals.Queries != 10 || strings.Contains(string(r.Body), hidden) || !strings.Contains(string(r.Body), open) || strings.Contains(string(r.Body), string(v.src.ID)) {
		t.Fatalf("%s", r.Body)
	}
	v.e.do("GET", "/usage?database_id="+hidden, v.bobIn, nil).decode(t, &u)

	if u.Totals.Queries != 0 || len(u.Databases) != 0 {
		t.Fatalf("%+v", u)
	}

	// Nor by asking for a token to it.
	problem(t, v.e.do("POST", "/tokens", v.bobIn, map[string]any{"name": "x", "scopes": []string{"db:read"}, "database_ids": []string{hidden}}), 403, "forbidden")
}

// A token does not outlive the access of whoever made it, limited to databases or not.
func TestTokensFollowTheAccessOfTheirMaker(t *testing.T) {
	v := reviewEnv(t)
	src := "/databases/" + string(v.src.ID)
	var secrets []string

	for _, limit := range []any{nil, []string{string(v.src.ID)}} {
		body := map[string]any{"name": "ci", "scopes": []string{"db:read", "db:write"}}
		if limit != nil {
			body["database_ids"] = limit
		}
		secrets = append(secrets, v.e.token(v.bobIn, body).Secret)
	}

	check := func(get, patch int) {
		t.Helper()

		for _, s := range secrets {
			_, tag := v.e.getDB(v.owner.Token, string(v.src.ID))

			if r := v.e.do("GET", src, s, nil); r.Status != get {
				t.Fatalf("get: %d, want %d", r.Status, get)
			}

			if r := v.e.do("PATCH", src, s, map[string]any{"config": map[string]any{"timeout_s": 5}}, "Idempotency-Key", key(), "If-Match", tag); r.Status != patch {
				t.Fatalf("patch: %d, want %d: %s", r.Status, patch, r.Body)
			}
		}
	}
	check(200, 202)
	v.access(t, v.src.ID, "read")
	check(200, 403)
	v.access(t, v.src.ID, "none")
	check(404, 404)
	v.access(t, v.src.ID, "write")
	check(200, 202)
}

func TestACopyIsClosedToWhomItsSourceIs(t *testing.T) {
	v := reviewEnv(t)
	bk := v.e.readyBackup(v.owner, v.src.ID, "available")
	v.access(t, v.src.ID, "none")

	if r := v.e.do("POST", "/databases/"+string(v.src.ID)+"/restore", v.owner.Token, map[string]any{"name": "copy", "backup_id": bk}, "Idempotency-Key", key()); r.Status != 202 {
		t.Fatalf("restore: %d %s", r.Status, r.Body)
	}
	v.sees(t, v.bobIn, map[string]string{})
}

func TestOnlyAdministratorsCreateDatabasesInAClosedOrganization(t *testing.T) {
	v := reviewEnv(t)
	create := func(token, name string) resp {
		return v.e.do("POST", "/databases", token, map[string]any{"name": name}, "Idempotency-Key", key())
	}

	for _, a := range []string{"read", "none"} {
		v.members(t, a)
		problem(t, create(v.bobIn, "bobs"), 403, "forbidden")
	}

	if r := create(v.carolIn, "carols"); r.Status != http.StatusAccepted {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	v.members(t, "write")

	if r := create(v.bobIn, "bobs"); r.Status != http.StatusAccepted {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

// An approval counts only as long as whoever gave it could change the database.
func TestApprovalEndsWithTheAccess(t *testing.T) {
	v := reviewEnv(t)
	if r := v.do("POST", "/review", v.ownerIn, nil); r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	v.access(t, v.src.ID, "read")
	problem(t, v.do("POST", "/review/approve", v.bobIn, map[string]any{"revision": 1}), 403, "forbidden")
	v.access(t, v.src.ID, "write")

	if r := v.do("POST", "/review/approve", v.bobIn, map[string]any{"revision": 1}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	var l gen.ReviewList
	v.e.do("GET", "/reviews", v.bobIn, nil).decode(t, &l)

	if len(l.Items) != 1 || !l.Items[0].Approved {
		t.Fatalf("%+v", l.Items)
	}
	v.access(t, v.src.ID, "none")
	v.refused(t)
	v.e.do("GET", "/reviews", v.bobIn, nil).decode(t, &l)

	if len(l.Items) != 0 {
		t.Fatalf("%+v", l.Items)
	}
}

package handler_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
)

func TestSavedQueriesAreTheAuthorsUntilShared(t *testing.T) {
	e := newEnv(t)
	owner, stranger := e.verifiedUser("owner@example.com"), e.verifiedUser("x@example.com")
	id, _ := e.createDB(owner.Token, "docs")
	other, _ := e.createDB(owner.Token, "other")
	ann, bob := e.verifiedUser("ann@example.com"), e.verifiedUser("bob@example.com")
	e.join(owner, ann, "ann@example.com", "member")
	e.join(owner, bob, "bob@example.com", "member")

	in := func(u user) string {
		t.Helper()
		var tok gen.TokenCreated
		e.do("POST", "/tokens", e.session(u), map[string]any{"name": "s", "kind": "session", "expires_in_days": 1, "org_id": string(owner.OrgID), "scopes": []string{"db:read", "db:write"}}).decode(t, &tok)

		return tok.Secret
	}
	annTok, bobTok := in(ann), in(bob)
	base := "/databases/" + id + "/queries"
	list := func(token string) string {
		t.Helper()
		var l gen.SavedQueryList
		e.do("GET", base, token, nil).decode(t, &l)
		var out []string

		for _, q := range l.Items {
			out = append(out, fmt.Sprintf("%s:%s:%v", q.Name, q.Visibility, q.Mine))
		}

		return strings.Join(out, " ")
	}
	save := func(token string, body map[string]any) resp { return e.do("POST", base, token, body) }

	r := save(annTok, map[string]any{"name": " mine ", "query": "SELECT 1"})
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	var q gen.SavedQuery
	r.decode(t, &q)
	one := base + "/" + q.Id

	// A private one is nobody else's, not even an owner's.
	if list(annTok) != "mine:private:true" || list(bobTok) != "" || list(owner.Token) != "" {
		t.Fatalf("%q %q %q", list(annTok), list(bobTok), list(owner.Token))
	}

	for _, tok := range []string{bobTok, owner.Token} {
		problem(t, e.do("PATCH", one, tok, map[string]any{"name": "x"}), 404, "not-found")
		problem(t, e.do("DELETE", one, tok, nil), 404, "not-found")
	}

	if strings.Contains(e.auditActions(), "saved_query") {
		t.Fatal("a private query is in the organization's log")
	}

	if r := e.do("PATCH", one, annTok, map[string]any{"visibility": "organization"}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	if list(bobTok) != "mine:organization:false" {
		t.Fatal(list(bobTok))
	}

	for _, tok := range []string{bobTok, owner.Token} {
		problem(t, e.do("PATCH", one, tok, map[string]any{"query": "DROP TABLE t"}), 403, "forbidden")
	}
	problem(t, e.do("DELETE", one, bobTok, nil), 403, "forbidden")

	// The same name is another member's to use, not the author's twice.
	problem(t, save(annTok, map[string]any{"name": "mine", "query": "SELECT 2"}), 409, "conflict")

	if r := save(bobTok, map[string]any{"name": "mine", "query": "SELECT 2"}); r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	if r := e.do("PATCH", one, annTok, map[string]any{"visibility": "private"}); r.Status != 200 || list(owner.Token) != "" {
		t.Fatalf("%d %q", r.Status, list(owner.Token))
	}
	e.do("PATCH", one, annTok, map[string]any{"visibility": "organization"})

	if r := e.do("DELETE", one, owner.Token, nil); r.Status != 204 || list(annTok) != "" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	for _, a := range []string{"saved_query.share", "saved_query.unshare", "saved_query.delete"} {
		if !strings.Contains(e.auditActions(), a) {
			t.Errorf("%s is not in the log", a)
		}
	}

	// Another organization, another database, a token that only reads.
	problem(t, e.do("GET", base, stranger.Token, nil), 404, "not-found")
	r = save(owner.Token, map[string]any{"name": "o", "query": "SELECT 1", "visibility": "organization"})
	r.decode(t, &q)
	problem(t, e.do("DELETE", "/databases/"+other+"/queries/"+q.Id, owner.Token, nil), 404, "not-found")
	ro := e.tokenWith(owner, "db:read")

	if list(ro) != "o:organization:true" {
		t.Fatal(list(ro))
	}
	problem(t, save(ro, map[string]any{"name": "r", "query": "SELECT 1"}), 403, "forbidden")
	problem(t, save(owner.Token, map[string]any{"name": "  ", "query": "SELECT 1"}), 422, "invalid-request")
	problem(t, save(owner.Token, map[string]any{"name": "e", "query": " "}), 422, "invalid-request")
	problem(t, save(owner.Token, map[string]any{"name": "e", "query": "SELECT 1", "visibility": "public"}), 400, "bad-request")
}

func TestSavedQueriesHaveALimit(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	id, _ := e.createDB(u.Token, "docs")

	for i := range 101 {
		r := e.do("POST", "/databases/"+id+"/queries", u.Token, map[string]any{"name": fmt.Sprint(i), "query": "SELECT 1"})
		if i < 100 && r.Status != 201 {
			t.Fatalf("%d: %d %s", i, r.Status, r.Body)
		} else if i == 100 {
			problem(t, r, 403, "quota-exceeded")
		}
	}
}

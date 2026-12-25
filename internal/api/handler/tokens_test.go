package handler_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
)

func (e *env) token(from string, body map[string]any) gen.TokenCreated {
	e.t.Helper()

	r := e.do("POST", "/tokens", from, body)
	if r.Status != 201 {
		e.t.Fatalf("create token: %d %s", r.Status, r.Body)
	}

	var t gen.TokenCreated
	r.decode(e.t, &t)

	return t
}

func TestTheTokenOfASignUpExpires(t *testing.T) {
	e := newEnv(t)

	var res gen.AuthResult
	e.do("POST", "/signup", "", map[string]string{"email": "a@example.com", "password": testPassword}).decode(t, &res)

	if exp := res.Token.Token.ExpireTime; exp == nil || exp.Sub(e.now()).Round(24*time.Hour) != 90*24*time.Hour {
		t.Fatalf("expires %v", exp)
	}
	e.advance(91 * 24 * time.Hour)

	if r := e.do("GET", "/me", res.Token.Secret, nil); r.Status != 401 {
		t.Fatalf("after 91 days: %d", r.Status)
	}
}

func TestRotatingATokenKeepsWhatItMayDo(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	old := e.token(u.Token, map[string]any{"name": "ci", "scopes": []string{"db:read"}, "expires_in_days": 30, "allowed_cidrs": []string{"0.0.0.0/0", "::/0"}})
	e.advance(20 * 24 * time.Hour)

	r := e.do("POST", "/tokens/"+old.Token.Id+"/rotate", u.Token, nil)
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	var now gen.TokenCreated
	r.decode(t, &now)

	if now.Secret == old.Secret || now.Token.Name != "ci" || len(now.Token.Scopes) != 1 || now.Token.Scopes[0] != gen.DbRead || now.Token.AllowedCidrs == nil || len(*now.Token.AllowedCidrs) != 2 {
		t.Fatalf("%+v", now.Token)
	}

	if left := now.Token.ExpireTime.Sub(e.now()).Round(24 * time.Hour); left != 30*24*time.Hour {
		t.Fatalf("lasts %v", left)
	}

	if r := e.do("GET", "/databases", old.Secret, nil); r.Status != 401 {
		t.Fatalf("the old one: %d", r.Status)
	}

	if r := e.do("GET", "/databases", now.Secret, nil); r.Status != 200 {
		t.Fatalf("the new one: %d", r.Status)
	}
	problem(t, e.do("POST", "/tokens/"+old.Token.Id+"/rotate", u.Token, nil), 404, "not-found")
}

// The answer is a secret that works, so a weak token must not get a strong one out of it.
func TestRotatingGivesNoMoreThanTheCallerHas(t *testing.T) {
	e := newEnv(t)
	u, other := e.verifiedUser("a@example.com"), e.verifiedUser("b@example.com")
	e.join(u, other, "b@example.com", "admin")
	strong := e.token(u.Token, map[string]any{"name": "strong", "scopes": []string{"org:admin"}})
	weak := e.token(u.Token, map[string]any{"name": "weak", "scopes": []string{"db:read"}})

	problem(t, e.do("POST", "/tokens/"+strong.Token.Id+"/rotate", weak.Secret, nil), 403, "forbidden")
	// Nor may anyone rotate another member's, an administrator included.
	admin := e.token(other.Token, map[string]any{"name": "x", "scopes": []string{"db:read", "org:admin"}, "org_id": string(u.OrgID)})
	problem(t, e.do("POST", "/tokens/"+strong.Token.Id+"/rotate", admin.Secret, nil), 404, "not-found")

	if r := e.do("GET", "/me", strong.Secret, nil); r.Status != 200 {
		t.Fatalf("a refused rotation ended the token: %d", r.Status)
	}
}

func TestAdministratorsSeeAndRevokeMembersTokens(t *testing.T) {
	e := newEnv(t)
	owner, admin, member := e.verifiedUser("owner@example.com"), e.verifiedUser("admin@example.com"), e.verifiedUser("member@example.com")
	e.join(owner, admin, "admin@example.com", "admin")
	e.join(owner, member, "member@example.com", "member")
	in := func(u user, scope string) gen.TokenCreated {
		return e.token(u.Token, map[string]any{"name": "ci", "scopes": []string{scope}, "org_id": string(owner.OrgID)})
	}
	byAdmin, byMember := in(admin, "org:admin"), in(member, "db:read")
	base := "/orgs/" + string(owner.OrgID) + "/tokens"

	var list gen.OrgTokenList
	e.do("GET", base, byAdmin.Secret, nil).decode(t, &list)

	var ownersToken string

	emails := map[string]bool{}

	for _, it := range list.Items {
		emails[it.Email] = true

		if it.UserId == owner.ID {
			ownersToken = it.Token.Id
		}
	}

	if len(emails) != 3 || ownersToken == "" {
		t.Fatalf("%+v", list.Items)
	}
	problem(t, e.do("GET", base, byMember.Secret, nil), 403, "forbidden")
	problem(t, e.do("DELETE", base+"/"+byAdmin.Token.Id, byMember.Secret, nil), 403, "forbidden")
	problem(t, e.do("DELETE", base+"/"+ownersToken, byAdmin.Secret, nil), 403, "forbidden")

	if r := e.do("DELETE", base+"/"+byMember.Token.Id, byAdmin.Secret, nil); r.Status != 204 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	if r := e.do("GET", "/databases", byMember.Secret, nil); r.Status != 401 {
		t.Fatalf("a revoked token: %d", r.Status)
	}
	// Another organization's administrator reaches none of it.
	rival := e.verifiedUser("rival@example.com")
	problem(t, e.do("GET", base, rival.Token, nil), 404, "not-found")
	problem(t, e.do("DELETE", "/orgs/"+string(rival.OrgID)+"/tokens/"+byAdmin.Token.Id, rival.Token, nil), 404, "not-found")
}

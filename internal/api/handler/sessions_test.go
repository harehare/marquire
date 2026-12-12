package handler_test

import (
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
)

// signIn logs the user in as a client that describes itself as agent, from ip.
func (e *env) signIn(t *testing.T, u user, agent, ip string) gen.TokenCreated {
	t.Helper()
	before := e.ip

	e.ip = ip + ":4000"
	defer func() { e.ip = before }()

	r := e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}, "User-Agent", agent)
	if r.Status != 200 {
		t.Fatalf("login: %d %s", r.Status, r.Body)
	}
	var res gen.AuthResult
	r.decode(t, &res)

	return res.Token
}

func (e *env) sessions(t *testing.T, token string) []gen.Session {
	t.Helper()

	r := e.do("GET", "/sessions", token, nil)
	if r.Status != 200 {
		t.Fatalf("sessions: %d %s", r.Status, r.Body)
	}
	var l gen.SessionList
	r.decode(t, &l)

	return l.Items
}

func TestSessionsListShowWhereEachSignInCameFrom(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com") // its signup token is an API token, not a session
	laptop := e.signIn(t, u, "Mozilla/5.0 (Macintosh) Firefox/130", "198.51.100.1")
	phone := e.signIn(t, u, "Mozilla/5.0 (iPhone) Safari/17", "203.0.113.5")

	got := e.sessions(t, laptop.Secret)
	if len(got) != 2 {
		t.Fatalf("want 2 sessions, got %+v", got)
	}

	by := map[string]gen.Session{}
	for _, s := range got {
		by[s.Id] = s
	}

	l, p := by[laptop.Token.Id], by[phone.Token.Id]
	if !l.Current || p.Current {
		t.Fatalf("only the caller's own session is current: laptop %v, phone %v", l.Current, p.Current)
	}

	if l.UserAgent != "Mozilla/5.0 (Macintosh) Firefox/130" || l.Ip != "198.51.100.1" || p.UserAgent != "Mozilla/5.0 (iPhone) Safari/17" || p.Ip != "203.0.113.5" {
		t.Fatalf("where each came from: %+v / %+v", l, p)
	}

	if l.ExpireTime == nil {
		t.Fatal("a session expires")
	}
	// The sessions are not API tokens: they do not show up in, or count toward, the token list.
	var list gen.TokenList
	e.do("GET", "/tokens", u.Token, nil).decode(t, &list)

	for _, tok := range list.Items {
		if tok.Id == laptop.Token.Id || tok.Id == phone.Token.Id {
			t.Fatalf("a session is listed as a token: %+v", tok)
		}
	}
	// An API token can look at the sessions too, and none of them is current for it.
	for _, s := range e.sessions(t, u.Token) {
		if s.Current {
			t.Fatalf("the API token is not a session: %+v", s)
		}
	}
}

func TestSessionRecordsWhereItWasLastUsed(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	s := e.signIn(t, u, "Firefox", "198.51.100.1")

	e.ip = "203.0.113.77:5000" // the same session turns up somewhere else, right away
	if r := e.do("GET", "/me", s.Secret, nil); r.Status != 200 {
		t.Fatalf("me: %d", r.Status)
	}

	for _, x := range e.sessions(t, s.Secret) {
		if x.Id == s.Token.Id && (x.Ip != "198.51.100.1" || x.LastUsedIp != "203.0.113.77" || x.LastUsedTime == nil) {
			t.Fatalf("created from the first address, last seen at the second: %+v", x)
		}
	}
}

func TestSessionsCanBeEndedOneAtATimeOrAllButThisOne(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	a, b, c := e.signIn(t, u, "A", "198.51.100.1"), e.signIn(t, u, "B", "198.51.100.2"), e.signIn(t, u, "C", "198.51.100.3")

	if r := e.do("DELETE", "/sessions/"+b.Token.Id, a.Secret, nil); r.Status != 204 {
		t.Fatalf("revoke: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("GET", "/me", b.Secret, nil), 401, "unauthorized")
	problem(t, e.do("DELETE", "/sessions/"+b.Token.Id, a.Secret, nil), 404, "not-found") // already gone
	// An API token is not a session, so this endpoint cannot be used to revoke it.
	problem(t, e.do("DELETE", "/sessions/"+u.Token[len("mqr_"):len("mqr_")+8], a.Secret, nil), 400, "bad-request")

	var res gen.SessionsRevoked
	r := e.do("POST", "/sessions/revoke-others", a.Secret, nil)
	r.decode(t, &res)

	if r.Status != 200 || res.Revoked != 1 {
		t.Fatalf("revoke others: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("GET", "/me", c.Secret, nil), 401, "unauthorized")

	if r := e.do("GET", "/me", a.Secret, nil); r.Status != 200 {
		t.Fatalf("the current session must survive: %d", r.Status)
	}

	if r := e.do("GET", "/me", u.Token, nil); r.Status != 200 {
		t.Fatalf("API tokens must survive: %d", r.Status)
	}

	// Revoking your own session is a log out.
	if r := e.do("DELETE", "/sessions/"+a.Token.Id, a.Secret, nil); r.Status != 204 {
		t.Fatalf("log out: %d", r.Status)
	}
	problem(t, e.do("GET", "/me", a.Secret, nil), 401, "unauthorized")
}

func TestOneUserCannotEndAnotherUsersSession(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.verifiedUser("a@example.com"), e.verifiedUser("b@example.com")
	as := e.signIn(t, alice, "A", "198.51.100.1")
	bs := e.signIn(t, bob, "B", "198.51.100.2")
	problem(t, e.do("DELETE", "/sessions/"+as.Token.Id, bs.Secret, nil), 404, "not-found")

	if r := e.do("POST", "/sessions/revoke-others", bs.Secret, nil); r.Status != 200 {
		t.Fatalf("%d", r.Status)
	}

	if r := e.do("GET", "/me", as.Secret, nil); r.Status != 200 {
		t.Fatalf("Alice's session must be untouched: %d", r.Status)
	}

	if got := e.sessions(t, bs.Secret); len(got) != 1 || got[0].Id != bs.Token.Id {
		t.Fatalf("Bob sees only his own: %+v", got)
	}
}

func TestSessionUserAgentIsBounded(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	s := e.signIn(t, u, strings.Repeat("x", 5000), "198.51.100.1")

	got := e.sessions(t, s.Secret)
	if len(got) != 1 || len(got[0].UserAgent) != 200 {
		t.Fatalf("the stored user agent must be cut to 200 bytes: %d", len(got[0].UserAgent))
	}
}

func TestSessionsCanBeCreatedWithATokenRequestButMustExpire(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	problem(t, e.do("POST", "/tokens", u.Token, map[string]any{"name": "console", "scopes": []string{"db:read"}, "kind": "session"}), 422, "invalid-request")

	r := e.do("POST", "/tokens", u.Token, map[string]any{"name": "console", "scopes": []string{"db:read"}, "kind": "session", "expires_in_days": 30}, "User-Agent", "Console")
	if r.Status != 201 {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	var made gen.TokenCreated
	r.decode(t, &made)

	found := false
	for _, s := range e.sessions(t, u.Token) {
		found = found || (s.Id == made.Token.Id && s.UserAgent == "Console")
	}

	if !found {
		t.Fatal("the new session is not in the list")
	}
}

func TestATokenLimitedToDatabasesHasNoSessions(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	mine, _ := e.createDB(u.Token, "mine")
	r := e.do("POST", "/tokens", u.Token, map[string]any{"name": "lim", "scopes": []string{"db:read"}, "database_ids": []string{mine}})
	var lim gen.TokenCreated
	r.decode(t, &lim)
	problem(t, e.do("GET", "/sessions", lim.Secret, nil), 403, "forbidden")
	problem(t, e.do("POST", "/sessions/revoke-others", lim.Secret, nil), 403, "forbidden")
}

package handler_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/ids"
)

const ciAudience = "https://marquire.example.com"

// github stands for GitHub as the signer of identity tokens.
type github struct {
	key *rsa.PrivateKey
	url string
}

func newGitHub(t *testing.T) *github {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k1", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	}))
	t.Cleanup(srv.Close)

	return &github{key, srv.URL}
}

// token signs the claims of a workflow of octo/docs, with any of them replaced.
func (g *github) token(t *testing.T, e *env, change map[string]any) string {
	claims := map[string]any{"iss": g.url, "aud": ciAudience, "exp": e.now().Add(5 * time.Minute).Unix(), "nbf": e.now().Add(-time.Minute).Unix(),
		"repository": "octo/docs", "repository_id": "42", "ref": "refs/pull/7/merge", "run_id": "1"}
	for k, v := range change {
		claims[k] = v
	}
	part := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}

		return base64.RawURLEncoding.EncodeToString(b)
	}
	signed := part(map[string]string{"alg": "RS256", "kid": "k1"}) + "." + part(claims)
	sum := sha256.Sum256([]byte(signed))

	sig, err := rsa.SignPKCS1v15(rand.Reader, g.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}

	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func ciEnv(t *testing.T) (*env, *github) {
	g := newGitHub(t)

	return newEnv(t, func(c *handler.Config) { c.PublicURL, c.GitHubActionsIssuer = ciAudience, g.url }), g
}

func TestAWorkflowExchangesItsIdentityForALimitedToken(t *testing.T) {
	e, g := ciEnv(t)
	u := e.verifiedUser("a@example.com")
	src, br := cowPair(t, e, u)

	made := e.do("POST", "/ci-trusts", u.Token, map[string]any{"repository": "Octo/Docs", "scopes": []string{"db:read", "db:write"}, "database_ids": []string{string(src.ID)}})
	if made.Status != 201 {
		t.Fatalf("make: %d %s", made.Status, made.Body)
	}
	var trust gen.CiTrust
	made.decode(t, &trust)

	exchange := func(trustID, idToken string) resp {
		return e.do("POST", "/auth/github-actions", "", map[string]any{"trust_id": trustID, "id_token": idToken})
	}

	for name, token := range map[string]string{
		"another audience":   g.token(t, e, map[string]any{"aud": "https://elsewhere.example.com"}),
		"another issuer":     g.token(t, e, map[string]any{"iss": "https://elsewhere.example.com"}),
		"another repository": g.token(t, e, map[string]any{"repository": "evil/docs"}),
		"expired":            g.token(t, e, map[string]any{"exp": e.now().Add(-time.Hour).Unix()}),
		"another's key":      newGitHub(t).token(t, e, map[string]any{"iss": g.url}),
		"unsigned":           base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + ".e30.",
	} {
		if r := exchange(trust.Id, token); r.Status != 403 {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	problem(t, exchange(ids.New(), g.token(t, e, nil)), 403, "forbidden")

	r := exchange(trust.Id, g.token(t, e, nil))
	if r.Status != 201 {
		t.Fatalf("exchange: %d %s", r.Status, r.Body)
	}
	var got struct {
		Secret string `json:"secret"`
	}
	r.decode(t, &got)

	// It reaches the database and its branches, and cannot make anything that outlives it.
	for _, id := range []ids.DatabaseID{src.ID, br.ID} {
		if r := e.do("GET", "/databases/"+string(id), got.Secret, nil); r.Status != 200 {
			t.Fatalf("read: %d %s", r.Status, r.Body)
		}
	}
	problem(t, e.do("POST", "/tokens", got.Secret, map[string]any{"name": "x", "scopes": []string{"db:read"}}), 403, "forbidden")
	problem(t, e.do("POST", "/ci-trusts", got.Secret, map[string]any{"repository": "a/b", "scopes": []string{"db:read"}, "database_ids": []string{string(src.ID)}}), 403, "forbidden")

	var listed gen.TokenList
	e.do("GET", "/tokens", u.Token, nil).decode(t, &listed)

	for _, x := range listed.Items {
		if x.Name == "GitHub Actions Octo/Docs" {
			t.Fatal("a CI token is listed among the API tokens")
		}
	}

	// A repository that later takes the name is another one.
	problem(t, exchange(trust.Id, g.token(t, e, map[string]any{"repository_id": "43"})), 403, "forbidden")

	if r := e.do("DELETE", "/ci-trusts/"+trust.Id, u.Token, nil); r.Status != 204 {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("GET", "/databases/"+string(src.ID), got.Secret, nil), 401, "unauthorized")
	problem(t, exchange(trust.Id, g.token(t, e, nil)), 403, "forbidden")
}

func TestACITrustIsNarrowedAndBounded(t *testing.T) {
	e, g := ciEnv(t)
	u := e.verifiedUser("a@example.com")
	src, _ := cowPair(t, e, u)
	body := map[string]any{"repository": "octo/docs", "ref": "refs/heads/main", "environment": "prod", "scopes": []string{"db:read"}, "database_ids": []string{string(src.ID)}}

	with := func(k string, v any) map[string]any {
		out := map[string]any{}
		for k, v := range body {
			out[k] = v
		}
		out[k] = v

		return out
	}
	problem(t, e.do("POST", "/ci-trusts", u.Token, with("scopes", []string{"org:admin"})), 422, "invalid-request")

	for name, b := range map[string]map[string]any{"no database": with("database_ids", []string{}), "no owner": with("repository", "docs")} {
		if r := e.do("POST", "/ci-trusts", u.Token, b); r.Status != 400 {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}

	var trust gen.CiTrust
	e.do("POST", "/ci-trusts", u.Token, body).decode(t, &trust)

	exchange := func(change map[string]any) int {
		return e.do("POST", "/auth/github-actions", "", map[string]any{"trust_id": trust.Id, "id_token": g.token(t, e, change)}).Status
	}

	if s := exchange(map[string]any{"environment": "prod"}); s != 403 {
		t.Fatalf("a pull request's ref: %d", s)
	}

	if s := exchange(map[string]any{"ref": "refs/heads/main"}); s != 403 {
		t.Fatalf("no environment: %d", s)
	}

	if s := exchange(map[string]any{"ref": "refs/heads/main", "environment": "prod"}); s != 201 {
		t.Fatalf("both: %d", s)
	}

	// Another organization's member sees nothing of it.
	other := e.verifiedUser("b@example.com")
	problem(t, e.do("DELETE", "/ci-trusts/"+trust.Id, other.Token, nil), 404, "not-found")

	// Changing the password locks everyone out, and ends the trust with it.
	r := e.do("POST", "/me/password", u.Token, map[string]any{"current_password": testPassword, "new_password": testPassword + "-new"})
	if r.Status >= 300 {
		t.Fatalf("change password: %d %s", r.Status, r.Body)
	}

	if s := exchange(map[string]any{"ref": "refs/heads/main", "environment": "prod"}); s != 403 {
		t.Fatalf("after a password change: %d", s)
	}
}

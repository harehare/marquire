package app_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/browserauth"
)

type oauthRig struct {
	t    *testing.T
	base string
}

// do sends one request without following redirects.
func (r oauthRig) do(method, path, bearer, contentType, body string) (*http.Response, map[string]any) {
	r.t.Helper()
	req, _ := http.NewRequest(method, r.base+path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	if len(m) == 0 {
		m["text"] = string(b)
	}

	return res, m
}

func (r oauthRig) json(method, path, bearer string, body any) (int, map[string]any) {
	r.t.Helper()
	b, _ := json.Marshal(body)
	if body == nil {
		b = nil
	}
	res, m := r.do(method, path, bearer, "application/json", string(b))

	return res.StatusCode, m
}

func (r oauthRig) token(form url.Values) (int, map[string]any) {
	r.t.Helper()
	res, m := r.do("POST", "/oauth/token", "", "application/x-www-form-urlencoded", form.Encode())

	return res.StatusCode, m
}

func (r oauthRig) mcp(query, bearer, call string) (*http.Response, map[string]any) {
	r.t.Helper()
	return r.do("POST", "/mcp"+query, bearer, "application/json", call)
}

// The whole of what an MCP client does to sign in, and what must not work.
func TestMCPSignInWithOAuth(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + t.TempDir(), PublicURL: base})
	defer a.Close()
	srv.Config.Handler = a.Handler
	srv.Start()
	defer srv.Close()

	apiToken := signupVerified(t, a, dir)
	r := oauthRig{t, base}
	code, login := r.json("POST", "/v1/login", "", map[string]string{"email": "a@example.com", "password": "a long enough pass"})
	if code != 200 && code != 201 {
		t.Fatalf("login: %d %v", code, login)
	}
	session := login["token"].(map[string]any)["secret"].(string)

	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	const databases = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_databases"}}`

	// 1. A refused request says where to sign in.
	res, _ := r.mcp("", "", list)
	challenge := res.Header.Get("WWW-Authenticate")
	if res.StatusCode != 401 || !strings.Contains(challenge, `resource_metadata="`+base+`/.well-known/oauth-protected-resource/mcp"`) || !strings.Contains(challenge, `scope="db:read"`) {
		t.Fatalf("challenge: %d %s", res.StatusCode, challenge)
	}

	if _, m := r.json("GET", "/.well-known/oauth-protected-resource/mcp", "", nil); m["resource"] != base+"/mcp" {
		t.Fatalf("resource metadata: %v", m)
	}

	if _, m := r.json("GET", "/.well-known/oauth-authorization-server", "", nil); m["issuer"] != base || m["registration_endpoint"] != base+"/oauth/register" {
		t.Fatalf("server metadata: %v", m)
	}

	// 2. The application registers and sends the browser to ask.
	const redirect = "http://127.0.0.1:7777/callback"
	if code, m := r.json("POST", "/oauth/register", "", map[string]any{"client_name": "bad", "redirect_uris": []string{"http://evil.example/cb"}}); code != 400 {
		t.Fatalf("a plain http redirect was registered: %d %v", code, m)
	}
	code, reg := r.json("POST", "/oauth/register", "", map[string]any{"client_name": "Test‮ client", "redirect_uris": []string{redirect}})
	if code != 201 || reg["client_name"] != "Test client" {
		t.Fatalf("register: %d %v", code, reg)
	}
	clientID := reg["client_id"].(string)

	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	ask := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/callback"}, "state": {"xyz"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "scope": {"db:read"}, "resource": {base + "/mcp"}}

	for name, change := range map[string][2]string{
		"unknown client": {"client_id", "nobody"},
		"other redirect": {"redirect_uri", "https://evil.example/cb"},
		"other path":     {"redirect_uri", "http://127.0.0.1:9999/other"},
	} {
		bad := url.Values{}
		for k, v := range ask {
			bad[k] = v
		}
		bad.Set(change[0], change[1])

		if res, _ := r.do("GET", "/oauth/authorize?"+bad.Encode(), "", "", ""); res.StatusCode != 400 || res.Header.Get("Location") != "" {
			t.Fatalf("%s: %d %s", name, res.StatusCode, res.Header.Get("Location"))
		}
	}

	res, m := r.do("GET", "/oauth/authorize?"+ask.Encode(), "", "", "")
	loc, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != 302 || loc.Path != "/authorize" {
		t.Fatalf("authorize: %d %v %s", res.StatusCode, m, loc)
	}
	sealed := loc.Query().Get("request")

	// 3. A signed-in person decides. An API token cannot.
	if code, _ := r.json("POST", "/v1/authorization-requests/decision", apiToken, map[string]any{"request": sealed, "approve": true}); code != 403 {
		t.Fatalf("an API token approved: %d", code)
	}

	code, info := r.json("GET", "/v1/authorization-requests?request="+url.QueryEscape(sealed), session, nil)
	if code != 200 || info["client_name"] != "Test client" || info["loopback"] != true || info["write_requested"] != false || info["client_domain"] != nil {
		t.Fatalf("request: %d %v", code, info)
	}

	// In the console, some time after signing in, allowing it needs a confirmation; refusing it does not.
	sid := login["token"].(map[string]any)["token"].(map[string]any)["id"].(string)
	if err := a.Store.ConfirmSession(t.Context(), sid, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	for approve, want := range map[bool]int{true: 403, false: 200} {
		b, _ := json.Marshal(map[string]any{"request": sealed, "approve": approve})
		req, _ := http.NewRequest("POST", base+"/v1/authorization-requests/decision", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(browserauth.Header, sid)
		req.AddCookie(&http.Cookie{Name: "marquire_session_" + sid, Value: session})

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()

		if res.StatusCode != want {
			t.Fatalf("approve %v from the console: %d, want %d", approve, res.StatusCode, want)
		}
	}

	// Writing was not asked for, so it cannot be granted.
	code, decided := r.json("POST", "/v1/authorization-requests/decision", session, map[string]any{"request": sealed, "approve": true, "write": true})
	if code != 200 {
		t.Fatalf("decision: %d %v", code, decided)
	}
	mails, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	told := false
	for _, f := range mails {
		b, _ := os.ReadFile(f)
		told = told || (strings.Contains(string(b), "An application was connected") && strings.Contains(string(b), `"Test client"`) && strings.Contains(string(b), "not verified") && strings.Contains(string(b), "to read documents"))
	}

	if !told {
		t.Error("the owner was not told of the connection")
	}
	back, _ := url.Parse(decided["redirect_to"].(string))
	if back.Port() != "9999" || back.Query().Get("state") != "xyz" || back.Query().Get("iss") != base {
		t.Fatalf("redirect: %s", back)
	}

	// 4. The code is traded once, with the right verifier.
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {back.Query().Get("code")},
		"redirect_uri": {"http://127.0.0.1:9999/callback"}, "code_verifier": {strings.Repeat("w", 50)}}
	if code, m := r.token(form); code != 400 || m["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", code, m)
	}
	form.Set("code_verifier", verifier)
	code, tokens := r.token(form)
	if code != 200 || tokens["scope"] != "db:read" || tokens["expires_in"] != float64(3600) {
		t.Fatalf("token: %d %v", code, tokens)
	}
	access, refresh := tokens["access_token"].(string), tokens["refresh_token"].(string)

	// 5. The token works at /mcp and nowhere else.
	if res, m := r.mcp("", access, databases); res.StatusCode != 200 || m["error"] != nil {
		t.Fatalf("mcp: %d %v", res.StatusCode, m)
	}

	// The query path is the gateway's, which authenticates the same way.
	const db = "/v1/databases/00000000-0000-7000-8000-000000000000"
	for _, c := range [][2]string{{"GET", "/v1/me"}, {"GET", "/v1/databases"}, {"POST", db + "/sql"}, {"GET", "/v1/grants"}} {
		if res, m := r.do(c[0], c[1], access, "application/json", `{"query":"SELECT 1"}`); res.StatusCode != 401 {
			t.Fatalf("%v took an OAuth token: %d %v", c, res.StatusCode, m)
		}
	}

	// 6. Refreshing rotates; an old refresh token ends the grant.
	again := url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {refresh}}
	code, next := r.token(again)
	if code != 200 || next["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", code, next)
	}
	code, grants := r.json("GET", "/v1/grants", session, nil)
	if items := grants["items"].([]any); code != 200 || len(items) != 1 {
		t.Fatalf("grants: %d %v", code, grants)
	}

	if code, m := r.token(again); code != 400 {
		t.Fatalf("a used refresh token worked: %d %v", code, m)
	}

	if res, _ := r.mcp("", next["access_token"].(string), list); res.StatusCode != 401 {
		t.Fatalf("still alive after reuse: %d", res.StatusCode)
	}
	again.Set("refresh_token", next["refresh_token"].(string))
	if code, m := r.token(again); code != 400 {
		t.Fatalf("still refreshable after reuse: %d %v", code, m)
	}

	// 7. A new grant with writing, ended by its owner.
	ask.Set("scope", "db:read db:write")
	res, _ = r.do("GET", "/oauth/authorize?"+ask.Encode(), "", "", "")
	loc, _ = url.Parse(res.Header.Get("Location"))
	_, decided = r.json("POST", "/v1/authorization-requests/decision", session, map[string]any{"request": loc.Query().Get("request"), "approve": true, "write": true})
	back, _ = url.Parse(decided["redirect_to"].(string))
	form.Set("code", back.Query().Get("code"))
	code, tokens = r.token(form)
	if code != 200 || tokens["scope"] != "db:read db:write" {
		t.Fatalf("write grant: %d %v", code, tokens)
	}
	_, grants = r.json("GET", "/v1/grants", session, nil)
	id := grants["items"].([]any)[0].(map[string]any)["id"].(string)

	if code, m := r.json("DELETE", "/v1/grants/"+id, session, nil); code != 204 {
		t.Fatalf("revoke: %d %v", code, m)
	}

	if res, _ := r.mcp("", tokens["access_token"].(string), list); res.StatusCode != 401 {
		t.Fatalf("revoked, still working: %d", res.StatusCode)
	}

	// 8. Refusing sends the application an error, and API tokens still work.
	_, decided = r.json("POST", "/v1/authorization-requests/decision", session, map[string]any{"request": loc.Query().Get("request"), "approve": false})
	if !strings.Contains(decided["redirect_to"].(string), "error=access_denied") {
		t.Fatalf("refusal: %v", decided)
	}

	if res, _ := r.mcp("", apiToken, list); res.StatusCode != 200 {
		t.Fatalf("API token: %d", res.StatusCode)
	}
}

package app_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store/sqlstore"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/auditlog"
	"github.com/harehare/marquire/internal/store"
)

func call(t *testing.T, h http.Handler, method, path, token string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader

	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "/v1"+path, rd)
	req.Header.Set("Content-Type", "application/json")

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec.Code, rec.Body.Bytes()
}

// onPostgres gives a data directory a PostgreSQL schema of its own, when MARQUIRE_TEST_APP_PG_URL
// names a server: the whole suite then runs on it instead of SQLite. Opening the same directory
// again, after a restart or as another part of the service, finds the same schema.
func onPostgres(t *testing.T, s app.Settings) app.Settings {
	t.Helper()
	base := os.Getenv("MARQUIRE_TEST_APP_PG_URL")

	if base == "" || s.DBURL != "" {
		return s
	}
	schema := fmt.Sprintf("app_%x", sha256.Sum256([]byte(s.DataDir)))[:40]

	admin, err := sqlstore.Open(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	if err := admin.Exec(context.Background(), "CREATE SCHEMA IF NOT EXISTS "+schema); err != nil {
		t.Fatal(err)
	}

	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	s.DBURL = base + sep + "search_path=" + schema

	return s
}

func open(t *testing.T, s app.Settings) *app.App {
	t.Helper()
	s = onPostgres(t, s)

	a, err := app.Open(context.Background(), s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	return a
}

// With no configuration at all, one data directory is enough: SQLite, a file mailbox and a
// generated secret. After a restart the same tokens still work.
func TestZeroConfigSurvivesRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, app.Settings{DataDir: dir})

	code, body := call(t, a.Handler, "POST", "/signup", "", map[string]string{"email": "a@example.com", "password": "a long enough pass"})
	if code != 201 {
		t.Fatalf("signup: %d %s", code, body)
	}
	var res struct{ Token struct{ Secret string } }
	_ = json.Unmarshal(body, &res)

	// The verification mail is a file; its token confirms the address.
	files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	if len(files) != 1 {
		t.Fatalf("mailbox files = %v", files)
	}
	mailText, _ := os.ReadFile(files[0])

	tok := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindSubmatch(mailText)
	if tok == nil {
		t.Fatalf("no token in mail: %s", mailText)
	}

	if code, b := call(t, a.Handler, "POST", "/verify-email", "", map[string]string{"token": string(tok[1])}); code != 204 {
		t.Fatalf("verify: %d %s", code, b)
	}
	a.Close()

	for _, f := range []string{"marquire.db", "pepper"} {
		if f == "marquire.db" && os.Getenv("MARQUIRE_TEST_APP_PG_URL") != "" {
			continue
		}

		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}

	if info, _ := os.Stat(filepath.Join(dir, "pepper")); info.Mode().Perm() != 0o600 {
		t.Errorf("pepper mode = %v", info.Mode().Perm())
	}

	b := open(t, app.Settings{DataDir: dir})
	defer b.Close()

	if code, body := call(t, b.Handler, "GET", "/me", res.Token.Secret, nil); code != 200 {
		t.Fatalf("token after restart: %d %s", code, body)
	}

	if code, body := call(t, b.Handler, "POST", "/databases", res.Token.Secret, map[string]string{"name": "docs"}); code != 400 {
		// No Idempotency-Key header: proves the request reached validation as a verified user.
		t.Fatalf("create without key: %d %s", code, body)
	}
}

func TestMailProviderIsChosenByURL(t *testing.T) {
	dir := t.TempDir()

	a := open(t, app.Settings{DataDir: dir, MailURL: "discard:"})
	defer a.Close()

	if code, body := call(t, a.Handler, "POST", "/signup", "", map[string]string{"email": "a@example.com", "password": "a long enough pass"}); code != 201 {
		t.Fatalf("signup: %d %s", code, body)
	}

	if files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*")); len(files) != 0 {
		t.Fatalf("discard provider wrote files: %v", files)
	}

	if _, err := app.Open(context.Background(), app.Settings{DataDir: dir, MailURL: "pigeon://coop"}, slog.Default()); err == nil {
		t.Fatal("unknown mail scheme accepted")
	}

	if _, err := app.Open(context.Background(), app.Settings{DataDir: dir, DBURL: "mongodb://x"}, slog.Default()); err == nil {
		t.Fatal("unknown database scheme accepted")
	}
}

// signupVerified registers a user, reads the verification mail from the file mailbox and
// confirms it, returning the API token.
func signupVerified(t *testing.T, a *app.App, dir string) string {
	t.Helper()

	code, body := call(t, a.Handler, "POST", "/signup", "", map[string]string{"email": "a@example.com", "password": "a long enough pass"})
	if code != 201 {
		t.Fatalf("signup: %d %s", code, body)
	}
	var res struct{ Token struct{ Secret string } }
	_ = json.Unmarshal(body, &res)
	files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	mailText, _ := os.ReadFile(files[0])

	tok := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindSubmatch(mailText)
	if code, b := call(t, a.Handler, "POST", "/verify-email", "", map[string]string{"token": string(tok[1])}); code != 204 {
		t.Fatalf("verify: %d %s", code, b)
	}

	return res.Token.Secret
}

func callKey(t *testing.T, a *app.App, method, path, token, key string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader

	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "/v1"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}

	if method == "DELETE" || method == "PATCH" {
		if code, m := callKey(t, a, "GET", path, token, "", nil); code == 200 {
			req.Header.Set("If-Match", fmt.Sprint(m["etag"]))
		}
	}
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, req)
	var m map[string]any

	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	if m == nil {
		m = map[string]any{}
	}

	if et := rec.Header().Get("ETag"); et != "" {
		m["etag"] = et
	}

	return rec.Code, m
}

func waitOp(t *testing.T, a *app.App, token string, op map[string]any) map[string]any {
	t.Helper()

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, m := callKey(t, a, "GET", "/operations/"+fmt.Sprint(op["id"]), token, "", nil)
		if s := fmt.Sprint(m["state"]); s == "succeeded" || s == "failed" {
			return m
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("operation %v did not finish", op["id"])

	return nil
}

// The whole loop in one process: the API records the request, a worker provisions it, the
// database turns active, and deleting it frees the name.
func TestDatabaseLifecycleEndToEnd(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, DeleteGrace: "0", ProvisionerURL: "fake:" + filepath.Join(dir, "plane")})
	defer a.Close()
	tok := signupVerified(t, a, dir)

	// Without workers, nothing moves: the request is only recorded.
	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}

	dbPath := fmt.Sprint(op["resource"])
	if _, m := callKey(t, a, "GET", "/"+dbPath, tok, "", nil); m["state"] != "creating" {
		t.Fatalf("before workers: %v", m["state"])
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() { a.RunJobs(ctx); close(done) }()

	defer func() { cancel(); <-done }()

	got := waitOp(t, a, tok, op)
	if got["state"] != "succeeded" || got["progress"].(float64) != 1 {
		t.Fatalf("create operation: %v", got)
	}

	if _, m := callKey(t, a, "GET", "/"+dbPath, tok, "", nil); m["state"] != "active" {
		t.Fatalf("after create: %v", m["state"])
	}

	if _, err := os.Stat(filepath.Join(dir, "plane", filepath.Base(dbPath), "spec.json")); err != nil {
		t.Fatalf("nothing provisioned: %v", err)
	}

	code, del := callKey(t, a, "DELETE", "/"+dbPath, tok, "k-delete-0001", nil)
	if code != 202 {
		t.Fatalf("delete: %d %v", code, del)
	}

	if got := waitOp(t, a, tok, del); got["state"] != "succeeded" {
		t.Fatalf("delete operation: %v", got)
	}

	if code, _ := callKey(t, a, "GET", "/"+dbPath, tok, "", nil); code != 404 {
		t.Fatalf("deleted database: %d", code)
	}

	if _, err := os.Stat(filepath.Join(dir, "plane", filepath.Base(dbPath))); !os.IsNotExist(err) {
		t.Fatalf("data left behind: %v", err)
	}

	code, again := callKey(t, a, "POST", "/databases", tok, "k-create-0002", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("name not reusable: %d %v", code, again)
	}
}

func mqdbBin(t *testing.T) string {
	t.Helper()

	bin := os.Getenv("MARQUIRE_MQDB_BIN")
	if bin == "" {
		bin, _ = exec.LookPath("mq-db")
	}

	if bin == "" {
		t.Skip("mq-db is not installed; set MARQUIRE_MQDB_BIN to run this test against the real thing")
	}

	return bin
}

func query(t *testing.T, srv string, token, path, body string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("POST", srv+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)

	return res.StatusCode, string(b), res.Header
}

// The real thing end to end, in one process: API -> job -> agent -> real `mq-db serve`, then a
// query through the gateway, scale to zero, a cold start, and deletion.
func TestRealMqdbThroughTheGateway(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, DeleteGrace: "0", ProvisionerURL: "agent:", MqdbBin: bin, IdleAfter: 600 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}

	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("create operation: %v", got)
	}
	dbID := filepath.Base(fmt.Sprint(op["resource"]))
	q := `{"query":"SELECT count(*) AS n FROM documents"}`

	// Through the gateway, with the user's token; the instance key is never shown to the client.
	code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+dbID+"/sql", q)
	if code != 200 || !strings.Contains(body, `"n":0`) { // a new database is empty
		t.Fatalf("query: %d %s", code, body)
	}

	if code, _, _ := query(t, srv.URL, "", "/v1/databases/"+dbID+"/sql", q); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	// Query results must not reveal where the host keeps the data.
	if _, body, _ := query(t, srv.URL, tok, "/v1/databases/"+dbID+"/sql", `{"query":"SELECT path FROM documents"}`); strings.Contains(body, dir) || strings.Contains(body, "/agent/") {
		t.Fatalf("path in results: %s", body)
	}
	// The instance itself is not reachable without its key, and the key is not the user's token.
	in, err := a.Store.GetInstance(context.Background(), ids.DatabaseID(dbID))
	if err != nil {
		t.Fatal(err)
	}

	if code, _, _ := query(t, "http://"+in.Addr, tok, "/sql", q); code != 401 {
		t.Fatalf("the user's token must not open the instance: %d", code)
	}

	// Idle: scaled to zero, the process is gone, the data stays.
	deadline := time.Now().Add(15 * time.Second)

	for {
		got, _ := a.Store.GetInstance(context.Background(), ids.DatabaseID(dbID))
		if got.Phase == "stopped" {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("never scaled to zero: %+v", got)
		}
		time.Sleep(50 * time.Millisecond)
	}

	if c, err := net.DialTimeout("tcp", in.Addr, 300*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("process still listening after scale to zero")
	}
	// The next query wakes it (cold start) and still works.
	code, body, hdr := query(t, srv.URL, tok, "/v1/databases/"+dbID+"/sql", q)
	if code != 200 || hdr.Get("X-Marquire-Cold-Start") != "true" || !strings.Contains(body, `"n":0`) {
		t.Fatalf("cold start: %d %v %s", code, hdr, body)
	}

	// Another tenant cannot see it.
	if code, _, _ := query(t, srv.URL, otherTenant(t, a, dir), "/v1/databases/"+dbID+"/sql", q); code != 404 {
		t.Fatalf("other tenant: %d", code)
	}

	// Everything above is metered: queries that reached the database count, the 401 and the
	// other tenant's 404 do not.
	if err := a.FlushUsage(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, rep := callKey(t, a, "GET", "/usage", tok, "", nil)

	tot := rep["totals"].(map[string]any)
	if tot["queries"].(float64) != 3 || tot["errors"].(float64) != 0 || tot["bytes_out"].(float64) <= 0 {
		t.Fatalf("usage: %v (want the 3 queries that reached the database)", rep)
	}

	code, del := callKey(t, a, "DELETE", "/databases/"+dbID, tok, "k-delete-0001", nil)
	if code != 202 {
		t.Fatalf("delete: %d %v", code, del)
	}

	if got := waitOp(t, a, tok, del); got["state"] != "succeeded" {
		t.Fatalf("delete operation: %v", got)
	}

	if _, err := a.Store.GetInstance(context.Background(), ids.DatabaseID(dbID)); err == nil {
		t.Fatal("instance row left behind")
	}

	if _, err := os.Stat(filepath.Join(dir, "agent", dbID)); !os.IsNotExist(err) {
		t.Fatalf("data left behind: %v", err)
	}

	if code, _, _ := query(t, srv.URL, tok, "/v1/databases/"+dbID+"/sql", q); code != 404 {
		t.Fatalf("deleted database: %d", code)
	}
}

// A deleted database is kept on its host, and comes back with its documents.
func TestRealMqdbUndelete(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}

	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("create operation: %v", got)
	}
	base := "/v1/databases/" + filepath.Base(fmt.Sprint(op["resource"]))
	count := `{"query":"SELECT count(*) AS n FROM documents"}`

	req, _ := http.NewRequest("PUT", srv.URL+base+"/documents", strings.NewReader(`{"path":"a.md","content":"# A"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	if res.StatusCode != 200 {
		t.Fatalf("put: %d", res.StatusCode)
	}

	code, del := callKey(t, a, "DELETE", strings.TrimPrefix(base, "/v1"), tok, "k-delete-0001", nil)
	if code != 202 {
		t.Fatalf("delete: %d %v", code, del)
	}

	if got := waitOp(t, a, tok, del); got["state"] != "succeeded" {
		t.Fatalf("delete operation: %v", got)
	}

	if code, _, _ := query(t, srv.URL, tok, base+"/sql", count); code != 404 {
		t.Fatalf("a deleted database answered: %d", code)
	}

	if code, got := callKey(t, a, "POST", strings.TrimPrefix(base, "/v1")+"/undelete", tok, "", map[string]string{}); code != 200 {
		t.Fatalf("undelete: %d %v", code, got)
	}

	eventually(t, "the documents are back", func() bool {
		code, body, _ := query(t, srv.URL, tok, base+"/sql", count)
		return code == 200 && strings.Contains(body, `"n":1`)
	})
}

// Statements with parameters run as one transaction, or not at all.
func TestRealMqdbTransaction(t *testing.T) {
	bin := mqdbBin(t)
	if v, err := app.MqdbVersion(bin); err != nil || strings.HasPrefix(v, "0.4.") {
		t.Skipf("mq-db %s has no transactions", v)
	}
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}

	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("create operation: %v", got)
	}
	base := "/v1/databases/" + filepath.Base(fmt.Sprint(op["resource"]))
	run := func(path, body string) (int, string) {
		t.Helper()
		code, out, _ := query(t, srv.URL, tok, base+path, body)

		return code, out
	}

	if code, out := run("/sql/transaction", `{"statements":["CREATE TABLE t (x TEXT)",{"query":"INSERT INTO t VALUES ($1)","params":["it's"]}]}`); code != 200 {
		t.Fatalf("transaction: %d %s", code, out)
	}

	if code, out := run("/sql/transaction", `{"statements":["INSERT INTO t VALUES ('b')","INSERT INTO missing VALUES (1)"]}`); code == 200 {
		t.Fatalf("a failing transaction: %d %s", code, out)
	}

	if code, out := run("/sql", `{"query":"SELECT count(*) AS n FROM t WHERE x = $1","params":["it's"]}`); code != 200 || !strings.Contains(out, `"n":1`) {
		t.Fatalf("query with a parameter: %d %s", code, out)
	}

	if code, out := run("/sql", `{"query":"SELECT count(*) AS n FROM t"}`); code != 200 || !strings.Contains(out, `"n":1`) {
		t.Fatalf("the failed transaction left something behind: %d %s", code, out)
	}
}

func otherTenant(t *testing.T, a *app.App, dir string) string {
	t.Helper()

	code, body := call(t, a.Handler, "POST", "/signup", "", map[string]string{"email": "b@example.com", "password": "a long enough pass"})
	if code != 201 {
		t.Fatalf("signup b: %d %s", code, body)
	}
	var res struct{ Token struct{ Secret string } }
	_ = json.Unmarshal(body, &res)

	return res.Token.Secret
}

func scrapeMetrics(t *testing.T, srv, token string) string {
	t.Helper()
	req, _ := http.NewRequest("GET", srv+"/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+token)

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		t.Fatalf("metrics: %d %s", res.StatusCode, b)
	}

	return string(b)
}

// Everything a person sees in operations: the audit log fills as users act, the metrics
// describe what happened (without ids), and /metrics is not public.
func TestObservabilityEndToEnd(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + filepath.Join(dir, "plane")})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() { a.RunJobs(ctx); close(done) }()

	defer func() { cancel(); <-done }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}
	waitOp(t, a, tok, op)
	call(t, a.Handler, "POST", "/login", "", map[string]string{"email": "a@example.com", "password": "wrong wrong wrong"})

	// /metrics needs the token from the data directory.
	if res, _ := http.Get(srv.URL + "/metrics"); res.StatusCode != 401 {
		t.Fatalf("anonymous /metrics: %d", res.StatusCode)
	}
	mt, _ := os.ReadFile(filepath.Join(dir, "metrics-token"))

	body := scrapeMetrics(t, srv.URL, string(mt))
	for _, want := range []string{
		`marquire_http_requests_total{`, `route="/databases"`, `status_class="2xx"`,
		`marquire_operations_finished_total{`, `result="succeeded"`, `type="create_database"`,
		`marquire_operation_duration_seconds_bucket{`, `marquire_audit_events_total{`, `marquire_operations{state="succeeded"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}

	if strings.Contains(body, "a@example.com") || strings.Contains(body, tok) {
		t.Fatal("metrics contain a secret or personal data")
	}

	// The audit log recorded who did what, and verifies.
	st := a.Store

	events, err := st.ListAudit(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}

	var actions []string
	for _, e := range events {
		actions = append(actions, string(e.Action))
		if strings.Contains(e.Detail+e.Target, tok) || strings.Contains(e.Detail+e.Target, "a@example.com") {
			t.Fatalf("audit entry holds a secret or an address: %+v", e)
		}
	}

	got := strings.Join(actions, " ")
	for _, want := range []string{"user.signup", "token.create", "user.email_verify", "database.create", "auth.login_failed"} {
		if !strings.Contains(got, want) {
			t.Errorf("audit log lacks %q: %s", want, got)
		}
	}

	if _, err := auditlog.Verify(context.Background(), st, ""); err != nil {
		t.Fatalf("audit log does not verify: %v", err)
	}
}

// One trace from the HTTP request through the job to the agent's work: the operation stored the
// request's trace context, and the job ran under it.
func TestTraceContextIsStoredWithTheOperation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + filepath.Join(dir, "plane")})
	defer a.Close()
	tok := signupVerified(t, a, dir)

	req := httptest.NewRequest("POST", "/v1/databases", strings.NewReader(`{"name":"docs"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "k-trace-0001")
	req.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, req)

	if rec.Code != 202 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var op struct{ ID string }
	_ = json.Unmarshal(rec.Body.Bytes(), &op)

	ops, _, err := a.Store.ListOperations(context.Background(), ids.OrgID(orgOf(t, a, tok)), "", store.Page{Size: 10})
	if err != nil || len(ops) != 1 {
		t.Fatalf("%v %v", ops, err)
	}

	if !strings.HasPrefix(ops[0].Traceparent, "00-0af7651916cd43dd8448eb211c80319c-") || strings.Contains(ops[0].Traceparent, "b7ad6b7169203331") {
		t.Fatalf("operation's trace context = %q: it must continue the caller's trace with a new span", ops[0].Traceparent)
	}
}

func orgOf(t *testing.T, a *app.App, tok string) string {
	t.Helper()
	_, m := callKey(t, a, "GET", "/me", tok, "", nil)

	return fmt.Sprint(m["org"].(map[string]any)["id"])
}

// A backup is taken, the database is restored from it as a new one, and the backup can be
// removed afterwards (with its artifact), all through the API and the real job workers.
func TestBackupAndRestoreEndToEnd(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	plane := filepath.Join(dir, "plane")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + plane})
	defer a.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() { a.RunJobs(ctx); close(done) }()

	defer func() { cancel(); <-done }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}
	waitOp(t, a, tok, op)
	srcID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")

	code, op = callKey(t, a, "POST", "/databases/"+srcID+"/backups", tok, "k-backup-0001", nil)
	if code != 202 {
		t.Fatalf("backup: %d %v", code, op)
	}
	waitOp(t, a, tok, op)
	_, list := callKey(t, a, "GET", "/databases/"+srcID+"/backups", tok, "", nil)
	items := list["items"].([]any)

	bk := items[0].(map[string]any)
	if len(items) != 1 || bk["state"] != "available" {
		t.Fatalf("backups: %v", list)
	}
	bid := fmt.Sprint(bk["id"])

	code, op = callKey(t, a, "POST", "/databases/"+srcID+"/restore", tok, "k-restore-0001", map[string]string{"backup_id": bid, "name": "docs-copy"})
	if code != 202 {
		t.Fatalf("restore: %d %v", code, op)
	}
	waitOp(t, a, tok, op)
	copyID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	_, d := callKey(t, a, "GET", "/databases/"+copyID, tok, "", nil)

	from, _ := d["restored_from"].(map[string]any)
	if d["state"] != "active" || from["backup_id"] != bid || from["database_id"] != srcID {
		t.Fatalf("restored database: %v", d)
	}

	if _, err := os.Stat(filepath.Join(plane, copyID, "restored.json")); err != nil {
		t.Fatalf("nothing was restored into the new database: %v", err)
	}

	// Deleting the backup removes what it stored, through a job.
	artifact := filepath.Join(plane, srcID, "backups", bid+".json")
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("no backup artifact: %v", err)
	}

	if code, _ := callKey(t, a, "DELETE", "/backups/"+bid, tok, "", nil); code != 204 {
		t.Fatalf("delete backup: %d", code)
	}
	deadline := time.Now().Add(10 * time.Second)

	for {
		if _, err := os.Stat(artifact); os.IsNotExist(err) {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the backup's artifact was never removed")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The restored database is independent of its source's backups.
	if _, d := callKey(t, a, "GET", "/databases/"+copyID, tok, "", nil); d["state"] != "active" {
		t.Fatalf("%v", d)
	}
}

// A backup and a restore with the real mq-db: the data in the copy is the data at the time of
// the backup, not what was written to the source afterwards.
func TestRealMqdbBackupAndRestore(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, DeleteGrace: "0", ProvisionerURL: "agent:", MqdbBin: bin})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	srcID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	sql := func(id, stmt string) string {
		t.Helper()

		code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+id+"/sql", fmt.Sprintf(`{"query":%q}`, stmt))
		if code != 200 {
			t.Fatalf("%s: %d %s", stmt, code, body)
		}

		return body
	}
	count := func(id string) string { return sql(id, "SELECT count(*) AS n FROM notes") }

	sql(srcID, "CREATE TABLE notes (n INTEGER)")
	sql(srcID, "INSERT INTO notes VALUES (1)")
	sql(srcID, "INSERT INTO notes VALUES (2)")

	code, op = callKey(t, a, "POST", "/databases/"+srcID+"/backups", tok, "k-backup-0001", nil)
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("backup: %d %v", code, op)
	}
	_, list := callKey(t, a, "GET", "/databases/"+srcID+"/backups", tok, "", nil)

	bk := list["items"].([]any)[0].(map[string]any)
	if bk["state"] != "available" || bk["bytes"].(float64) <= 0 {
		t.Fatalf("backups: %v", list)
	}
	bid := fmt.Sprint(bk["id"])
	sql(srcID, "INSERT INTO notes VALUES (3)") // after the backup

	code, op = callKey(t, a, "POST", "/databases/"+srcID+"/restore", tok, "k-restore-0001", map[string]string{"backup_id": bid, "name": "docs-copy"})
	if code != 202 {
		t.Fatalf("restore: %d %v", code, op)
	}

	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("restore operation: %v", got)
	}

	copyID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	if got := count(copyID); !strings.Contains(got, `"n":2`) {
		t.Fatalf("the copy has %s, want the 2 rows that existed at the backup", got)
	}

	if got := count(srcID); !strings.Contains(got, `"n":3`) {
		t.Fatalf("the source was changed by the restore: %s", got)
	}
	// The copy is a database of its own: it can be written without touching the source.
	sql(copyID, "INSERT INTO notes VALUES (4)")

	if got := count(srcID); !strings.Contains(got, `"n":3`) {
		t.Fatalf("writing the copy changed the source: %s", got)
	}

	// Deleting the backup removes it from the host.
	held := filepath.Join(dir, "agent", "backups", srcID, bid)
	if _, err := os.Stat(held); err != nil {
		t.Fatalf("the backup is not on the host: %v", err)
	}

	if code, _ := callKey(t, a, "DELETE", "/backups/"+bid, tok, "", nil); code != 204 {
		t.Fatalf("delete backup: %d", code)
	}
	deadline := time.Now().Add(10 * time.Second)

	for {
		if _, err := os.Stat(held); os.IsNotExist(err) {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the backup was never removed from the host")
		}
		time.Sleep(50 * time.Millisecond)
	}

	if got := count(copyID); !strings.Contains(got, `"n":3`) {
		t.Fatalf("the copy depends on the backup: %s", got)
	}

	// Deleting the account removes what is left on the host: here, a backup of a database
	// that has itself been deleted.
	code, op = callKey(t, a, "POST", "/databases/"+srcID+"/backups", tok, "k-backup-0002", nil)
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("second backup: %d %v", code, op)
	}
	_, list = callKey(t, a, "GET", "/databases/"+srcID+"/backups", tok, "", nil)

	held = filepath.Join(dir, "agent", "backups", srcID, fmt.Sprint(list["items"].([]any)[0].(map[string]any)["id"]))
	if _, err := os.Stat(held); err != nil {
		t.Fatalf("the backup is not on the host: %v", err)
	}

	for i, id := range []string{srcID, copyID} {
		code, op = callKey(t, a, "DELETE", "/databases/"+id, tok, fmt.Sprintf("k-drop-000%d", i), nil)
		if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
			t.Fatalf("delete database: %d %v", code, op)
		}
	}
	_, me := callKey(t, a, "GET", "/me", tok, "", nil)
	email := fmt.Sprint(me["user"].(map[string]any)["email"])
	const password = "a long enough pass" // what signupVerified uses
	_, login := callKey(t, a, "POST", "/login", "", "", map[string]string{"email": email, "password": password})

	session := fmt.Sprint(login["token"].(map[string]any)["secret"])
	if code, body := callKey(t, a, "POST", "/me/delete", session, "", map[string]string{"confirm_email": email, "password": password}); code != 204 {
		t.Fatalf("delete account: %d %v", code, body)
	}
	deadline = time.Now().Add(10 * time.Second)

	for {
		if _, err := os.Stat(held); os.IsNotExist(err) {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the deleted account left its backup on the host")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Restoring to a point in time with the real mq-db: rows written after the backup and before the
// time are in the copy, rows written after the time are not.
func TestRealMqdbRestoreToAPointInTime(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, ArchiveEvery: 100 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	srcID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	sql := func(id, stmt string) string {
		t.Helper()

		code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+id+"/sql", fmt.Sprintf(`{"query":%q}`, stmt))
		if code != 200 {
			t.Fatalf("%s: %d %s", stmt, code, body)
		}

		return body
	}
	rows := func(id string) string { return sql(id, "SELECT count(*) AS n FROM notes") }

	sql(srcID, "CREATE TABLE notes (n INTEGER)")
	sql(srcID, "INSERT INTO notes VALUES (1)")

	code, op = callKey(t, a, "POST", "/databases/"+srcID+"/backups", tok, "k-backup-0001", nil)
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("backup: %d %v", code, op)
	}
	_, list := callKey(t, a, "GET", "/databases/"+srcID+"/backups", tok, "", nil)
	bid := fmt.Sprint(list["items"].([]any)[0].(map[string]any)["id"])

	sql(srcID, "INSERT INTO notes VALUES (2)")
	time.Sleep(50 * time.Millisecond)
	pointInTime := time.Now().UTC()
	time.Sleep(50 * time.Millisecond)
	sql(srcID, "INSERT INTO notes VALUES (3)")

	// Wait until the agent has copied the log past the last commit.
	archive := filepath.Join(dir, "agent", "backups", srcID, bid)
	deadline := time.Now().Add(15 * time.Second)

	for {
		out, _ := exec.Command(bin, "backups", "--from", archive).Output()
		var info struct {
			Logs []struct {
				Commits int `json:"commits"`
			} `json:"logs"`
		}
		_ = json.Unmarshal(out, &info)

		n := 0
		for _, l := range info.Logs {
			n += l.Commits
		}

		if n >= 3 { // the table, and rows 2 and 3 (row 1 is in the base)
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the log was never archived: %s", out)
		}
		time.Sleep(100 * time.Millisecond)
	}

	restore := func(name string, at any) map[string]any {
		body := map[string]any{"backup_id": bid, "name": name}
		if at != nil {
			body["to_time"] = at
		}

		code, op := callKey(t, a, "POST", "/databases/"+srcID+"/restore", tok, "k-restore-"+name, body)
		if code != 202 {
			t.Fatalf("restore %s: %d %v", name, code, op)
		}

		return op
	}

	op = restore("pitr", pointInTime.Format(time.RFC3339Nano))
	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("restore operation: %v", got)
	}

	pitrID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	if got := rows(pitrID); !strings.Contains(got, `"n":2`) {
		t.Fatalf("restored to the point in time: %s, want rows 1 and 2", got)
	}

	op = restore("latest", nil)
	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("restore operation: %v", got)
	}

	if got := rows(strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")); !strings.Contains(got, `"n":3`) {
		t.Fatalf("restored to the latest: %s, want all three rows", got)
	}
}

// A token that may only read must not be able to change data through the gateway, even though
// the instance behind it is writable for its owner.
func TestRealMqdbReadOnlyTokenCannotWrite(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	id := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")

	code, created := callKey(t, a, "POST", "/tokens", tok, "", map[string]any{"name": "reader", "scopes": []string{"db:read"}})
	if code != 201 {
		t.Fatalf("token: %d %v", code, created)
	}
	reader := fmt.Sprint(created["secret"])
	sql := func(token, stmt string) (int, string) {
		code, body, _ := query(t, srv.URL, token, "/v1/databases/"+id+"/sql", fmt.Sprintf(`{"query":%q}`, stmt))
		return code, body
	}

	if code, body := sql(tok, "CREATE TABLE notes (n INTEGER)"); code != 200 {
		t.Fatalf("a writer could not create a table: %d %s", code, body)
	}

	if code, body := sql(tok, "INSERT INTO notes VALUES (1)"); code != 200 {
		t.Fatalf("a writer could not insert: %d %s", code, body)
	}

	if code, body := sql(reader, "SELECT count(*) AS n FROM notes"); code != 200 || !strings.Contains(body, `"n":1`) {
		t.Fatalf("a reader could not read: %d %s", code, body)
	}

	for _, stmt := range []string{"INSERT INTO notes VALUES (2)", "DELETE FROM notes", "DROP TABLE notes", "CREATE TABLE sneaky (x INTEGER)"} {
		if code, body := sql(reader, stmt); code != 403 {
			t.Errorf("a read-only token ran %q: %d %s", stmt, code, body)
		}
	}

	if code, body := sql(tok, "SELECT count(*) AS n FROM notes"); code != 200 || !strings.Contains(body, `"n":1`) {
		t.Fatalf("the data was changed by a reader: %d %s", code, body)
	}

	// A token with db:write but not db:admin changes rows and documents, never the schema.
	code, created = callKey(t, a, "POST", "/tokens", tok, "", map[string]any{"name": "writer", "scopes": []string{"db:read", "db:write"}})
	if code != 201 {
		t.Fatalf("token: %d %v", code, created)
	}

	writer := fmt.Sprint(created["secret"])
	if code, body := sql(writer, "INSERT INTO notes VALUES (2)"); code != 200 {
		t.Fatalf("a writer could not insert: %d %s", code, body)
	}

	if code, body := sql(writer, "DELETE FROM notes WHERE n = 2"); code != 200 {
		t.Fatalf("a writer could not delete: %d %s", code, body)
	}

	for _, stmt := range []string{"CREATE TABLE sneaky (x INTEGER)", "DROP TABLE notes", "ALTER TABLE notes ADD COLUMN y INTEGER", "TRUNCATE TABLE notes"} {
		if code, body := sql(writer, stmt); code != 403 || !strings.Contains(body, "schema") {
			t.Errorf("a writer ran %q: %d %s", stmt, code, body)
		}
	}

	if code, body := sql(tok, "SELECT count(*) AS n FROM notes"); code != 200 || !strings.Contains(body, `"n":1`) {
		t.Fatalf("a writer changed what it should not: %d %s", code, body)
	}

	// Documents: written with the write scope, never with a read-only token, and visible to
	// queries at once.
	doc := func(method, token, query, body string) int {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+"/v1/databases/"+id+"/documents"+query, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()

		return res.StatusCode
	}
	paths := func() string {
		code, body := sql(reader, "SELECT path FROM documents ORDER BY path")
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}

		return body
	}

	put := `{"path":"notes/a.md","content":"# Alpha\n\nfirst\n"}`
	if c := doc("PUT", reader, "", put); c != 403 {
		t.Fatalf("a reader put a document: %d", c)
	}

	if got := paths(); strings.Contains(got, "notes/a.md") {
		t.Fatalf("a reader's document was stored: %s", got)
	}

	if c := doc("PUT", tok, "", put); c != 200 {
		t.Fatalf("a writer could not put a document: %d", c)
	}

	if got := paths(); !strings.Contains(got, "notes/a.md") {
		t.Fatalf("the document is not visible: %s", got)
	}

	if code, body := sql(reader, "SELECT content FROM blocks WHERE block_type = 'heading'"); code != 200 || !strings.Contains(body, "Alpha") {
		t.Fatalf("the document's blocks are not searchable: %d %s", code, body)
	}

	if c := doc("PUT", tok, "", `{"path":"../escape.md","content":"x"}`); c != 400 {
		t.Fatalf("a path that leaves the database: %d", c)
	}

	if c := doc("DELETE", reader, "?path=notes/a.md", ""); c != 403 {
		t.Fatalf("a reader deleted a document: %d", c)
	}

	if c := doc("DELETE", tok, "?path=notes/a.md", ""); c != 200 {
		t.Fatalf("a writer could not delete a document: %d", c)
	}

	if c := doc("DELETE", tok, "?path=notes/a.md", ""); c != 404 {
		t.Fatalf("deleting it twice: %d", c)
	}

	if got := paths(); strings.Contains(got, "notes/a.md") {
		t.Fatalf("the document is still there: %s", got)
	}
}

func TestRealMqdbKeyRotationInterruptsNoQuery(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)
	// It queries without pause, faster than a free organization may.
	unlimited := 0
	if err := a.Store.SetOrgLimits(context.Background(), ids.OrgID(orgOf(t, a, tok)), plan.Override{MaxRequestsPerSecond: &unlimited}); err != nil {
		t.Fatal(err)
	}

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	id := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	sql := "/v1/databases/" + id + "/sql"
	q := `{"query":"SELECT count(*) AS n FROM documents"}`
	before, _ := a.Store.GetInstance(ctx, ids.DatabaseID(id))

	pid, _ := os.ReadFile(filepath.Join(dir, "agent", id, "pid"))
	if len(pid) == 0 {
		t.Fatal("no pid file: the restart check below would prove nothing")
	}
	pepper, _ := os.ReadFile(filepath.Join(dir, "pepper"))
	sealer := auth.NewSealer(pepper)

	oldKey, err := sealer.Open(before.DataKey)
	if err != nil {
		t.Fatal(err)
	}

	// Queries run the whole time; none may fail.
	var failures, done atomic.Int64
	stop := make(chan struct{})
	var hammer sync.WaitGroup

	hammer.Add(1)
	go func() {
		defer hammer.Done()

		for {
			select {
			case <-stop:
				return
			default:
			}

			if c, body, _ := query(t, srv.URL, tok, sql, q); c != 200 {
				failures.Add(1)
				t.Errorf("query during rotation: %d %s", c, body)
			}
			done.Add(1)
			time.Sleep(10 * time.Millisecond)
		}
	}()

	code, body := callKey(t, a, "POST", "/databases/"+id+"/rotate-key", tok, "", map[string]any{"revoke_previous": true})
	if code != 202 {
		t.Fatalf("rotate: %d %v", code, body)
	}
	deadline := time.Now().Add(20 * time.Second)

	var in store.Instance
	for {
		in, _ = a.Store.GetInstance(ctx, ids.DatabaseID(id))
		if in.DataKey != before.DataKey && in.NextDataKey == "" && in.PrevDataKey == "" && in.ObservedKeyEpoch >= in.KeyEpoch {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("rotation did not finish: %+v", in)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	close(stop)
	hammer.Wait()

	if failures.Load() != 0 || done.Load() < 5 {
		t.Fatalf("%d of %d queries failed", failures.Load(), done.Load())
	}

	// The same process, now refusing the old key and accepting the new one.
	if after, _ := os.ReadFile(filepath.Join(dir, "agent", id, "pid")); string(after) != string(pid) {
		t.Fatalf("the process was restarted: %q -> %q", pid, after)
	}

	newKey, err := sealer.Open(in.DataKey)
	if err != nil || newKey == oldKey {
		t.Fatalf("key not changed: %v", err)
	}

	for key, want := range map[string]int{oldKey: 401, newKey: 200, datakey.Derive(oldKey, datakey.Reader): 401, datakey.Derive(newKey, datakey.Reader): 200} {
		if c, _, _ := query(t, "http://"+in.Addr, key, "/sql", q); c != want {
			t.Errorf("direct query with a key that should give %d: %d", want, c)
		}
	}
	// A monitor key reads /version and nothing else.
	mon := datakey.Derive(newKey, datakey.Monitor)
	req, _ := http.NewRequest("GET", "http://"+in.Addr+"/version", nil)
	req.Header.Set("Authorization", "Bearer "+mon)

	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 200 {
		t.Fatalf("monitor key on /version: %v %v", res, err)
	}

	if c, _, _ := query(t, "http://"+in.Addr, mon, "/sql", q); c != 403 {
		t.Fatalf("a monitor key may query: %d", c)
	}
	// And the user's token still works unchanged.
	if c, _, _ := query(t, srv.URL, tok, sql, q); c != 200 {
		t.Fatalf("after: %d", c)
	}
}

func TestHealthzNeedsNoCredentials(t *testing.T) {
	a := open(t, app.Settings{DataDir: filepath.Join(t.TempDir(), "data")})
	defer a.Close()
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))

	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "ok" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
}

// A whole folder of Markdown goes in with one archive upload and can be queried right after,
// with the real mq-db. The Go client does the packing.
func TestRealMqdbImportArchive(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-import", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}

	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("create operation: %v", got)
	}
	dbID := filepath.Base(fmt.Sprint(op["resource"]))

	c := client.New(srv.URL, tok)

	res, err := c.ImportFiles(ctx, dbID, []client.File{
		{Path: "guide/intro.md", Content: []byte("# Intro\n\nWelcome.\n")},
		{Path: "guide/deep/setup.md", Content: []byte("# Setup\n\n## Install\n\nRun it.\n")},
		{Path: "../escape.md", Content: []byte("# no")},
		{Path: "notes.txt", Content: []byte("not markdown")},
	})
	if err != nil {
		t.Fatal(err)
	}

	if res.Imported != 2 || res.SkippedCount != 1 || res.Ignored != 1 || res.FailedCount != 0 {
		t.Fatalf("%+v", res)
	}

	code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+dbID+"/sql", `{"query":"SELECT path FROM documents ORDER BY path"}`)
	if code != 200 || !strings.Contains(body, "guide/intro.md") || !strings.Contains(body, "guide/deep/setup.md") || strings.Contains(body, "escape") {
		t.Fatalf("documents: %d %s", code, body)
	}

	code, body, _ = query(t, srv.URL, tok, "/v1/databases/"+dbID+"/sql", `{"query":"SELECT content FROM blocks WHERE block_type = 'heading' ORDER BY content"}`)
	if code != 200 || !strings.Contains(body, "Install") {
		t.Fatalf("blocks: %d %s", code, body)
	}
	// Listing and searching, with awkward characters that must not break the query.
	docs, err := c.ListDocuments(ctx, dbID, "guide/", "", 10)
	if err != nil || len(docs) != 2 || docs[0].Path != "guide/deep/setup.md" || docs[1].Path != "guide/intro.md" {
		t.Fatalf("list: %+v %v", docs, err)
	}

	if docs, err := c.ListDocuments(ctx, dbID, "", "guide/deep/setup.md", 10); err != nil || len(docs) != 1 || docs[0].Path != "guide/intro.md" {
		t.Fatalf("list after: %+v %v", docs, err)
	}

	for _, p := range []string{"x' OR '1'='1", `guide\`, "guide_", "%"} {
		if docs, err := c.ListDocuments(ctx, dbID, p, "", 10); err != nil || len(docs) != 0 {
			t.Fatalf("prefix %q matched %+v (%v)", p, docs, err)
		}
	}

	get := func(path string) string {
		t.Helper()

		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/databases/"+dbID+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)

		return fmt.Sprint(res.StatusCode, " ", string(b))
	}
	if got := get("/documents?prefix=guide/&limit=1"); !strings.HasPrefix(got, "200") || !strings.Contains(got, `"next_after":"guide/deep/setup.md"`) {
		t.Fatalf("documents: %s", got)
	}

	if got := get("/documents/content?path=guide/intro.md"); !strings.HasPrefix(got, "200") || !strings.Contains(got, `# Intro\n\nWelcome.`) {
		t.Fatalf("document: %s", got)
	}

	if got := get("/documents/content?path=none.md"); !strings.HasPrefix(got, "404") {
		t.Fatalf("no such document: %s", got)
	}

	hits, err := c.Search(ctx, dbID, "welcome", 10)
	if err != nil || len(hits) != 1 || hits[0].Path != "guide/intro.md" || !strings.Contains(hits[0].Content, "Welcome") {
		t.Fatalf("search: %+v %v", hits, err)
	}

	if hits, err := c.Search(ctx, dbID, "it's \"quoted\"; DROP TABLE documents", 10); err != nil || len(hits) != 0 {
		t.Fatalf("hostile search: %+v %v", hits, err)
	}
	// Importing the same files again replaces them: the count stays.
	if _, err := c.ImportFiles(ctx, dbID, []client.File{{Path: "guide/intro.md", Content: []byte("# Intro\n\nChanged.\n")}}); err != nil {
		t.Fatal(err)
	}

	if _, body, _ := query(t, srv.URL, tok, "/v1/databases/"+dbID+"/sql", `{"query":"SELECT count(*) AS n FROM documents"}`); !strings.Contains(body, `"n":2`) {
		t.Fatalf("after re-import: %s", body)
	}
	// Search puts the best match first, although its path is the last, so a limit keeps it. It finds
	// words inside a run of Japanese, and takes % for itself.
	files := []client.File{
		{Path: "z-rollback.md", Content: []byte("# Rollback\n\nrollback rollback procedure\n")},
		{Path: "ja.md", Content: []byte("本番環境の切り戻し手順を説明します。\n")},
		{Path: "rate.md", Content: []byte("About 100% of it.\n")},
	}
	for i := range 5 {
		files = append(files, client.File{Path: fmt.Sprintf("a%d.md", i), Content: []byte("This page mentions rollback once among many other words about unrelated things.\n")})
	}

	if _, err := c.ImportFiles(ctx, dbID, files); err != nil {
		t.Fatal(err)
	}

	for q, want := range map[string]string{"rollback": "z-rollback.md", "切り戻し": "ja.md", "%": "rate.md"} {
		hits, err := c.Search(ctx, dbID, q, 1)
		if err != nil || len(hits) != 1 || hits[0].Path != want {
			t.Errorf("search %q: %+v %v, want %s", q, hits, err, want)
		}
	}
}

// Creating a database finishes an operation, and a subscribed endpoint is told, with a signature
// it can verify and a body that names the operation.
func TestWebhookReceivesOperationEvents(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + filepath.Join(dir, "plane"), WebhookAllowPrivate: true})
	defer a.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(1)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()

	defer func() { cancel(); wg.Wait() }()

	type hit struct {
		sig, event string
		body       []byte
	}
	hits := make(chan hit, 8)

	rcv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hits <- hit{r.Header.Get("Marquire-Signature"), r.Header.Get("Marquire-Event"), b}
	}))
	defer rcv.Close()

	tok := signupVerified(t, a, dir)
	_, me := callKey(t, a, "GET", "/me", tok, "", nil)
	orgID := fmt.Sprint(me["org"].(map[string]any)["id"])

	code, made := callKey(t, a, "POST", "/orgs/"+orgID+"/webhooks", tok, "", map[string]any{"url": rcv.URL, "events": []string{"operation.succeeded"}})
	if code != 201 {
		t.Fatalf("create webhook: %d %v", code, made)
	}
	secret := fmt.Sprint(made["secret"])

	code, op := callKey(t, a, "POST", "/databases", tok, "k-hook-0001", map[string]string{"name": "docs"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}

	var h hit
	select {
	case h = <-hits:
	case <-time.After(20 * time.Second):
		t.Fatal("no webhook delivery")
	}

	if h.event != "operation.succeeded" {
		t.Fatalf("event = %q", h.event)
	}
	// Verify as a receiver would: HMAC-SHA256 over "<t>.<body>" with the secret.
	parts := strings.Split(h.sig, ",")
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "t=") || !strings.HasPrefix(parts[1], "v1=") {
		t.Fatalf("signature header %q", h.sig)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strings.TrimPrefix(parts[0], "t=") + "." + string(h.body)))

	if strings.TrimPrefix(parts[1], "v1=") != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("signature does not verify: %s", h.sig)
	}

	var env struct {
		Type  string
		OrgID string `json:"org_id"`
		Data  struct {
			Operation struct{ ID, Type, State, Resource string }
		}
	}
	if err := json.Unmarshal(h.body, &env); err != nil {
		t.Fatal(err)
	}

	if env.Type != "operation.succeeded" || env.OrgID != orgID || env.Data.Operation.Type != "create_database" || env.Data.Operation.State != "succeeded" || env.Data.Operation.ID != fmt.Sprint(op["id"]) {
		t.Fatalf("%s", h.body)
	}
	// The delivery is recorded as succeeded.
	deadline := time.Now().Add(5 * time.Second)

	for {
		_, dl := callKey(t, a, "GET", "/orgs/"+orgID+"/webhooks/"+fmt.Sprint(made["webhook"].(map[string]any)["id"])+"/deliveries", tok, "", nil)

		items, _ := dl["items"].([]any)
		if len(items) == 1 && items[0].(map[string]any)["state"] == "succeeded" {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("delivery never recorded as succeeded: %v", dl)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A backup can be exported: the agent uploads it, the control plane serves it, and what comes out
// is a real mq-db backup that `mq-db restore` accepts.
func TestRealMqdbExportBackup(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-exp-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	dbID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	c := client.New(srv.URL, tok)

	c.PollInterval = 50 * time.Millisecond
	if _, err := c.SQL(ctx, dbID, "CREATE TABLE notes (n INTEGER)"); err != nil {
		t.Fatal(err)
	}

	if _, err := c.SQL(ctx, dbID, "INSERT INTO notes VALUES (1)"); err != nil {
		t.Fatal(err)
	}

	if err := c.CreateBackup(ctx, dbID); err != nil {
		t.Fatal(err)
	}
	bks, _ := c.ListBackups(ctx, dbID)
	bid := bks[0].ID

	// Nothing to download before an export is asked for.
	if _, err := c.DownloadBackup(ctx, bid, io.Discard); err == nil {
		t.Fatal("download without an export")
	}

	ex, err := c.ExportBackup(ctx, bid)
	if err != nil || ex.State != "ready" || ex.Bytes <= 0 || ex.ExpireTime == "" {
		t.Fatalf("%+v %v", ex, err)
	}

	again, err := c.ExportBackup(ctx, bid)
	if err != nil || again.State != "ready" {
		t.Fatalf("a second request should return the ready export: %+v %v", again, err)
	}
	var buf bytes.Buffer

	n, err := c.DownloadBackup(ctx, bid, &buf)
	if err != nil || n != ex.Bytes {
		t.Fatalf("%d %v (want %d)", n, err, ex.Bytes)
	}
	// Unpack and restore with mq-db itself: the file is the backup, not a description of it.
	out := t.TempDir()

	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	files := 0

	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		if strings.Contains(h.Name, "..") || filepath.IsAbs(h.Name) {
			t.Fatalf("unsafe path %q", h.Name)
		}

		dst := filepath.Join(out, "backup", filepath.FromSlash(h.Name))
		if h.Typeflag == tar.TypeDir {
			_ = os.MkdirAll(dst, 0o755)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)

		f, err := os.Create(dst)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(f, tr)
		f.Close()
		files++
	}

	if files == 0 {
		t.Fatal("the archive is empty")
	}

	restored := filepath.Join(out, "restored.mq-db")
	if o, err := exec.Command(bin, "restore", "--from", filepath.Join(out, "backup"), "--output", restored).CombinedOutput(); err != nil {
		t.Fatalf("mq-db restore: %v\n%s", err, o)
	}

	if _, err := os.Stat(restored); err != nil {
		t.Fatal(err)
	}

	// Another organization cannot see or download it.
	rival := client.New(srv.URL, "")
	if _, err := rival.DownloadBackup(ctx, bid, io.Discard); err == nil {
		t.Fatal("anonymous download")
	}
}

// A pepper can be rotated without logging anyone out: start with the new one and list the old
// one as previous, then rewrap what is sealed.
func TestPepperRotation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, app.Settings{DataDir: dir, Pepper: "first-pepper-first-pepper-first-pepper"})

	tok := signupVerified(t, a, dir)
	if code, b := call(t, a.Handler, "POST", "/mfa/totp/setup", tok, nil); code != 200 {
		t.Fatalf("totp setup: %d %s", code, b)
	}
	a.Close()

	rotated := onPostgres(t, app.Settings{DataDir: dir, Pepper: "second-pepper-second-pepper-second-pep", PepperPrevious: "first-pepper-first-pepper-first-pepper"})

	ctx := context.Background()
	if _, err := app.RewrapSecrets(ctx, app.Settings{DataDir: dir, PepperPrevious: "x"}); err == nil {
		t.Fatal("rewrap without the new pepper must fail")
	}

	if _, err := app.RewrapSecrets(ctx, app.Settings{DataDir: dir, Pepper: "same", PepperPrevious: "same"}); err == nil {
		t.Fatal("a previous pepper equal to the current one must fail")
	}

	st, err := app.RewrapSecrets(ctx, rotated)
	if err != nil || st.Seen != 1 || st.Rewritten != 1 {
		t.Fatalf("rewrap: %+v %v", st, err)
	}

	if st, err := app.RewrapSecrets(ctx, rotated); err != nil || st.Seen != 1 || st.Rewritten != 0 {
		t.Fatalf("second rewrap: %+v %v", st, err)
	}

	// The token was issued under the first pepper: it works while that one is listed...
	b := open(t, rotated)
	if code, body := call(t, b.Handler, "GET", "/me", tok, nil); code != 200 {
		t.Fatalf("token with the old pepper listed: %d %s", code, body)
	}
	b.Close()
	// ...and once used it no longer needs it. (An unused one would stop working.)
	c := open(t, app.Settings{DataDir: dir, Pepper: rotated.Pepper})
	defer c.Close()

	if code, body := call(t, c.Handler, "GET", "/me", tok, nil); code != 200 {
		t.Fatalf("token after the old pepper is retired: %d %s", code, body)
	}
}

// A half-configured provider stops the service from starting, instead of quietly turning sign-in off.
func TestProviderSettingsAreChecked(t *testing.T) {
	for name, s := range map[string]app.Settings{
		"an id without a secret":             {GitHubClientID: "id", PublicURL: "https://m.example.com"},
		"a secret without an id":             {GoogleClientSecret: "s", PublicURL: "https://m.example.com"},
		"no public address":                  {GitHubClientID: "id", GitHubClientSecret: "s"},
		"a public address with a path":       {GitHubClientID: "id", GitHubClientSecret: "s", PublicURL: "https://m.example.com/app"},
		"a public address that is not a URL": {GitHubClientID: "id", GitHubClientSecret: "s", PublicURL: "marquire.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			s.DataDir = filepath.Join(t.TempDir(), "data")
			if a, err := app.Open(context.Background(), s, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
				a.Close()
				t.Fatal("expected an error")
			}
		})
	}

	a := open(t, app.Settings{DataDir: filepath.Join(t.TempDir(), "data"), GitHubClientID: "id", GitHubClientSecret: "s", GoogleClientID: "g", GoogleClientSecret: "s", PublicURL: "https://m.example.com/"})
	defer a.Close()

	code, body := call(t, a.Handler, "GET", "/oauth/providers", "", nil)
	if code != 200 || !strings.Contains(string(body), `"github"`) || !strings.Contains(string(body), `"google"`) {
		t.Fatalf("%d %s", code, body)
	}
}

// The API reference and the document it is made from are served by the service itself, with no sign-in.
func TestServesTheAPIReference(t *testing.T) {
	a := open(t, app.Settings{DataDir: filepath.Join(t.TempDir(), "data")})
	defer a.Close()

	for path, want := range map[string]string{"/api": "createDatabase", "/api/style.css": "font", "/api/app.js": "Try it", "/v1/openapi.yaml": "openapi: 3.0.3"} {
		rec := httptest.NewRecorder()
		a.Handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))

		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	// The rest of /v1 still needs a token.
	if code, _ := call(t, a.Handler, "GET", "/databases", "", nil); code != 401 {
		t.Fatalf("/v1/databases without a token: %d", code)
	}
}

// With a backup destination set, a host that has lost its backups still restores them, to the
// same point in time, from the copy.
func TestRealMqdbRestoreAfterTheHostLostItsBackups(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")
	remote := filepath.Join(t.TempDir(), "remote")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, BackupURL: "file:" + remote, ArchiveEvery: 100 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	srcID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	sql := func(id, stmt string) string {
		t.Helper()

		code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+id+"/sql", fmt.Sprintf(`{"query":%q}`, stmt))
		if code != 200 {
			t.Fatalf("%s: %d %s", stmt, code, body)
		}

		return body
	}
	sql(srcID, "CREATE TABLE notes (n INT)")
	sql(srcID, "INSERT INTO notes VALUES (1)")

	code, op = callKey(t, a, "POST", "/databases/"+srcID+"/backups", tok, "k-backup-0001", nil)
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("backup: %d %v", code, op)
	}
	_, list := callKey(t, a, "GET", "/databases/"+srcID+"/backups", tok, "", nil)
	bid := fmt.Sprint(list["items"].([]any)[0].(map[string]any)["id"])
	copied := filepath.Join(remote, srcID, bid)
	size := func(root string) (n int64) {
		files, _ := filepath.Glob(filepath.Join(root, "wal", "*.wal"))
		for _, f := range files {
			if i, err := os.Stat(f); err == nil {
				n += i.Size()
			}
		}

		return n
	}
	local := filepath.Join(dir, "agent", "backups", srcID, bid)
	before := size(local)
	sql(srcID, "INSERT INTO notes VALUES (2)") // only in the log, which is copied afterwards
	eventually(t, "the second row to reach the remote copy", func() bool {
		_, err := os.Stat(filepath.Join(copied, "_complete"))
		return err == nil && size(local) > before && size(copied) == size(local)
	})

	// Moved away rather than removed, since the agent may be writing into it: one atomic step.
	if err := os.Rename(filepath.Join(dir, "agent", "backups"), filepath.Join(t.TempDir(), "lost")); err != nil {
		t.Fatal(err)
	}

	code, op = callKey(t, a, "POST", "/databases/"+srcID+"/restore", tok, "k-restore-0001", map[string]string{"backup_id": bid, "name": "docs-copy"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("restore: %d %v", code, op)
	}

	copyID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	if got := sql(copyID, "SELECT count(*) AS n FROM notes"); !strings.Contains(got, "2") {
		t.Fatalf("restored rows: %s", got)
	}

	if code, _ := callKey(t, a, "DELETE", "/backups/"+bid, tok, "", nil); code != 204 {
		t.Fatalf("delete backup: %d", code)
	}
	eventually(t, "the remote copy to be removed", func() bool {
		_, err := os.Stat(copied)
		return os.IsNotExist(err)
	})
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()

	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

// Compacting with the real mq-db: the store gets smaller, the data stays, the database starts
// again on the next query, and what is written after the compaction can be restored from the
// backup the compaction took (the old log timeline cannot be rolled forward past the vacuum).
func TestRealMqdbCompact(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, ArchiveEvery: 100 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	// Filling the store takes more requests at once than a free organization may send.
	unlimited := 0
	if err := a.Store.SetOrgLimits(ctx, ids.OrgID(orgOf(t, a, tok)), plan.Override{MaxRequestsPerSecond: &unlimited}); err != nil {
		t.Fatal(err)
	}

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	id := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	sql := func(stmt string) string {
		t.Helper()

		code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+id+"/sql", fmt.Sprintf(`{"query":%q}`, stmt))
		if code != 200 {
			t.Fatalf("%s: %d %s", stmt, code, body)
		}

		return body
	}

	sql("CREATE TABLE notes (n INTEGER)")
	sql("INSERT INTO notes VALUES (1)")
	sql("CREATE TABLE junk (s TEXT)")

	for i := 0; i < 40; i++ {
		sql(fmt.Sprintf("INSERT INTO junk VALUES ('%s')", strings.Repeat("x", 4000)))
	}
	sql("DROP TABLE junk") // the dead space

	storePath := filepath.Join(dir, "agent", id, "store.mq-db")
	before, err := os.Stat(storePath)
	if err != nil {
		t.Fatal(err)
	}

	// Scaled to zero, a trial vacuum of a copy says what a compaction would reclaim, and leaves
	// the store alone.
	sctx := context.Background()
	if err := a.Store.SetInstanceRun(sctx, ids.DatabaseID(id), store.RunStopped, time.Now()); err != nil {
		t.Fatal(err)
	}

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if in, _ := a.Store.GetInstance(sctx, ids.DatabaseID(id)); in.Phase == store.PhaseStopped {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("it did not stop")
		}
	}

	in, _ := a.Store.GetInstance(sctx, ids.DatabaseID(id))
	if _, err := a.Store.PutOp(sctx, store.InstanceOp{ID: ids.New(), Kind: store.InstanceMeasure, AgentID: in.AgentID, DatabaseID: in.DatabaseID, BackupID: "m1", MqdbVersion: in.MqdbVersion, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	var measure store.InstanceOp
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		measure, _ = a.Store.GetOp(sctx, store.InstanceMeasure, in.DatabaseID, "m1")
		if measure.State != store.InstanceOpPending {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the measurement was never made")
		}
	}

	if now, _ := os.Stat(storePath); measure.State != store.InstanceOpSucceeded || measure.Bytes <= 0 || now.Size() != before.Size() {
		t.Fatalf("measurement %+v; store %d -> %d", measure, before.Size(), now.Size())
	}

	code, op = callKey(t, a, "POST", "/databases/"+id+"/compact", tok, "k-compact-0001", nil)
	if code != 202 {
		t.Fatalf("compact: %d %v", code, op)
	}

	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("compact operation: %v", got)
	}

	after, err := os.Stat(storePath)
	if err != nil || after.Size() >= before.Size() {
		t.Fatalf("the store did not get smaller: %d -> %v (%v)", before.Size(), after, err)
	}

	// It is stopped until the next query, which starts it and finds the data.
	if got := sql("SELECT count(*) AS n FROM notes"); !strings.Contains(got, `"n":1`) {
		t.Fatalf("after the compaction: %s", got)
	}

	_, list := callKey(t, a, "GET", "/databases/"+id+"/backups", tok, "", nil)
	items, _ := list["items"].([]any)

	if len(items) != 1 || items[0].(map[string]any)["kind"] != "compact" || items[0].(map[string]any)["state"] != "available" {
		t.Fatalf("backups: %v", list)
	}
	bid := fmt.Sprint(items[0].(map[string]any)["id"])

	// Written after the compaction, it has to reach the backup's log and be restorable.
	sql("INSERT INTO notes VALUES (2)")

	archive := filepath.Join(dir, "agent", "backups", id, bid)
	deadline := time.Now().Add(15 * time.Second)

	for {
		out, _ := exec.Command(bin, "backups", "--from", archive).Output()
		if strings.Contains(string(out), `"commits":1`) || strings.Contains(string(out), `"commits": 1`) {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the log was never archived: %s", out)
		}
		time.Sleep(100 * time.Millisecond)
	}

	code, op = callKey(t, a, "POST", "/databases/"+id+"/restore", tok, "k-restore-0001", map[string]any{"backup_id": bid, "name": "copy"})
	if got := waitOp(t, a, tok, op); code != 202 || got["state"] != "succeeded" {
		t.Fatalf("restore: %d %v", code, got)
	}
	copyID := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")

	code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+copyID+"/sql", `{"query":"SELECT count(*) AS n FROM notes"}`)
	if code != 200 || !strings.Contains(body, `"n":2`) {
		t.Fatalf("the copy: %d %s, want both rows", code, body)
	}
}

// A copy-on-write branch with the real mq-db: made at once, a file of its own pages only, reads
// the source's data, and writes stay in the branch. The source cannot be compacted or deleted
// while it has one, and the branch cannot be backed up.
func TestRealMqdbCopyOnWriteBranch(t *testing.T) {
	bin := mqdbBin(t)

	if out, err := exec.Command(bin, "branch", "--help").CombinedOutput(); err != nil {
		t.Skipf("this mq-db has no branch command: %s", out)
	}
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, ArchiveEvery: 100 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	src := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	sql := func(id, stmt string) string {
		t.Helper()

		code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+id+"/sql", fmt.Sprintf(`{"query":%q}`, stmt))
		if code != 200 {
			t.Fatalf("%s: %d %s", stmt, code, body)
		}

		return body
	}
	sql(src, "CREATE TABLE notes (n INTEGER)")
	sql(src, "INSERT INTO notes VALUES (1)")

	code, bop := callKey(t, a, "POST", "/databases/"+src+"/branches", tok, "k-branch-0001", map[string]any{"name": "pr-1"})
	if code != 202 || waitOp(t, a, tok, bop)["state"] != "succeeded" {
		t.Fatalf("branch: %d %v", code, bop)
	}
	br := strings.TrimPrefix(fmt.Sprint(bop["resource"]), "databases/")

	// It was made without a backup of the source.
	if bs, _ := a.Store.GetInstance(context.Background(), ids.DatabaseID(br)); bs.CowOf != ids.DatabaseID(src) {
		t.Fatalf("not marked as sharing pages: %+v", bs)
	}

	srcStore, brStore := filepath.Join(dir, "agent", src, "store.mq-db"), filepath.Join(dir, "agent", br, "store.mq-db")
	s1, _ := os.Stat(srcStore)
	s2, err := os.Stat(brStore)

	if err != nil || s2.Size() >= s1.Size() {
		t.Fatalf("the branch file holds the source's pages: %v %v", s1, s2)
	}

	if b := sql(br, "SELECT n FROM notes"); !strings.Contains(b, "1") {
		t.Fatalf("the branch does not see the source's data: %s", b)
	}
	sql(br, "INSERT INTO notes VALUES (2)")

	if b := sql(src, "SELECT count(*) AS c FROM notes"); !strings.Contains(b, `"c":1`) {
		t.Fatalf("a write to the branch reached the source: %s", b)
	}

	if b := sql(br, "SELECT count(*) AS c FROM notes"); !strings.Contains(b, `"c":2`) {
		t.Fatalf("the branch lost its write: %s", b)
	}

	// What it must not do, and what must not be done to its source.
	if code, _ := callKey(t, a, "POST", "/databases/"+br+"/backups", tok, "k-bk-0001", nil); code != 409 {
		t.Fatalf("backup of a branch: %d", code)
	}

	if code, _ := callKey(t, a, "POST", "/databases/"+src+"/compact", tok, "k-compact-0001", nil); code != 409 {
		t.Fatalf("compact a database with a branch: %d", code)
	}

	if code, _ := callKey(t, a, "DELETE", "/databases/"+src, tok, "k-delete-0001", nil); code != 409 {
		t.Fatalf("delete a database with a branch: %d", code)
	}

	if code, _ := callKey(t, a, "POST", "/databases/"+br+"/branches", tok, "k-branch-0002", map[string]any{"name": "again"}); code != 409 {
		t.Fatalf("branch of a branch: %d", code)
	}

	// Made standalone, the branch owns its pages, has a log and a backup, and keeps its data. The
	// source is then free to be compacted.
	code, dop := callKey(t, a, "POST", "/databases/"+br+"/detach", tok, "k-detach-0001", nil)
	if code != 202 || waitOp(t, a, tok, dop)["state"] != "succeeded" {
		t.Fatalf("detach: %d %v", code, dop)
	}

	if d, _ := a.Store.GetDatabase(context.Background(), ids.OrgID(orgOf(t, a, tok)), ids.DatabaseID(br)); d.BranchedFrom != "" || d.ExpiresAt != nil {
		t.Fatalf("still a branch: %+v", d)
	}

	if in, _ := a.Store.GetInstance(context.Background(), ids.DatabaseID(br)); in.CowOf != "" {
		t.Fatalf("still sharing pages: %+v", in)
	}

	if _, err := os.Stat(brStore + ".wal"); err != nil {
		t.Fatalf("no log after detaching: %v", err)
	}

	if b := sql(br, "SELECT count(*) AS c FROM notes"); !strings.Contains(b, `"c":2`) {
		t.Fatalf("the branch lost its data: %s", b)
	}
	// What was written before is in the base backup the detach took: restoring it brings it back.
	bks, _, _ := a.Store.ListBackups(context.Background(), ids.OrgID(orgOf(t, a, tok)), ids.DatabaseID(br), store.Page{Size: 10})
	if len(bks) != 1 || bks[0].State != store.BackupAvailable {
		t.Fatalf("backups of the detached branch: %+v", bks)
	}

	if code, cop := callKey(t, a, "POST", "/databases/"+src+"/compact", tok, "k-compact-0002", nil); code != 202 || waitOp(t, a, tok, cop)["state"] != "succeeded" {
		t.Fatalf("compact the source after its branch was detached: %d %v", code, cop)
	}

	if b := sql(br, "SELECT count(*) AS c FROM notes"); !strings.Contains(b, `"c":2`) {
		t.Fatalf("compacting the source broke the detached branch: %s", b)
	}
}

// A branch made at once is merged on its source with mq-db's own branch merge, and reset to take
// what the source holds, both through the control plane: the branch and its source are held
// stopped, the real mq-db runs on the files, and both serve again afterwards.
func TestRealMqdbMergeAndResetABranch(t *testing.T) {
	bin := mqdbBin(t)

	if out, err := exec.Command(bin, "branch", "merge", "--help").CombinedOutput(); err != nil || !strings.Contains(string(out), "--json") {
		t.Skipf("this mq-db has no branch merge --json: %s", out)
	}
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, ArchiveEvery: 100 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	src := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")

	put := func(id, path, text string) {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"path": path, "content": text})
		req, _ := http.NewRequest("PUT", srv.URL+"/v1/databases/"+id+"/documents", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()

		if res.StatusCode != 200 && res.StatusCode != 201 {
			body, _ := io.ReadAll(res.Body)
			t.Fatalf("put %s: %d %s", path, res.StatusCode, body)
		}
	}
	paths := func(id string) string {
		t.Helper()

		code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+id+"/sql", `{"query":"SELECT path FROM documents ORDER BY path"}`)
		if code != 200 {
			t.Fatalf("paths of %s: %d %s", id, code, body)
		}

		return body
	}
	run := func(path, key string, body any) map[string]any {
		t.Helper()
		code, op := callKey(t, a, "POST", path, tok, key, body)

		if code != 202 {
			t.Fatalf("%s: %d %v", path, code, op)
		}

		return waitOp(t, a, tok, op)
	}

	put(src, "base.md", "# Base\n\ntext\n")
	put(src, "shared.md", "# Shared\n\nas it was\n")

	// A backup of the source before anything: a restore of it to a point after the merge is what
	// shows the merge went through the source's write-ahead log.
	code, bk := callKey(t, a, "POST", "/databases/"+src+"/backups", tok, "k-backup-0001", nil)
	if code != 202 || waitOp(t, a, tok, bk)["state"] != "succeeded" {
		t.Fatalf("backup: %d %v", code, bk)
	}
	_, list := callKey(t, a, "GET", "/databases/"+src+"/backups", tok, "", nil)
	bid := fmt.Sprint(list["items"].([]any)[0].(map[string]any)["id"])
	archive := filepath.Join(dir, "agent", "backups", src, bid)
	commits := func() int {
		out, _ := exec.Command(bin, "backups", "--from", archive).Output()
		var info struct {
			Logs []struct {
				Commits int `json:"commits"`
			} `json:"logs"`
		}
		_ = json.Unmarshal(out, &info)

		n := 0
		for _, l := range info.Logs {
			n += l.Commits
		}

		return n
	}

	code, bop := callKey(t, a, "POST", "/databases/"+src+"/branches", tok, "k-branch-0001", map[string]any{"name": "pr-1"})
	if code != 202 || waitOp(t, a, tok, bop)["state"] != "succeeded" {
		t.Fatalf("branch: %d %v", code, bop)
	}
	br := strings.TrimPrefix(fmt.Sprint(bop["resource"]), "databases/")

	// Both sides move on: the branch adds and changes a document, the source adds another.
	put(br, "from-branch.md", "# From the branch\n")
	put(br, "shared.md", "# Shared\n\nthe branch's edit\n")
	put(src, "from-source.md", "# From the source\n")

	// Merged by path: each side's addition is there, the branch's edit is applied.
	if res := run("/databases/"+br+"/merge", "k-merge-0001", nil); res["state"] != "succeeded" {
		t.Fatalf("merge: %v", res)
	}

	if b := paths(src); !strings.Contains(b, "from-branch.md") || !strings.Contains(b, "from-source.md") || !strings.Contains(b, "base.md") {
		t.Fatalf("the source after the merge: %s", b)
	}

	if code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+src+"/sql", `{"query":"SELECT b.content FROM blocks b JOIN documents d ON d.id = b.document_id WHERE d.path = 'shared.md' AND b.block_type = 'paragraph'"}`); code != 200 || !strings.Contains(body, "the branch's edit") {
		t.Fatalf("the edit did not reach the source: %d %s", code, body)
	}

	// The merge is a commit in the source's log like any write: the backup taken before it, rolled
	// forward to a time after it, has the merged documents. Wait until archiving has caught up.
	put(src, "after-merge.md", "# After\n")
	pointInTime := time.Now().UTC()
	put(src, "later.md", "# Later\n")

	for stable, last, deadline := 0, -1, time.Now().Add(15*time.Second); stable < 4; {
		if n := commits(); n == last && n > 0 {
			stable++
		} else {
			stable, last = 0, n
		}

		if time.Now().After(deadline) {
			t.Fatalf("the log was never archived (%d commits)", last)
		}
		time.Sleep(250 * time.Millisecond)
	}
	code, rop := callKey(t, a, "POST", "/databases/"+src+"/restore", tok, "k-restore-0001", map[string]any{"backup_id": bid, "name": "then", "to_time": pointInTime.Format(time.RFC3339Nano)})
	if code != 202 || waitOp(t, a, tok, rop)["state"] != "succeeded" {
		t.Fatalf("restore: %d %v", code, rop)
	}

	if b := paths(strings.TrimPrefix(fmt.Sprint(rop["resource"]), "databases/")); !strings.Contains(b, "from-branch.md") || !strings.Contains(b, "after-merge.md") || strings.Contains(b, "later.md") {
		t.Fatalf("the source restored to a time after the merge: %s (want the merged documents, and not what came after)", b)
	}

	// The branch keeps what it had, and the source answers again (it was held stopped meanwhile).
	if b := paths(br); !strings.Contains(b, "from-branch.md") {
		t.Fatalf("the branch lost its documents: %s", b)
	}

	// The same document changed differently on both sides conflicts, and nothing is merged.
	put(br, "clash.md", "# Clash\n\nbranch\n")
	put(src, "clash.md", "# Clash\n\nsource\n")
	put(br, "only-branch.md", "# Only the branch's\n")

	res := run("/databases/"+br+"/merge", "k-merge-0002", nil)
	if res["state"] != "failed" || !strings.Contains(fmt.Sprint(res["error"]), "clash.md") {
		t.Fatalf("a conflict should fail naming the path: %v", res)
	}

	if b := paths(src); strings.Contains(b, "only-branch.md") {
		t.Fatalf("a conflicting merge applied something: %s", b)
	}

	// Reset takes the branch back to the source: its own documents are gone, the source's are there.
	if res := run("/databases/"+br+"/reset", "k-reset-0001", map[string]any{}); res["state"] != "succeeded" {
		t.Fatalf("reset: %v", res)
	}

	if b := paths(br); strings.Contains(b, "only-branch.md") || !strings.Contains(b, "from-source.md") || !strings.Contains(b, "clash.md") {
		t.Fatalf("the branch after a reset: %s", b)
	}

	// The reset cut the branch afresh from the source, and that is its fork point now. The source
	// moves on and the branch is written again: back to the fork loses the branch's write and does
	// not see the source's new document, which a reset to the source as it is does.
	put(src, "late.md", "# Late\n")
	put(br, "again.md", "# Again\n")

	if res := run("/databases/"+br+"/reset", "k-reset-0002", map[string]any{"to_fork": true}); res["state"] != "succeeded" {
		t.Fatalf("reset to the fork: %v", res)
	}

	if b := paths(br); strings.Contains(b, "again.md") || strings.Contains(b, "late.md") || !strings.Contains(b, "from-source.md") {
		t.Fatalf("the branch after a reset to its fork: %s", b)
	}

	if res := run("/databases/"+br+"/reset", "k-reset-0003", map[string]any{}); res["state"] != "succeeded" {
		t.Fatalf("reset to the source: %v", res)
	}

	if b := paths(br); !strings.Contains(b, "late.md") {
		t.Fatalf("the branch after a reset to its source: %s", b)
	}

	// The source took none of that, and was never left held.
	if in, _ := a.Store.GetInstance(context.Background(), ids.DatabaseID(src)); in.Hold != "" {
		t.Fatalf("the source is still held: %+v", in)
	}

	if in, _ := a.Store.GetInstance(context.Background(), ids.DatabaseID(br)); in.Hold != "" {
		t.Fatalf("the branch is still held: %+v", in)
	}
}

// A protected database takes no write from a caller, and still takes a merge: that is how it changes.
// Against the real mq-db, so the reader's key is shown to be refused by the instance itself.
func TestRealMqdbProtectedDatabaseChangesByMerge(t *testing.T) {
	bin := mqdbBin(t)

	if out, err := exec.Command(bin, "branch", "merge", "--help").CombinedOutput(); err != nil || !strings.Contains(string(out), "--json") {
		t.Skipf("this mq-db has no branch merge --json: %s", out)
	}
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, ArchiveEvery: 100 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]any{"name": "prod", "config": map[string]any{"protected": true}})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	src := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")

	send := func(method, id, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+"/v1/databases/"+id+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)

		return res.StatusCode, string(b)
	}
	paths := func(id string) string {
		t.Helper()

		code, body := send("POST", id, "/sql", `{"query":"SELECT path FROM documents ORDER BY path"}`)
		if code != 200 {
			t.Fatalf("paths of %s: %d %s", id, code, body)
		}

		return body
	}

	// Nothing gets in directly: not a document, not a statement that changes anything, not a delete.
	if code, body := send("PUT", src, "/documents", `{"path":"direct.md","content":"# Direct\n"}`); code != 403 || !strings.Contains(body, "database-protected") {
		t.Fatalf("put to a protected database: %d %s", code, body)
	}

	if code, body := send("POST", src, "/sql", `{"query":"CREATE TABLE sneaky (n INTEGER)"}`); code == 200 {
		t.Fatalf("a statement that changes things ran: %s", body)
	}

	if code, body := send("POST", src, "/sql", `{"query":"DELETE FROM documents"}`); code == 200 && strings.Contains(body, `"changes":`) && !strings.Contains(body, `"changes":0`) {
		t.Fatalf("a delete ran: %s", body)
	}

	if b := paths(src); strings.Contains(b, "direct.md") {
		t.Fatalf("the document got in: %s", b)
	}

	if code, _ := callKey(t, a, "DELETE", "/databases/"+src, tok, "k-delete-0001", nil); code != 409 {
		t.Fatalf("delete a protected database: %d", code)
	}

	// A branch is not protected: it is written, then merged, and that changes the protected database.
	code, bop := callKey(t, a, "POST", "/databases/"+src+"/branches", tok, "k-branch-0001", map[string]any{"name": "change"})
	if code != 202 || waitOp(t, a, tok, bop)["state"] != "succeeded" {
		t.Fatalf("branch: %d %v", code, bop)
	}
	br := strings.TrimPrefix(fmt.Sprint(bop["resource"]), "databases/")

	if code, body := send("PUT", br, "/documents", `{"path":"reviewed.md","content":"# Reviewed\n"}`); code != 200 && code != 201 {
		t.Fatalf("put to the branch: %d %s", code, body)
	}

	code, mop := callKey(t, a, "POST", "/databases/"+br+"/merge", tok, "k-merge-0001", nil)
	if code != 202 || waitOp(t, a, tok, mop)["state"] != "succeeded" {
		t.Fatalf("merge into a protected database: %d %v", code, mop)
	}

	if b := paths(src); !strings.Contains(b, "reviewed.md") || strings.Contains(b, "direct.md") {
		t.Fatalf("the protected database after the merge: %s", b)
	}

	// Still protected afterwards, and writable once protection is turned off.
	if code, _ := send("PUT", src, "/documents", `{"path":"direct.md","content":"# Direct\n"}`); code != 403 {
		t.Fatalf("put after the merge: %d", code)
	}
	_, etag := callKey(t, a, "GET", "/databases/"+src, tok, "", nil)

	req := httptest.NewRequest("PATCH", "/v1/databases/"+src, strings.NewReader(`{"config":{"protected":false}}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", fmt.Sprint(etag["etag"]))
	req.Header.Set("Idempotency-Key", "k-unprotect-0001")
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, req)

	if rec.Code != 202 {
		t.Fatalf("unprotect: %d %s", rec.Code, rec.Body)
	}
	var uop map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &uop)

	if waitOp(t, a, tok, uop)["state"] != "succeeded" {
		t.Fatalf("unprotect operation: %v", uop)
	}

	if code, body := send("PUT", src, "/documents", `{"path":"direct.md","content":"# Direct\n"}`); code != 200 && code != 201 {
		t.Fatalf("put after protection was turned off: %d %s", code, body)
	}
}

// A replicated database is branched like any other, goes on being copied off its host, and is not
// moved while the branch reads its pages there. A takeover makes the branch due.
func TestRealMqdbBranchOfAReplicatedDatabase(t *testing.T) {
	bin := mqdbBin(t)

	if out, err := exec.Command(bin, "branch", "--help").CombinedOutput(); err != nil {
		t.Skipf("this mq-db has no branch command: %s", out)
	}
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, BackupURL: "file:" + t.TempDir(), ArchiveEvery: 100 * time.Millisecond})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	tok := signupVerified(t, a, dir)

	code, op := callKey(t, a, "POST", "/databases", tok, "k-create-0001", map[string]any{"name": "docs", "config": map[string]any{"replicated": true}})
	if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, op)
	}
	src := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	sql := func(id, stmt string) string {
		t.Helper()

		code, body, _ := query(t, srv.URL, tok, "/v1/databases/"+id+"/sql", fmt.Sprintf(`{"query":%q}`, stmt))
		if code != 200 {
			t.Fatalf("%s: %d %s", stmt, code, body)
		}

		return body
	}
	copiedAfter := func(since time.Time) {
		t.Helper()

		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			in, err := a.Store.GetInstance(ctx, ids.DatabaseID(src))
			if err != nil {
				t.Fatal(err)
			}

			if in.ReplicatedAt != nil && in.ReplicatedAt.After(since) {
				return
			}

			if time.Now().After(deadline) {
				t.Fatalf("not copied since %v: %v", since, in.ReplicatedAt)
			}
		}
	}
	sql(src, "CREATE TABLE notes (n INTEGER)")
	sql(src, "INSERT INTO notes VALUES (1)")
	copiedAfter(time.Time{})

	code, bop := callKey(t, a, "POST", "/databases/"+src+"/branches", tok, "k-branch-0001", map[string]any{"name": "pr-1"})
	if code != 202 || waitOp(t, a, tok, bop)["state"] != "succeeded" {
		t.Fatalf("branch: %d %v", code, bop)
	}
	br := strings.TrimPrefix(fmt.Sprint(bop["resource"]), "databases/")

	if in, _ := a.Store.GetInstance(ctx, ids.DatabaseID(br)); in.CowOf != ids.DatabaseID(src) {
		t.Fatalf("not sharing pages: %+v", in)
	}

	since := time.Now()
	sql(src, "INSERT INTO notes VALUES (2)")
	sql(br, "INSERT INTO notes VALUES (3)")
	copiedAfter(since)

	if b := sql(br, "SELECT sum(n) AS s FROM notes"); !strings.Contains(b, `"s":4`) {
		t.Fatalf("the branch: %s", b)
	}

	for _, id := range []string{src, br} {
		if _, err := app.Move(ctx, a.Store, ids.DatabaseID(id), "", time.Now()); err == nil || !strings.Contains(err.Error(), "branch") {
			t.Fatalf("move with a branch: %v", err)
		}
	}

	// What takeover does to the branches, without a second agent to take over to.
	n, err := a.Store.ExpireBranchesOf(ctx, ids.DatabaseID(src), time.Now())
	if err != nil || n != 1 {
		t.Fatalf("expired: %d %v", n, err)
	}

	due, err := a.Store.ListExpiredBranches(ctx, time.Now().Add(time.Second), 10)
	if err != nil || len(due) != 1 || due[0].ID != ids.DatabaseID(br) {
		t.Fatalf("due: %+v %v", due, err)
	}
}

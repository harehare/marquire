package app_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/agent"
	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func TestRolesAreChecked(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	if _, err := app.Open(context.Background(), app.Settings{DataDir: t.TempDir(), Role: "gatway"}, log); err == nil || !strings.Contains(err.Error(), "not a role") {
		t.Fatalf("an unknown role: %v", err)
	}
	// It would otherwise make secrets of its own, and refuse every token.
	if _, err := app.Open(context.Background(), app.Settings{DataDir: t.TempDir(), Role: app.RoleGateway}, log); err == nil || !strings.Contains(err.Error(), "MARQUIRE_TOKEN_PEPPER") {
		t.Fatalf("a gateway without the secrets: %v", err)
	}
}

// The control plane and a gateway as two parts of one service: each serves its own, and with the
// control plane gone queries go on and a stopped database still starts.
func TestRealMqdbGatewayOutlivesTheControlPlane(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")
	run := func(f func(context.Context)) func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f(ctx) }()

		return func() { cancel(); <-done }
	}

	s := app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin, AgentToken: "role-test-agent-token"}
	s.Role = app.RoleControl
	control := open(t, s)
	controlSrv := httptest.NewServer(control.Handler)
	stopControl := run(control.RunJobs)

	s.Role = app.RoleGateway
	gw := open(t, s)
	defer gw.Close()
	gwSrv := httptest.NewServer(gw.Handler)
	defer gwSrv.Close()
	defer run(gw.RunJobs)()

	bins, err := app.Binaries(bin)
	if err != nil {
		t.Fatal(err)
	}
	// The control plane first, so that the agent has to move when it goes.
	defer run(func(ctx context.Context) {
		_ = agent.New(agent.Config{ID: "a", Dir: t.TempDir(), Binaries: bins,
			Control: &agentapi.Client{Base: controlSrv.URL + "," + gwSrv.URL, Token: s.AgentToken}}).Run(ctx)
	})()

	tok := signupVerified(t, control, dir)
	code, op := callKey(t, control, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if done := waitOp(t, control, tok, op); code != 202 || done["state"] != "succeeded" {
		t.Fatalf("create: %d %v", code, done)
	}
	id := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")
	doc := map[string]string{"path": "a.md", "content": "# hello\n"}

	for name, c := range map[string]struct {
		a            *app.App
		method, path string
		body         any
		want         int
	}{
		"documents at the control plane": {control, "PUT", "/databases/" + id + "/documents", doc, 421},
		"the API at a gateway":           {gw, "GET", "/databases", nil, 421},
		"documents at a gateway":         {gw, "PUT", "/databases/" + id + "/documents", doc, 200},
	} {
		if code, b := call(t, c.a.Handler, c.method, c.path, tok, c.body); code != c.want {
			t.Errorf("%s: %d %s, want %d", name, code, b, c.want)
		}
	}

	// MCP is the control plane's, and still reaches the documents from within.
	mcp := func() string {
		req, _ := http.NewRequest("POST", controlSrv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_document","arguments":{"database":"docs","path":"a.md"}}}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)

		return string(b)
	}
	if got := mcp(); !strings.Contains(got, "hello") {
		t.Fatalf("mcp: %s", got)
	}

	const sql = `{"query":"SELECT path FROM documents"}`
	ask := func() (int, string, http.Header) { return query(t, gwSrv.URL, tok, "/v1/databases/"+id+"/sql", sql) }

	// The control plane goes.
	stopControl()
	controlSrv.CloseClientConnections()
	controlSrv.Close()

	if err := control.Close(); err != nil {
		t.Fatal(err)
	}

	if code, b, _ := ask(); code != 200 || !strings.Contains(b, "a.md") {
		t.Fatalf("a running database: %d %s", code, b)
	}

	// Stopped, as scaling to zero does it, and started again by a query.
	if err := gw.Store.SetInstanceRun(context.Background(), ids.DatabaseID(id), store.RunStopped, time.Now()); err != nil {
		t.Fatal(err)
	}

	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		in, err := gw.Store.GetInstance(context.Background(), ids.DatabaseID(id))
		if err != nil {
			t.Fatal(err)
		}

		if in.Phase == store.PhaseStopped {
			break
		}

		if time.Now().After(end) {
			t.Fatalf("not stopped: %+v", in.Phase)
		}
	}

	if code, b, h := ask(); code != 200 || !strings.Contains(b, "a.md") || h.Get("X-Marquire-Cold-Start") != "true" {
		t.Fatalf("a stopped database: %d %s %v", code, b, h)
	}
}

// A service that ran as one process, split: its agent goes on as a process of its own, under the
// name and in the directory it had, and the databases are there.
func TestRealMqdbSplittingOneProcess(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")
	// Each run gets its own server; what start returns stops it all.
	start := func(s app.Settings, withAgent bool) (*app.App, *httptest.Server, func()) {
		a := open(t, s)
		srv := httptest.NewServer(a.Handler)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{}, 2)

		go func() { a.RunJobs(ctx); done <- struct{}{} }()
		go func() {
			if withAgent {
				_ = a.RunAgent(ctx, srv.URL)
			}
			done <- struct{}{}
		}()

		return a, srv, func() {
			cancel()
			<-done
			<-done
			srv.CloseClientConnections()
			srv.Close()
			_ = a.Close()
		}
	}
	s := app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin}
	one, _, stopOne := start(s, true)

	tok := signupVerified(t, one, dir)
	_, op := callKey(t, one, "POST", "/databases", tok, "k-create-0001", map[string]string{"name": "docs"})
	if done := waitOp(t, one, tok, op); done["state"] != "succeeded" {
		t.Fatalf("create: %v", done)
	}
	id := strings.TrimPrefix(fmt.Sprint(op["resource"]), "databases/")

	if code, b := call(t, one.Handler, "PUT", "/databases/"+id+"/documents", tok, map[string]string{"path": "a.md", "content": "# hello\n"}); code != 200 {
		t.Fatalf("put: %d %s", code, b)
	}
	stopOne()

	s.Role = app.RoleControl
	control, controlSrv, stopControl := start(s, true) // it runs no agent all the same
	defer stopControl()
	s.Role = app.RoleGateway
	_, gwSrv, stopGateway := start(s, true)
	defer stopGateway()

	token, err := os.ReadFile(filepath.Join(dir, "agent-token"))
	if err != nil {
		t.Fatal(err)
	}
	bins, err := app.Binaries(bin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = agent.New(agent.Config{ID: "local", Dir: filepath.Join(dir, "agent"), Binaries: bins,
			Control: &agentapi.Client{Base: gwSrv.URL + "," + controlSrv.URL, Token: string(token)}}).Run(ctx)
	}()
	defer func() { cancel(); <-done }()

	for end := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		code, b, _ := query(t, gwSrv.URL, tok, "/v1/databases/"+id+"/sql", `{"query":"SELECT path FROM documents"}`)
		if code == 200 && strings.Contains(b, "a.md") {
			break
		}

		if time.Now().After(end) {
			t.Fatalf("after the split: %d %s", code, b)
		}
	}

	_, op = callKey(t, control, "POST", "/databases", tok, "k-create-0002", map[string]string{"name": "more"})
	if done := waitOp(t, control, tok, op); done["state"] != "succeeded" {
		t.Fatalf("create after the split: %v", done)
	}
}

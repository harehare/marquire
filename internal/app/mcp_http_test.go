package app_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/app"
)

// The remote MCP server authenticates like the API and offers the same tools as stdio. It needs
// no mq-db: nothing here queries a database.
func TestMCPOverHTTP(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + t.TempDir()})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	tok := signupVerified(t, a, dir)

	send := func(method, query, token, body string, hdr ...string) (int, string) {
		t.Helper()

		req, _ := http.NewRequest(method, srv.URL+"/mcp"+query, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}

		for i := 0; i+1 < len(hdr); i += 2 {
			if hdr[i] == "" {
				continue
			}

			req.Header.Set(hdr[i], hdr[i+1])
		}

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)

		return res.StatusCode, string(b)
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	tools := func(query string) string {
		t.Helper()
		code, body := send("POST", query, tok, list)

		var m struct {
			Result struct{ Tools []struct{ Name string } }
		}
		if err := json.Unmarshal([]byte(body), &m); err != nil || code != 200 {
			t.Fatalf("%d %s %v", code, body, err)
		}

		if strings.Contains(body, `"required":null`) {
			t.Fatalf("clients reject a null required list: %s", body)
		}
		var names []string

		for _, x := range m.Result.Tools {
			names = append(names, x.Name)
		}

		return strings.Join(names, ",")
	}

	if got := tools(""); got != "list_databases,list_documents,search,read_document,document_history,list_branches,diff_branch,query_sql" {
		t.Fatalf("read-only tools: %s", got)
	}

	if got := tools("?write=true"); !strings.Contains(got, "put_document") {
		t.Fatalf("with write: %s", got)
	}

	code, body := send("POST", "", tok, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_databases"}}`)
	if code != 200 || strings.Contains(body, `"isError":true`) {
		t.Fatalf("list_databases: %d %s", code, body)
	}

	code, body = send("POST", "", tok, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"put_document","arguments":{"database":"x","path":"a.md"}}}`)
	if code != 200 || !strings.Contains(body, "?write=true") {
		t.Fatalf("write without opting in: %d %s", code, body)
	}

	if code, _ := send("POST", "", tok, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != 202 {
		t.Fatalf("notification: %d", code)
	}

	for name, c := range map[string]struct {
		want              int
		method, token     string
		header, headerVal string
	}{
		"no token":       {401, "POST", "", "", ""},
		"wrong token":    {401, "POST", "mqr_aaaaaaaa_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", ""},
		"foreign origin": {403, "POST", tok, "Origin", "https://evil.example"},
		"own origin":     {200, "POST", tok, "Origin", srv.URL},
		"no stream":      {405, "GET", tok, "", ""},
		"future version": {400, "POST", tok, "MCP-Protocol-Version", "2099-01-01"},
	} {
		if code, body := send(c.method, "", c.token, list, c.header, c.headerVal); code != c.want {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}

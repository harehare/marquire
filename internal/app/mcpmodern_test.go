package app_test

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/app"
)

// /mcp answers the revision without a handshake, and the older ones as before.
func TestMCPWithoutHandshake(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + t.TempDir()})
	defer a.Close()

	token := signupVerified(t, a, dir)
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

	send := func(body string, headers map[string]string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		a.Handler.ServeHTTP(rec, req)
		b, _ := io.ReadAll(rec.Body)
		var out map[string]any
		_ = json.Unmarshal(b, &out)

		return rec.Code, out
	}
	head := func(method, name string) map[string]string {
		h := map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": method}
		if name != "" {
			h["Mcp-Name"] = name
		}

		return h
	}
	msg := func(method, params string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{` + params + `}}`
	}
	result := func(m map[string]any) map[string]any { r, _ := m["result"].(map[string]any); return r }
	code := func(m map[string]any) float64 {
		e, _ := m["error"].(map[string]any)
		c, _ := e["code"].(float64)

		return c
	}

	status, out := send(msg("server/discover", meta), head("server/discover", ""))
	if r := result(out); status != 200 || r["resultType"] != "complete" || r["cacheScope"] != "private" || r["ttlMs"] == nil || r["supportedVersions"] == nil {
		t.Fatalf("discover: %d %v", status, out)
	}

	status, out = send(msg("tools/list", meta), head("tools/list", ""))
	if r := result(out); status != 200 || r["resultType"] != "complete" || r["ttlMs"] == nil || len(r["tools"].([]any)) != 7 {
		t.Fatalf("tools: %d %v", status, out)
	}

	status, out = send(msg("tools/call", `"name":"list_databases",`+meta), head("tools/call", "list_databases"))
	if r := result(out); status != 200 || r["resultType"] != "complete" || r["content"] == nil || r["isError"] != nil {
		t.Fatalf("call: %d %v", status, out)
	}

	for what, c := range map[string]struct {
		body    string
		headers map[string]string
		status  int
		code    float64
	}{
		"another name in the header": {msg("tools/call", `"name":"list_databases",`+meta), head("tools/call", "search"), 400, -32020},
		"no method header":           {msg("tools/list", meta), map[string]string{"MCP-Protocol-Version": "2026-07-28"}, 400, -32020},
		"a newer revision":           {msg("tools/list", strings.Replace(meta, "2026-07-28", "2030-01-01", 1)), head("tools/list", ""), 400, -32022},
		"no capabilities":            {msg("tools/list", `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`), head("tools/list", ""), 400, -32602},
		"a header and no _meta":      {msg("tools/list", ""), head("tools/list", ""), 400, -32602},
		"no handshake in it":         {msg("initialize", meta), head("initialize", ""), 404, -32601},
		"a tool that is not there":   {msg("tools/call", `"name":"put_document",`+meta), head("tools/call", "put_document"), 200, -32602},
	} {
		if status, out := send(c.body, c.headers); status != c.status || code(out) != c.code {
			t.Errorf("%s: %d %v", what, status, out)
		}
	}

	status, out = send(msg("initialize", `"protocolVersion":"2025-06-18"`), nil)
	if r := result(out); status != 200 || r["protocolVersion"] != "2025-06-18" || r["resultType"] != nil {
		t.Fatalf("initialize: %d %v", status, out)
	}

	status, out = send(msg("tools/list", ""), map[string]string{"MCP-Protocol-Version": "2025-06-18"})
	if status != 200 || result(out)["tools"] == nil {
		t.Fatalf("older tools: %d %v", status, out)
	}
}

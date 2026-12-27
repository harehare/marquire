package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
)

type mcpPeer struct {
	t          *testing.T
	url, token string
	id         int
}

func (p *mcpPeer) call(method string, params any) map[string]any {
	p.t.Helper()
	p.id++

	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": p.id, "method": method, "params": params})
	req, _ := http.NewRequest("POST", p.url, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+p.token)

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer res.Body.Close()

	var m map[string]any
	if err := json.NewDecoder(res.Body).Decode(&m); err != nil || res.StatusCode != 200 {
		p.t.Fatalf("%s: %d %v", method, res.StatusCode, err)
	}

	return m
}

// tool calls a tool and returns its text and whether it reported an error.
func (p *mcpPeer) tool(name string, args map[string]any) (string, bool) {
	p.t.Helper()
	m := p.call("tools/call", map[string]any{"name": name, "arguments": args})

	res, ok := m["result"].(map[string]any)
	if !ok {
		p.t.Fatalf("%v", m)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	isErr, _ := res["isError"].(bool)

	return text, isErr
}

func TestMCPServer(t *testing.T) {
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

	code, op := callKey(t, a, "POST", "/databases", tok, "k-mcp-0001", map[string]string{"name": "notes"})
	if code != 202 {
		t.Fatalf("create: %d %v", code, op)
	}

	if got := waitOp(t, a, tok, op); got["state"] != "succeeded" {
		t.Fatalf("%v", got)
	}

	c := client.New(srv.URL, tok)
	if _, err := c.ImportFiles(ctx, filepath.Base(fmt.Sprint(op["resource"])), []client.File{
		{Path: "a/one.md", Content: []byte("# One\n\nThe zebra crossing.\n\n- a\n- b\n\n```sh\nls\n```\n")},
		{Path: "b/two.md", Content: []byte("# Two\n\nNothing here.\n")},
		{Path: "c/long.md", Content: []byte("Preface.\n\n# 配備\n\nintro\n\n## Steps\n\nfirst\n\n## Steps\n\n```sh\n# 配備\n## Steps\n```\n\n### Undo\n\n| do | then |\n| --- | --- |\n| restore the okapi | wait |\n\n## After\n\nrest\n")},
	}); err != nil {
		t.Fatal(err)
	}

	// Read-only by default.
	p := &mcpPeer{t: t, url: srv.URL + "/mcp", token: tok}

	init := p.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t"}})
	if init["result"].(map[string]any)["serverInfo"].(map[string]any)["name"] != "marquire" {
		t.Fatalf("%v", init)
	}

	names := func(m map[string]any) string {
		var n []string
		for _, x := range m["result"].(map[string]any)["tools"].([]any) {
			n = append(n, x.(map[string]any)["name"].(string))
		}

		return strings.Join(n, ",")
	}
	if got := names(p.call("tools/list", nil)); got != "list_databases,list_documents,search,read_document,document_history,list_branches,diff_branch,query_sql" {
		t.Fatalf("tools = %s", got)
	}

	if txt, isErr := p.tool("list_databases", nil); isErr || !strings.Contains(txt, `"notes"`) {
		t.Fatalf("%s %v", txt, isErr)
	}

	if txt, isErr := p.tool("list_documents", map[string]any{"database": "notes", "prefix": "a/"}); isErr || !strings.Contains(txt, "a/one.md") || strings.Contains(txt, "b/two.md") {
		t.Fatalf("%s %v", txt, isErr)
	}

	if txt, isErr := p.tool("search", map[string]any{"database": "notes", "query": "zebra"}); isErr || !strings.Contains(txt, "a/one.md") {
		t.Fatalf("%s %v", txt, isErr)
	}

	// Without a database, all of them.
	if txt, isErr := p.tool("search", map[string]any{"query": "zebra"}); isErr || !strings.Contains(txt, "a/one.md") || !strings.Contains(txt, `"name": "notes"`) {
		t.Fatalf("%s %v", txt, isErr)
	}

	if txt, isErr := p.tool("read_document", map[string]any{"database": "notes", "path": "a/one.md"}); isErr || txt != "# One\n\nThe zebra crossing.\n\n- a\n- b\n\n```sh\nls\n```\n" {
		t.Fatalf("%s %v", txt, isErr)
	}

	// A match says which section it is in, and that section can be read alone.
	for query, section := range map[string]string{"okapi": "配備/steps-2/undo", "Preface": ""} {
		txt, isErr := p.tool("search", map[string]any{"database": "notes", "query": query})

		var hits []client.SearchHit
		if err := json.Unmarshal([]byte(txt), &hits); isErr || err != nil || len(hits) != 1 || hits[0].Section != section {
			t.Fatalf("search %s: %s %v", query, txt, err)
		}
	}

	for section, want := range map[string]string{
		"配備/steps":        "## Steps\n\nfirst\n",
		"配備/steps-2":      "## Steps\n\n```sh\n# 配備\n## Steps\n```\n\n### Undo\n\n| do | then |\n| --- | --- |\n| restore the okapi | wait |\n",
		"配備/steps-2/undo": "### Undo\n\n| do | then |\n| --- | --- |\n| restore the okapi | wait |\n",
		"配備/after":        "## After\n\nrest\n",
	} {
		if txt, isErr := p.tool("read_document", map[string]any{"database": "notes", "path": "c/long.md", "section": section}); isErr || txt != want {
			t.Errorf("section %s: %q %v, want %q", section, txt, isErr, want)
		}
	}

	for _, args := range []map[string]any{{"path": "c/long.md", "section": "nope"}, {"path": "nope.md", "section": "配備"}} {
		args["database"] = "notes"
		if txt, isErr := p.tool("read_document", args); !isErr || !strings.Contains(txt, "no section") {
			t.Errorf("%v: %q %v", args, txt, isErr)
		}
	}

	if _, isErr := p.tool("read_document", map[string]any{"database": "notes", "path": "nope.md"}); !isErr {
		t.Fatal("a missing document should be an error")
	}

	for _, w := range []string{"put_document", "delete_document", "restore_document"} {
		if txt, isErr := p.tool(w, map[string]any{"database": "notes", "path": "x.md", "content": "x"}); !isErr || !strings.Contains(txt, "?write=true") {
			t.Fatalf("%s must be refused without write=true: %s", w, txt)
		}
	}

	// SQL reads without write=true. The token here may write, so it is the database that refuses.
	if txt, isErr := p.tool("query_sql", map[string]any{"database": "notes", "query": "SELECT path FROM documents ORDER BY path"}); isErr || !strings.Contains(txt, "a/one.md") {
		t.Fatalf("a read: %s", txt)
	}

	for _, q := range []string{"DELETE FROM documents", "CREATE TABLE t (n INTEGER)", "WITH d AS (SELECT 1) DELETE FROM documents"} {
		if txt, isErr := p.tool("query_sql", map[string]any{"database": "notes", "query": q}); !isErr {
			t.Errorf("%s ran without write=true: %s", q, txt)
		}
	}

	// mq-db runs the first statement and leaves the rest.
	p.tool("query_sql", map[string]any{"database": "notes", "query": "SELECT 1; DELETE FROM documents"})

	if txt, _ := p.tool("query_sql", map[string]any{"database": "notes", "query": "SELECT count(*) AS n FROM documents"}); !strings.Contains(strings.ReplaceAll(txt, " ", ""), `"n":3`) {
		t.Fatalf("a document is gone: %s", txt)
	}

	if m := p.call("nope", nil); m["error"] == nil {
		t.Fatalf("unknown method: %v", m)
	}

	// With write=true and a pinned database, the database argument is not needed.
	w := &mcpPeer{t: t, url: srv.URL + "/mcp?db=notes&write=true", token: tok}
	if _, isErr := w.tool("put_document", map[string]any{"path": "c/three.md", "content": "# Three\n\nA giraffe.\n"}); isErr {
		t.Fatal("put failed")
	}

	if txt, isErr := w.tool("query_sql", map[string]any{"query": "CREATE TABLE t (n INTEGER)"}); isErr {
		t.Fatalf("SQL with write=true: %s", txt)
	}

	if txt, _ := w.tool("search", map[string]any{"query": "giraffe"}); !strings.Contains(txt, "c/three.md") {
		t.Fatalf("%s", txt)
	}

	if _, isErr := w.tool("delete_document", map[string]any{"path": "c/three.md"}); isErr {
		t.Fatal("delete failed")
	}

	if txt, _ := w.tool("search", map[string]any{"query": "giraffe"}); strings.Contains(txt, "c/three.md") {
		t.Fatalf("not deleted: %s", txt)
	}

	// With history on, an assistant can undo what it did.
	if txt, isErr := w.tool("document_history", nil); isErr || !strings.Contains(txt, "document history is on") {
		t.Fatalf("without history: %s %v", txt, isErr)
	}
	on := true

	d, err := c.FindDatabase(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.UpdateDatabase(ctx, d.ID, client.DatabasePatch{Config: &client.DatabaseConfig{DocumentHistory: &on}}); err != nil {
		t.Fatal(err)
	}

	for _, content := range []string{"# Good\n\nThe *walrus*.\n", "# Oops\n"} {
		if txt, isErr := w.tool("put_document", map[string]any{"path": "h.md", "content": content}); isErr {
			t.Fatal(txt)
		}
	}

	txt, _ := w.tool("document_history", map[string]any{"path": "h.md"})

	var vs []client.DocumentVersion
	if err := json.Unmarshal([]byte(txt), &vs); err != nil || len(vs) != 2 {
		t.Fatalf("%s %v", txt, err)
	}

	// Reading them takes no write=true, putting one back does.
	good := map[string]any{"database": "notes", "path": "h.md", "version": vs[1].Version}
	if txt, isErr := p.tool("read_document", good); isErr || txt != "# Good\n\nThe *walrus*.\n" {
		t.Fatalf("%q %v", txt, isErr)
	}

	if txt, isErr := p.tool("restore_document", good); !isErr || !strings.Contains(txt, "?write=true") {
		t.Fatalf("restored without write=true: %s", txt)
	}

	if txt, isErr := w.tool("restore_document", good); isErr {
		t.Fatal(txt)
	}

	if _, isErr := w.tool("delete_document", map[string]any{"path": "h.md"}); isErr {
		t.Fatal("delete failed")
	}

	if txt, _ := w.tool("document_history", nil); !strings.Contains(txt, "h.md") {
		t.Fatalf("deleted: %s", txt)
	}

	if txt, isErr := w.tool("restore_document", map[string]any{"path": "h.md"}); isErr {
		t.Fatal(txt)
	}

	if txt, isErr := w.tool("read_document", map[string]any{"path": "h.md"}); isErr || !strings.Contains(txt, "walrus") {
		t.Fatalf("%s %v", txt, isErr)
	}
}

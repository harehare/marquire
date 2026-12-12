package app_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/mcpserver"
)

type mcpPeer struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Reader
	id  int
}

func (p *mcpPeer) call(method string, params any) map[string]any {
	p.t.Helper()
	p.id++

	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": p.id, "method": method, "params": params})
	if _, err := p.in.Write(append(b, '\n')); err != nil {
		p.t.Fatal(err)
	}

	line, err := p.out.ReadBytes('\n')
	if err != nil {
		p.t.Fatal(err)
	}

	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		p.t.Fatalf("%s: %v", line, err)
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

func startMCP(t *testing.T, c *client.Client, o mcpserver.Options) *mcpPeer {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(1)
	go func() { defer wg.Done(); _ = mcpserver.New(c, o).Serve(ctx, inR, outW); outW.Close() }()
	t.Cleanup(func() { inW.Close(); cancel(); wg.Wait() })

	return &mcpPeer{t: t, in: inW, out: bufio.NewReader(outR)}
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
		{Path: "a/one.md", Content: []byte("# One\n\nThe zebra crossing.\n")},
		{Path: "b/two.md", Content: []byte("# Two\n\nNothing here.\n")},
	}); err != nil {
		t.Fatal(err)
	}

	// Read-only by default.
	p := startMCP(t, c, mcpserver.Options{Version: "test"})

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
	if got := names(p.call("tools/list", nil)); got != "list_databases,list_documents,search,read_document" {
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

	if txt, isErr := p.tool("read_document", map[string]any{"database": "notes", "path": "a/one.md"}); isErr || !strings.Contains(txt, "zebra") {
		t.Fatalf("%s %v", txt, isErr)
	}

	if _, isErr := p.tool("read_document", map[string]any{"database": "notes", "path": "nope.md"}); !isErr {
		t.Fatal("a missing document should be an error")
	}

	for _, w := range []string{"put_document", "delete_document", "query_sql"} {
		if txt, isErr := p.tool(w, map[string]any{"database": "notes", "path": "x.md", "content": "x", "query": "DELETE FROM documents"}); !isErr || !strings.Contains(txt, "-write") {
			t.Fatalf("%s must be refused without -write: %s", w, txt)
		}
	}

	if m := p.call("nope", nil); m["error"] == nil {
		t.Fatalf("unknown method: %v", m)
	}

	// With -write and a pinned database, the database argument is not needed.
	w := startMCP(t, c, mcpserver.Options{Database: "notes", Write: true})
	if _, isErr := w.tool("put_document", map[string]any{"path": "c/three.md", "content": "# Three\n\nA giraffe.\n"}); isErr {
		t.Fatal("put failed")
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
}

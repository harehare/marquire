package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/app"
)

// An assistant makes a branch over MCP, writes to it and says what differs; the database itself is
// not written to, and a pinned server reaches no other database through the branch argument.
func TestRealMqdbMCPBranch(t *testing.T) {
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

	for _, name := range []string{"docs", "other"} {
		code, op := callKey(t, a, "POST", "/databases", tok, "k-create-"+name, map[string]string{"name": name})
		if code != 202 || waitOp(t, a, tok, op)["state"] != "succeeded" {
			t.Fatalf("create: %d %v", code, op)
		}
	}

	// call runs one tool and returns its text, and whether it was an error.
	call := func(query, tool string, args map[string]any) (string, bool) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
		req, _ := http.NewRequest("POST", srv.URL+"/mcp"+query, strings.NewReader(string(b)))
		req.Header.Set("Authorization", "Bearer "+tok)

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)

		var m struct {
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal(body, &m); err != nil || len(m.Result.Content) == 0 {
			t.Fatalf("%s: %d %s", tool, res.StatusCode, body)
		}

		return m.Result.Content[0].Text, m.Result.IsError
	}
	ok := func(query, tool string, args map[string]any) string {
		t.Helper()
		text, failed := call(query, tool, args)

		if failed {
			t.Fatalf("%s %v: %s", tool, args, text)
		}

		return text
	}
	refused := func(query, tool string, args map[string]any, why string) {
		t.Helper()

		if text, failed := call(query, tool, args); !failed || !strings.Contains(text, why) {
			t.Fatalf("%s %v: %q (error %v), want %q", tool, args, text, failed, why)
		}
	}
	const read, write = "?db=docs", "?db=docs&write=true"

	ok(write, "put_document", map[string]any{"path": "a.md", "content": "# A\n"})
	refused(read, "create_branch", map[string]any{"name": "try"}, "write=true")

	if out := ok(write, "create_branch", map[string]any{"name": "try"}); !strings.Contains(out, "try") {
		t.Fatalf("create_branch: %s", out)
	}

	if out := ok(read, "list_branches", nil); !strings.Contains(out, `"try"`) {
		t.Fatalf("list_branches: %s", out)
	}

	ok(write, "put_document", map[string]any{"path": "b.md", "content": "# B\n", "branch": "try"})

	if out := ok(read, "read_document", map[string]any{"path": "b.md", "branch": "try"}); !strings.Contains(out, "# B") {
		t.Fatalf("read on the branch: %s", out)
	}
	refused(read, "read_document", map[string]any{"path": "b.md"}, "no document")

	var diff struct {
		Added []struct{ Path string }
	}
	if out := ok(read, "diff_branch", map[string]any{"branch": "try"}); json.Unmarshal([]byte(out), &diff) != nil || len(diff.Added) != 1 || diff.Added[0].Path != "b.md" {
		t.Fatalf("diff_branch: %s", out)
	}

	if out := ok(read, "diff_branch", map[string]any{"branch": "try", "path": "b.md"}); !strings.Contains(out, `"# B"`) || !strings.Contains(out, `"+"`) {
		t.Fatalf("diff_branch of a document: %s", out)
	}

	// The branch argument takes only a branch of the database in hand.
	refused(write, "put_document", map[string]any{"path": "x.md", "content": "x", "branch": "other"}, "not a branch")
	refused("?db=other", "list_documents", map[string]any{"branch": "try"}, "not a branch")
	refused(read, "diff_branch", nil, "branch is required")

	// Without ?db= the database is named, and the branch still has to be one of it.
	ok("", "list_documents", map[string]any{"database": "docs", "branch": "try"})
	refused("", "list_documents", map[string]any{"database": "other", "branch": "try"}, "not a branch")

	// Nothing here merges.
	refused(write, "merge_branch", map[string]any{"branch": "try"}, fmt.Sprintf("unknown tool %q", "merge_branch"))
}

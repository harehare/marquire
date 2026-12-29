package checks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
	"time"
)

func TestResolve(t *testing.T) {
	known := map[string]bool{"a/a.md": true, "a/b.md": true, "a/my doc.md": true, "c.md": true, "sub/index.md": true, "README.md": true}

	for link, want := range map[string]struct {
		found string
		ok    bool
	}{
		"b.md": {"a/b.md", true}, "b": {"a/b.md", true}, "b.md#x": {"a/b.md", true}, "./b.md?x=1": {"a/b.md", true}, "my%20doc.md": {"a/my doc.md", true},
		"../c.md": {"c.md", true}, "/c.md": {"c.md", true}, "../sub/": {"sub/index.md", true}, "../": {"README.md", true}, "../../../c.md": {"c.md", true},
		"gone.md": {"", true}, "../gone.MD#x": {"", true}, "100%.md": {"", true},
		// Not to a document, or nothing that says it should be one.
		"https://e.com/x.md": {}, "mailto:a@b.c": {}, "//e.com/x.md": {}, "#here": {}, "": {}, "main.go": {}, "src/": {},
	} {
		if found, ok := resolve(link, "a/a.md", known); found != want.found || ok != want.ok {
			t.Errorf("%q: %q %v, want %+v", link, found, ok, want)
		}
	}
}

func run(t *testing.T, answers map[string]any, list ...store.Check) ([]store.Check, map[string]int, error) {
	t.Helper()
	asked := map[string]int{}
	r := &Runner{Now: time.Now, Read: func(_ context.Context, _ ids.OrgID, _ ids.DatabaseID, sql string) ([]byte, error) {
		asked[sql]++

		if err, ok := answers[sql].(error); ok {
			return nil, err
		}

		return json.Marshal(answers[sql])
	}}
	done, err := r.Run(t.Context(), "d", list)

	return done, asked, err
}

type row = map[string]any

func TestLinksOfDocuments(t *testing.T) {
	done, asked, err := run(t, map[string]any{
		pathsSQL: []row{{"path": "README.md"}, {"path": "a.md"}, {"path": "alone.md"}},
		linksSQL: []row{{"path": "README.md", "url": "a.md", "text": "a"}, {"path": "a.md", "url": "gone.md", "text": "g"}, {"path": "alone.md", "url": "alone.md", "text": "me"}},
	}, store.Check{ID: BrokenLinks}, store.Check{ID: Unlinked})
	if err != nil || len(done) != 2 {
		t.Fatal(done, err)
	}

	if c := done[0]; c.State != store.CheckFound || c.Found != 1 || c.Rows != `[{"path":"a.md","text":"g","url":"gone.md"}]` {
		t.Errorf("%+v", c)
	}

	if c := done[1]; c.Found != 1 || c.Rows != `[{"path":"alone.md"}]` {
		t.Errorf("%+v", c)
	}

	if asked[pathsSQL] != 1 || asked[linksSQL] != 1 {
		t.Errorf("asked twice: %v", asked)
	}
}

func TestResults(t *testing.T) {
	many := make([]row, 150)
	for i := range many {
		many[i] = row{"content": strings.Repeat("é", 2000)}
	}
	away := &Unavailable{Status: 503}
	done, _, err := run(t, map[string]any{"many": many, "none": []row{}, "bad": &SQLError{"no such table"}, "write": row{"ok": 1}, "away": away},
		store.Check{ID: "1", Query: "many"}, store.Check{ID: "2", Query: "none"}, store.Check{ID: "3", Query: "bad"}, store.Check{ID: "4", Query: "write"},
		store.Check{ID: "5"}, store.Check{ID: "6", Query: "away"}, store.Check{ID: "7", Query: "none"})

	if !errors.Is(err, away) || len(done) != 5 {
		t.Fatalf("%d %v", len(done), err)
	}
	var kept []row

	if err := json.Unmarshal([]byte(done[0].Rows), &kept); err != nil || done[0].Found != 150 || len(kept) == 0 || len(kept) > maxRows || len(done[0].Rows) > maxRowBytes+1000 {
		t.Errorf("%d %d %v", done[0].Found, len(kept), err)
	}

	for i, want := range []store.CheckState{store.CheckFound, store.CheckPassed, store.CheckFailed, store.CheckFailed, store.CheckFailed} {
		if done[i].State != want || want == store.CheckFailed && done[i].Detail == "" {
			t.Errorf("%d: %+v", i, done[i].CheckResult)
		}
	}
}

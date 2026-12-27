package app_test

import (
	"context"
	"errors"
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

func TestRealMqdbDocumentHistory(t *testing.T) {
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

	c := client.New(srv.URL, signupVerified(t, a, dir))

	db, err := c.CreateDatabaseWith(ctx, client.DatabaseSpec{Name: "docs"})
	if err != nil {
		t.Fatal(err)
	}

	ok := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	put := func(path, text string) { t.Helper(); ok(c.PutDocument(ctx, db.ID, path, text)) }
	kinds := func(path string) string {
		t.Helper()

		vs, err := c.DocumentVersions(ctx, db.ID, path)
		ok(err)

		var out []string
		for _, v := range vs {
			out = append(out, v.Kind)
		}

		return strings.Join(out, " ")
	}
	text := func(path string, i int) string {
		t.Helper()

		vs, err := c.DocumentVersions(ctx, db.ID, path)
		ok(err)

		s, err := c.ReadDocumentVersion(ctx, db.ID, path, vs[i].Version)
		ok(err)

		return s
	}
	status := func(err error) int {
		var e *client.Error
		if errors.As(err, &e) {
			return e.Status
		}

		return 0
	}
	set := func(cfg client.DatabaseConfig) {
		t.Helper()

		_, err := c.UpdateDatabase(ctx, db.ID, client.DatabasePatch{Config: &cfg})
		ok(err)
	}
	on, off := true, false

	put("a.md", "# A\n\nfirst\n")

	if got := kinds("a.md"); got != "" {
		t.Fatalf("kept without being asked: %s", got)
	}

	set(client.DatabaseConfig{DocumentHistory: &on})

	// The one from before is kept too, and what is sent is kept as it was sent. The odd characters
	// are what SQL, JSON and the cut into rows could spoil.
	second := "# A\n\nit's *second* [link](b.md) \\n % <&> " + strings.Repeat("日本🙂<'", 20_000) + "\n"
	put("a.md", second)
	put("a.md", second) // no change, no version
	put("a.md", "# A\n\nthird\n")

	if got := kinds("a.md"); got != "write write found" {
		t.Fatal(got)
	}

	if text("a.md", 1) != second || !strings.Contains(text("a.md", 2), "first") {
		t.Fatal("a version is not what was sent")
	}

	vs, err := c.DocumentVersions(ctx, db.ID, "a.md")
	ok(err)
	ok(c.RestoreDocument(ctx, db.ID, "a.md", vs[2].Version))

	if now, _, err := c.ReadDocument(ctx, db.ID, "a.md"); err != nil || !strings.Contains(now, "first") || kinds("a.md") != "restore write write found" {
		t.Fatalf("%q %v %s", now, err, kinds("a.md"))
	}

	// One in more than ten rows is put together in order.
	var long strings.Builder
	for i := range 9000 {
		fmt.Fprintf(&long, "Line %d of a document that is nearly as long as one may be, about here.\n\n", i)
	}
	put("long.md", long.String())

	if text("long.md", 0) != long.String() {
		t.Fatal("a long version is not what was sent")
	}

	// A deleted one comes back as it was.
	ok(c.DeleteDocument(ctx, db.ID, "a.md"))

	gone, err := c.DeletedDocuments(ctx, db.ID)
	if err != nil || len(gone) != 1 || gone[0].Path != "a.md" {
		t.Fatalf("%v %v", gone, err)
	}
	ok(c.RestoreDocument(ctx, db.ID, "a.md", ""))

	if gone, err = c.DeletedDocuments(ctx, db.ID); err != nil || len(gone) != 0 || kinds("a.md") != "restore delete restore write write found" {
		t.Fatalf("%v %v %s", gone, err, kinds("a.md"))
	}

	// What makes no sense makes no version.
	if err := c.RestoreDocument(ctx, db.ID, "a.md", ""); status(err) != 400 {
		t.Fatalf("a document that was not deleted: %v", err)
	}

	if err := c.RestoreDocument(ctx, db.ID, "a.md", "nope"); status(err) != 404 {
		t.Fatalf("an unknown version: %v", err)
	}

	if err := c.PutDocument(ctx, db.ID, "", "x"); status(err) != 400 || kinds("b.md") != "" {
		t.Fatalf("a refused document: %v", err)
	}
	_ = c.DeleteDocument(ctx, db.ID, "never.md")

	if got := kinds("never.md"); got != "" {
		t.Fatalf("a document that never was: %s", got)
	}

	// An import records its files too, and the same import again nothing.
	files := []client.File{{Path: "a.md", Content: []byte("# A\n\nimported\n")}}
	for i := range 120 {
		files = append(files, client.File{Path: fmt.Sprintf("in/%d.md", i), Content: fmt.Appendf(nil, "# %d\n", i)})
	}

	for range 2 {
		if res, err := c.ImportFiles(ctx, db.ID, files); err != nil || res.Imported != 121 {
			t.Fatalf("%+v %v", res, err)
		}
	}

	if got := kinds("in/119.md"); got != "write" || !strings.HasPrefix(kinds("a.md"), "write restore delete") {
		t.Fatalf("%s / %s", got, kinds("a.md"))
	}

	// Only the newest 20 are listed, and not many more are stored.
	for i := range 30 {
		put("many.md", fmt.Sprintf("# %d\n", i))
	}

	if n := len(strings.Fields(kinds("many.md"))); n != 20 {
		t.Fatalf("%d versions", n)
	}

	raw, err := c.SQL(ctx, db.ID, "SELECT COUNT(*) AS n FROM marquire_history WHERE path = 'many.md'")
	ok(err)

	if !strings.Contains(string(raw), `"n":2`) {
		t.Fatalf("stored: %s", raw)
	}

	// A token that may write keeps versions, and may neither stop that nor forget them.
	made, err := c.CreateToken(ctx, "writer", []string{"db:read", "db:write"}, 0, nil)
	ok(err)

	w := client.New(srv.URL, made.Secret)
	ok(w.PutDocument(ctx, db.ID, "w.md", "# W\n"))

	if got := kinds("w.md"); got != "write" {
		t.Fatal(got)
	}

	if err := w.ClearDocumentHistory(ctx, db.ID, "w.md"); status(err) != http.StatusForbidden {
		t.Fatalf("a writer clears: %v", err)
	}

	if _, err := w.UpdateDatabase(ctx, db.ID, client.DatabasePatch{Config: &client.DatabaseConfig{DocumentHistory: &off}}); status(err) != http.StatusForbidden {
		t.Fatalf("a writer turns it off: %v", err)
	}

	// A branch starts without, and a protected database takes no restore.
	br, err := c.Branch(ctx, db.ID, "try", 0)
	ok(err)

	if br.Config.DocumentHistory != nil && *br.Config.DocumentHistory {
		t.Fatal("a branch keeps history")
	}
	set(client.DatabaseConfig{Protected: &on})

	vs, err = c.DocumentVersions(ctx, db.ID, "many.md")
	ok(err)

	if err := c.RestoreDocument(ctx, db.ID, "many.md", vs[1].Version); status(err) != http.StatusForbidden {
		t.Fatalf("a restore into a protected database: %v", err)
	}

	ok(c.ClearDocumentHistory(ctx, db.ID, "many.md"))

	if kinds("many.md") != "" || kinds("w.md") != "write" {
		t.Fatal("clearing one document's")
	}
	ok(c.ClearDocumentHistory(ctx, db.ID, ""))
	ok(c.ClearDocumentHistory(ctx, db.ID, "")) // nothing there is fine

	if kinds("w.md") != "" {
		t.Fatal("clearing every document's")
	}
}

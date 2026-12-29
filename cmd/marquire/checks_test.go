package main

import (
	"strings"
	"testing"

	"github.com/harehare/marquire/client"
)

func TestChecksOfADatabase(t *testing.T) {
	s := startReal(t)
	ctx := t.Context()
	mustDB(t, "create", "docs")
	d, err := s.c.FindDatabase(ctx, "docs")

	if err != nil {
		t.Fatal(err)
	}

	if err := s.c.PutDocument(ctx, d.ID, "a.md", "# A\n\n[b](b.md)\n"); err != nil {
		t.Fatal(err)
	}

	if out := mustDB(t, "checks", "docs"); strings.Contains(out, "\n") {
		t.Fatalf("%q", out)
	}
	mustDB(t, "checks", "docs", "add", "broken-links", "-every", "manual")

	if _, err := s.c.CreateSavedQuery(ctx, d.ID, client.SavedQuerySpec{Name: "titled z", Query: "SELECT path FROM documents WHERE title = 'Z'", Visibility: "organization"}); err != nil {
		t.Fatal(err)
	}
	mustDB(t, "checks", "docs", "add", "titled z", "-every", "week")

	_, _, err = db(t, "checks", "docs", "add", "nonsense")
	wantErr(t, err, "is not a check", "broken-links")

	out, _, err := db(t, "checks", "docs", "-run")
	wantErr(t, err, "1 of 2 checks found something")

	if !strings.Contains(out, "Broken links") || !strings.Contains(out, "a.md  text=b  url=b.md") || !strings.Contains(out, "titled z") {
		t.Fatalf("%s", out)
	}

	if err := s.c.PutDocument(ctx, d.ID, "b.md", "# B\n"); err != nil {
		t.Fatal(err)
	}
	mustDB(t, "checks", "docs", "-run")
	mustDB(t, "checks", "docs", "rm", "broken-links")

	if out := mustDB(t, "checks", "docs"); strings.Contains(out, "Broken links") {
		t.Fatalf("%s", out)
	}
}

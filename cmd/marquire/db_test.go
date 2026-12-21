package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func TestDbNeedsACommandAndKnowsWhatItIsAsked(t *testing.T) {
	startService(t)

	_, _, err := db(t)
	wantErr(t, err, "usage: marquire db", "merge", "reset", "protect")

	_, _, err = db(t, "frobnicate")
	wantErr(t, err, "unknown db command", "frobnicate")
}

func TestDbWithoutASignInSaysSo(t *testing.T) {
	t.Setenv("MARQUIRE_URL", "")
	t.Setenv("MARQUIRE_TOKEN", "")
	t.Setenv("MARQUIRE_CONFIG", t.TempDir()+"/none.json")

	_, _, err := db(t, "ls")
	wantErr(t, err, "not signed in")
}

func TestDbCreateListAndRemove(t *testing.T) {
	startService(t)

	id := mustDB(t, "create", "docs")
	if len(id) < 30 {
		t.Fatalf("the id: %q", id)
	}

	out := mustDB(t, "ls")
	if !strings.Contains(out, "NAME") || !strings.Contains(out, "docs") || !strings.Contains(out, id) || !strings.Contains(out, "active") {
		t.Fatalf("ls: %s", out)
	}

	// By name, and by id.
	mustDB(t, "create", "other")
	mustDB(t, "rm", "other")

	if out := mustDB(t, "ls"); strings.Contains(out, "other") {
		t.Fatalf("still listed: %s", out)
	}

	mustDB(t, "rm", id)

	if out := mustDB(t, "ls"); strings.Contains(out, "docs") {
		t.Fatalf("still listed: %s", out)
	}
}

func TestDbCreateWithAnIdleTime(t *testing.T) {
	s := startService(t)

	_, _, err := db(t, "create")
	wantErr(t, err, "usage: marquire db create")

	mustDB(t, "create", "docs", "-idle-after", "600")

	d, err := s.c.FindDatabase(t.Context(), "docs")
	if err != nil {
		t.Fatal(err)
	}

	if d.Config.IdleAfterS == nil || *d.Config.IdleAfterS != 600 {
		t.Fatalf("config: %+v", d.Config)
	}

	// Under the least the service allows is refused, and says why.
	_, _, err = db(t, "create", "fast", "-idle-after", "5")
	wantErr(t, err)
}

func TestDbCommandsOnADatabaseThatIsNotThere(t *testing.T) {
	startService(t)

	for _, args := range [][]string{
		{"rm", "ghost"}, {"compact", "ghost"}, {"detach", "ghost"}, {"merge", "ghost"}, {"reset", "ghost"},
		{"protect", "ghost"}, {"unprotect", "ghost"}, {"wake", "ghost"}, {"insights", "ghost"}, {"branch", "ghost", "b"},
		{"diff", "ghost", "ghost"},
	} {
		if _, _, err := db(t, args...); err == nil {
			t.Errorf("db %s: no error", strings.Join(args, " "))
		}
	}
}

func TestDbCommandsCheckTheirArguments(t *testing.T) {
	startService(t)

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"rm"}, "usage: marquire db rm"},
		{[]string{"rm", "a", "b"}, "usage: marquire db rm"},
		{[]string{"compact"}, "usage: marquire db compact"},
		{[]string{"detach"}, "usage: marquire db detach"},
		{[]string{"merge"}, "usage: marquire db merge"},
		{[]string{"merge", "a", "b"}, "usage: marquire db merge"},
		{[]string{"reset"}, "usage: marquire db reset"},
		{[]string{"reset", "a", "b"}, "usage: marquire db reset"},
		{[]string{"protect"}, "usage: marquire db protect"},
		{[]string{"protect", "a", "b"}, "usage: marquire db protect"},
		{[]string{"unprotect"}, "usage: marquire db unprotect"},
		{[]string{"wake"}, "usage: marquire db wake"},
		{[]string{"branch", "only-one"}, "usage: marquire db branch"},
		{[]string{"diff", "one"}, "usage: marquire db diff"},
		{[]string{"insights"}, "usage: marquire db insights"},
	} {
		if _, _, err := db(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("db %s: %v, want %q", strings.Join(c.args, " "), err, c.want)
		}
	}
}

func TestDbProtectAndUnprotect(t *testing.T) {
	s := startService(t)
	id := mustDB(t, "create", "prod")
	protected := func() bool {
		d, err := s.c.FindDatabase(t.Context(), "prod")
		if err != nil {
			t.Fatal(err)
		}

		return d.Config.Protected != nil && *d.Config.Protected
	}

	if protected() {
		t.Fatal("protected from the start")
	}

	mustDB(t, "protect", "prod")

	if !protected() {
		t.Fatal("not protected")
	}
	// Protecting twice is no harm, and a protected database is not removed.
	mustDB(t, "protect", id)

	_, _, err := db(t, "rm", "prod")
	wantErr(t, err, "protected")

	mustDB(t, "unprotect", "prod")

	if protected() {
		t.Fatal("still protected")
	}

	mustDB(t, "rm", "prod")
}

func TestDbBranch(t *testing.T) {
	s := startService(t)
	mustDB(t, "create", "docs")

	id := mustDB(t, "branch", "docs", "pr-1", "-ttl", "2h")
	if len(id) < 30 {
		t.Fatalf("the id: %q", id)
	}

	out := mustDB(t, "ls")
	if !strings.Contains(out, "pr-1") || !strings.Contains(out, "until") {
		t.Fatalf("a branch should say what it is of and until when: %s", out)
	}

	_, _, err := db(t, "branch", "docs", "pr-2", "-ttl", "1s")
	wantErr(t, err)

	_, _, err = db(t, "branch", "docs", "pr-3", "-at", "yesterday-ish")
	wantErr(t, err)

	// Asking for a time before any backup says so rather than making a branch.
	_, _, err = db(t, "branch", "docs", "then", "-at", "36h")
	wantErr(t, err)

	if got, _ := s.c.ListDatabases(t.Context()); len(got) != 2 {
		t.Fatalf("%d databases, want the source and one branch", len(got))
	}
}

func TestDbMergeAndResetRefuseABranchThatSharesNoPages(t *testing.T) {
	startService(t)
	mustDB(t, "create", "docs")
	mustDB(t, "branch", "docs", "pr-1")

	_, _, err := db(t, "merge", "pr-1")
	wantErr(t, err)

	_, _, err = db(t, "reset", "pr-1")
	wantErr(t, err)

	_, _, err = db(t, "reset", "pr-1", "-to-fork")
	wantErr(t, err)

	// The source is no branch at all.
	_, _, err = db(t, "merge", "docs")
	wantErr(t, err)
}

// A database that has never started has nothing to compact, and the command says what it was
// about to do before the service refuses.
func TestDbCompactOfADatabaseThatNeverStarted(t *testing.T) {
	startService(t)
	mustDB(t, "create", "docs")

	_, errOut, err := db(t, "compact", "docs")
	wantErr(t, err, "nothing to compact")

	if !strings.Contains(errOut, "compacting") {
		t.Fatalf("stderr: %q", errOut)
	}
}

func TestDbInsightsPrintsItsHeader(t *testing.T) {
	startService(t)
	mustDB(t, "create", "docs")

	out := mustDB(t, "insights", "docs", "-days", "3", "-n", "5")
	if !strings.HasPrefix(out, "QUERIES") || !strings.Contains(out, "STATEMENT") {
		t.Fatalf("insights: %q", out)
	}

	_, _, err := db(t, "insights", "docs", "-sort", "nonsense")
	wantErr(t, err)
}

func cowBranchViaTheCLI(t *testing.T) (s *service, src, br string) {
	t.Helper()
	s = startService(t, func(s *app.Settings) { s.BranchCOW = true })
	src = mustDB(t, "create", "docs")
	br = mustDB(t, "branch", "docs", "pr-1")

	// The fake provisioner starts nothing, so there are no instances: put in the two a running
	// agent would have, and the branch sharing its source's pages.
	ctx := t.Context()
	now := time.Now()

	for _, id := range []string{src, br} {
		d, err := s.c.FindDatabase(ctx, id)
		if err != nil {
			t.Fatal(err)
		}

		me, err := s.c.Me(ctx)
		if err != nil {
			t.Fatal(err)
		}

		in := store.Instance{DatabaseID: ids.DatabaseID(d.ID), OrgID: ids.OrgID(me.Org.ID), MqdbVersion: d.MqdbVersion, Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}
		if err := s.app.Store.PutInstance(ctx, in); err != nil {
			t.Fatal(err)
		}

		if err := s.app.Store.ClaimInstance(ctx, in.DatabaseID, "a1"); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.app.Store.SetInstanceCow(ctx, ids.DatabaseID(br), ids.DatabaseID(src)); err != nil {
		t.Fatal(err)
	}

	// And the fake's own note that it was made at once from its source.
	if err := os.MkdirAll(filepath.Join(s.dir, "plane", br), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(s.dir, "plane", br, "branched-from"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	return s, src, br
}

func TestDbMergeAMergedBranchSaysWhatItDid(t *testing.T) {
	s, src, br := cowBranchViaTheCLI(t)

	out, errOut, err := db(t, "merge", "pr-1")
	if err != nil {
		t.Fatalf("merge: %v\n%s", err, errOut)
	}

	if out != "" || !strings.Contains(errOut, "merging") || !strings.Contains(errOut, "merged.") {
		t.Fatalf("stdout %q, stderr %q", out, errOut)
	}

	merged, _ := os.ReadFile(filepath.Join(s.dir, "plane", src, "merged"))
	if !strings.Contains(string(merged), br) {
		t.Fatalf("the source was not merged into: %q", merged)
	}

	// By id too, and again: a merge leaves the branch as it was.
	if _, _, err := db(t, "merge", br); err != nil {
		t.Fatal(err)
	}
}

func TestDbMergeThatConflictsFailsAndNamesIt(t *testing.T) {
	s, _, br := cowBranchViaTheCLI(t)

	if err := os.WriteFile(filepath.Join(s.dir, "plane", br, "merge-conflict"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err := db(t, "merge", "pr-1")
	wantErr(t, err, "conflict")
}

func TestDbResetToTheSourceAndToTheFork(t *testing.T) {
	s, _, br := cowBranchViaTheCLI(t)
	reset := func() string {
		b, _ := os.ReadFile(filepath.Join(s.dir, "plane", br, "reset"))

		return string(b)
	}

	_, errOut, err := db(t, "reset", "pr-1")
	if err != nil || !strings.Contains(errOut, "resetting") {
		t.Fatalf("reset: %v %q", err, errOut)
	}

	if reset() != "base" {
		t.Fatalf("reset to %q", reset())
	}

	if _, _, err := db(t, "reset", "-to-fork", "pr-1"); err != nil || reset() != "fork" {
		t.Fatalf("reset to the fork: %v, %q", err, reset())
	}

	// The flag may come after the name too.
	if _, _, err := db(t, "reset", "pr-1", "-to-fork"); err != nil || reset() != "fork" {
		t.Fatalf("flag after the name: %v, %q", err, reset())
	}
}

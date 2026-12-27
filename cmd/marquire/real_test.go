package main

import (
	"archive/zip"
	"fmt"
	"github.com/harehare/marquire/client"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

var notes = map[string]string{
	"readme.md":         "# Readme\n\nWelcome to the zebra notes.\n",
	"guide/start.md":    "# Start\n\nInstall the thing.\n",
	"guide/deep/x.md":   "# Deep\n\nA quiet corner.\n",
	"ignored.txt":       "not markdown",
	".hidden/secret.md": "# Secret\n",
}

func TestRealDocumentsFromUploadToSearch(t *testing.T) {
	s := startReal(t)
	mustDB(t, "create", "docs")
	dir := files(t, notes)

	// A dry run lists what would go, and sends nothing.
	out := must(t, uploadCmd, "-n", "docs", dir)
	if !strings.Contains(out, "readme.md") || !strings.Contains(out, "guide/start.md") || strings.Contains(out, "ignored.txt") || strings.Contains(out, "secret") {
		t.Fatalf("dry run: %q", out)
	}

	if out := must(t, docsCmd, "docs"); strings.Contains(out, "readme.md") {
		t.Fatalf("a dry run uploaded: %q", out)
	}

	out = must(t, uploadCmd, "docs", dir)
	if !strings.Contains(out, "imported 3 documents") {
		t.Fatalf("upload: %q", out)
	}

	out = must(t, docsCmd, "docs")
	for _, want := range []string{"PATH", "readme.md", "guide/start.md", "guide/deep/x.md", "Readme"} {
		if !strings.Contains(out, want) {
			t.Fatalf("docs lacks %q: %q", want, out)
		}
	}

	if out := must(t, docsCmd, "docs", "guide/"); strings.Contains(out, "readme.md") || !strings.Contains(out, "guide/start.md") {
		t.Fatalf("docs under a prefix: %q", out)
	}

	if out := must(t, docsCmd, "docs", "-n", "1"); strings.Count(out, ".md") != 1 {
		t.Fatalf("docs -n 1: %q", out)
	}

	if out := must(t, docsCmd, "docs", "-after", "guide/start.md"); strings.Contains(out, "guide/deep") || !strings.Contains(out, "readme.md") {
		t.Fatalf("docs -after: %q", out)
	}

	// Search finds the words and says where.
	out = must(t, searchCmd, "docs", "zebra")
	if !strings.Contains(out, "readme.md") || !strings.Contains(out, "zebra") {
		t.Fatalf("search: %q", out)
	}

	_, errOut, err := run(t, searchCmd, "docs", "nonexistentwordxyz")
	if err != nil || !strings.Contains(errOut, "no matches") {
		t.Fatalf("a search with no hits: %v %q", err, errOut)
	}

	// Every database at once; one that is not running is named, and started only when asked.
	mustDB(t, "create", "other")
	must(t, uploadCmd, "other", files(t, map[string]string{"z.md": "A zebra too.\n"}))

	c, err := api()
	if err != nil {
		t.Fatal(err)
	}

	other, err := c.FindDatabase(t.Context(), "other")
	if err != nil {
		t.Fatal(err)
	}

	if err := s.app.Store.SetInstanceRun(t.Context(), ids.DatabaseID(other.ID), store.RunStopped, time.Now()); err != nil {
		t.Fatal(err)
	}

	out, errOut, err = run(t, searchCmd, "-all", "zebra")
	if err != nil || !strings.Contains(out, "docs:readme.md") || strings.Contains(out, "other:") || !strings.Contains(errOut, "other is not running") {
		t.Fatalf("search -all: %v %q %q", err, out, errOut)
	}

	if out := must(t, searchCmd, "-all", "zebra", "-wake"); !strings.Contains(out, "docs:readme.md") || !strings.Contains(out, "other:z.md") {
		t.Fatalf("search -all -wake: %q", out)
	}

	for _, bad := range [][]string{{"-all", "docs", "zebra"}, {"zebra"}, {"docs", "zebra", "-wake"}} {
		if err := searchCmd(bad); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("search %v: %v", bad, err)
		}
	}

	// SQL, from the command line and from a file.
	out = must(t, queryCmd, "docs", "SELECT count(*) AS n FROM documents")
	if !strings.Contains(out, `"n": 3`) && !strings.Contains(out, `"n":3`) {
		t.Fatalf("query: %q", out)
	}

	q := filepath.Join(t.TempDir(), "q.sql")
	if err := os.WriteFile(q, []byte("SELECT path FROM documents WHERE path = 'readme.md'"), 0o600); err != nil {
		t.Fatal(err)
	}

	if out := must(t, queryCmd, "docs", "-f", q); !strings.Contains(out, "readme.md") {
		t.Fatalf("query -f: %q", out)
	}

	_, _, err = run(t, queryCmd, "docs", "SELEKT nonsense")
	wantErr(t, err)

	// A document is removed by path.
	if _, _, err := run(t, rmDocCmd, "docs", "guide/deep/x.md"); err != nil {
		t.Fatal(err)
	}

	if out := must(t, docsCmd, "docs"); strings.Contains(out, "deep/x.md") {
		t.Fatalf("still there: %q", out)
	}

	// A prefix is put in front of what is uploaded, and a single file can be uploaded.
	one := filepath.Join(dir, "readme.md")
	if out := must(t, uploadCmd, "-prefix", "v2/", "docs", one); !strings.Contains(out, "imported 1 documents") {
		t.Fatalf("upload -prefix: %q", out)
	}

	if out := must(t, docsCmd, "docs", "v2/"); !strings.Contains(out, "v2/readme.md") {
		t.Fatalf("prefixed: %q", out)
	}
}

func TestRealImportOfAnArchive(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")

	zp := filepath.Join(t.TempDir(), "kb.zip")
	f, err := os.Create(zp)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)

	for name, body := range map[string]string{"repo-main/a.md": "# A\n", "repo-main/sub/b.md": "# B\n", "repo-main/skip.bin": "x"} {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	_ = f.Close()

	out := must(t, importCmd, "-strip", "1", "-prefix", "kb/", "docs", zp)
	if !strings.Contains(out, "imported 2") {
		t.Fatalf("import: %q", out)
	}

	out = must(t, docsCmd, "docs")
	if !strings.Contains(out, "kb/a.md") || !strings.Contains(out, "kb/sub/b.md") || strings.Contains(out, "repo-main") {
		t.Fatalf("docs after import: %q", out)
	}

	_, _, err = run(t, importCmd, "docs", filepath.Join(t.TempDir(), "missing.zip"))
	wantErr(t, err)

	_, _, err = run(t, importCmd, "docs")
	wantErr(t, err, "usage: marquire import")
}

func TestRealAPullRequestLoop(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": "# A\n\nstays\n", "b.md": "# B\n\nold text\n"}))

	br := mustDB(t, "branch", "docs", "pr-1")
	_ = br
	must(t, uploadCmd, "pr-1", files(t, map[string]string{"b.md": "# B\n\nnew text\n", "c.md": "# C\n\nadded\n"}))
	must(t, rmDocCmd, "pr-1", "a.md")

	// What the branch changed, document by document.
	out := mustDB(t, "diff", "docs", "pr-1")
	for _, want := range []string{"+ c.md", "- a.md", "~ b.md", "1 added, 1 removed, 1 changed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("diff lacks %q: %q", want, out)
		}
	}

	// The source has not moved.
	if out := must(t, docsCmd, "docs"); !strings.Contains(out, "a.md") || strings.Contains(out, "c.md") {
		t.Fatalf("the source changed before the merge: %q", out)
	}

	_, errOut, err := db(t, "merge", "pr-1")
	if err != nil || !strings.Contains(errOut, "merged.") {
		t.Fatalf("merge: %v %q", err, errOut)
	}

	out = must(t, docsCmd, "docs")
	if strings.Contains(out, "a.md") || !strings.Contains(out, "b.md") || !strings.Contains(out, "c.md") {
		t.Fatalf("the source after the merge: %q", out)
	}

	if out := mustDB(t, "diff", "docs", "pr-1"); !strings.Contains(out, "0 added, 0 removed, 0 changed") {
		t.Fatalf("diff after the merge: %q", out)
	}

	// The branch takes what the source holds, then is written again and goes back to its fork.
	must(t, uploadCmd, "docs", files(t, map[string]string{"later.md": "# Later\n"}))
	mustDB(t, "reset", "pr-1")

	if out := must(t, docsCmd, "pr-1"); !strings.Contains(out, "later.md") {
		t.Fatalf("the branch after a reset: %q", out)
	}

	must(t, uploadCmd, "pr-1", files(t, map[string]string{"scratch.md": "# Scratch\n"}))
	mustDB(t, "reset", "pr-1", "-to-fork")

	if out := must(t, docsCmd, "pr-1"); strings.Contains(out, "scratch.md") {
		t.Fatalf("the branch after a reset to its fork: %q", out)
	}
}

func TestRealAMergeThatConflictsNamesTheDocument(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"clash.md": "# Clash\n\nbase\n"}))
	mustDB(t, "branch", "docs", "pr-1")

	must(t, uploadCmd, "pr-1", files(t, map[string]string{"clash.md": "# Clash\n\nfrom the branch\n"}))
	must(t, uploadCmd, "docs", files(t, map[string]string{"clash.md": "# Clash\n\nfrom the source\n"}))

	_, _, err := db(t, "merge", "pr-1")
	wantErr(t, err, "clash.md")

	if out := must(t, queryCmd, "docs", "SELECT b.content FROM blocks b JOIN documents d ON d.id = b.document_id WHERE d.path = 'clash.md' AND b.block_type = 'paragraph'"); !strings.Contains(out, "from the source") || strings.Contains(out, "from the branch") {
		t.Fatalf("a conflicting merge changed the source: %q", out)
	}
}

func TestRealProtectionAndTheMergeThatChangesIt(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "prod")
	must(t, uploadCmd, "prod", files(t, map[string]string{"a.md": "# A\n"}))
	mustDB(t, "protect", "prod")

	// Nothing gets in directly, however it is sent.
	_, _, err := run(t, uploadCmd, "prod", files(t, map[string]string{"direct.md": "# Direct\n"}))
	wantErr(t, err)

	_, _, err = run(t, rmDocCmd, "prod", "a.md")
	wantErr(t, err)

	_, _, err = run(t, queryCmd, "prod", "DELETE FROM documents")
	wantErr(t, err)

	if out := must(t, queryCmd, "prod", "SELECT count(*) AS n FROM documents"); !strings.Contains(out, "1") {
		t.Fatalf("reading still works: %q", out)
	}

	_, _, err = db(t, "rm", "prod")
	wantErr(t, err, "protected")

	// A branch is changed freely, and merging it is how prod changes.
	mustDB(t, "branch", "prod", "change")
	must(t, uploadCmd, "change", files(t, map[string]string{"reviewed.md": "# Reviewed\n"}))
	mustDB(t, "merge", "change")

	if out := must(t, docsCmd, "prod"); !strings.Contains(out, "reviewed.md") {
		t.Fatalf("prod after the merge: %q", out)
	}

	mustDB(t, "unprotect", "prod")
	must(t, uploadCmd, "prod", files(t, map[string]string{"direct.md": "# Direct\n"}))
}

func TestRealBackups(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"old.md": "# Old\n"}))

	if _, _, err := run(t, backupCmd, "create", "docs"); err != nil {
		t.Fatal(err)
	}

	out := must(t, backupCmd, "ls", "docs")
	if !strings.Contains(out, "available") || !strings.Contains(out, "manual") {
		t.Fatalf("backup ls: %q", out)
	}

	var bid string

	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 2 && f[2] == "available" {
			bid = f[0]
		}
	}

	if bid == "" {
		t.Fatalf("no backup id in %q", out)
	}

	// Written after the backup.
	must(t, uploadCmd, "docs", files(t, map[string]string{"new.md": "# New\n"}))

	// A restore with no time is to the latest commit that has reached the archive: the backup and
	// the log after it. The log is copied every moment, so try until the write is there.
	restored := ""

	for i, deadline := 0, time.Now().Add(20*time.Second); ; i++ {
		restored = strings.TrimSpace(must(t, backupCmd, "restore", "docs", bid, fmt.Sprintf("docs-restored-%d", i)))

		if out := must(t, docsCmd, restored); strings.Contains(out, "old.md") && strings.Contains(out, "new.md") {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the log never reached the restore: %q", must(t, docsCmd, restored))
		}
		time.Sleep(500 * time.Millisecond)
	}

	if len(restored) < 30 {
		t.Fatalf("restore: %q", restored)
	}

	// A backup is downloaded as an archive, once.
	dest := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, errOut, err := run(t, backupCmd, "download", "docs", bid, "-o", dest); err != nil || !strings.Contains(errOut, "wrote") {
		t.Fatalf("download: %v %q", err, errOut)
	}

	if st, err := os.Stat(dest); err != nil || st.Size() == 0 {
		t.Fatalf("the archive: %v", err)
	}

	_, _, err := run(t, backupCmd, "download", "docs", bid, "-o", dest)
	wantErr(t, err) // it is not written over
}

func TestRealWakeCompactAndInsights(t *testing.T) {
	s := startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": "# A\n"}))

	// A running database wakes at once.
	if out := mustDB(t, "wake", "docs"); out != "running" && out != "starting" {
		t.Fatalf("wake: %q", out)
	}

	if out := mustDB(t, "wake", "docs", "-wait"); out != "running" {
		t.Fatalf("wake -wait: %q", out)
	}

	// Compaction stops it and it serves again afterwards.
	_, errOut, err := db(t, "compact", "docs")
	if err != nil || !strings.Contains(errOut, "compacting") {
		t.Fatalf("compact: %v %q", err, errOut)
	}

	if out := must(t, docsCmd, "docs"); !strings.Contains(out, "a.md") {
		t.Fatalf("after compaction: %q", out)
	}

	// What was asked shows up by shape, without the values.
	must(t, queryCmd, "docs", "SELECT count(*) AS n FROM documents WHERE path = 'secret-value-123'")
	must(t, queryCmd, "docs", "SELECT count(*) AS n FROM documents WHERE path = 'another-value-456'")

	// The shapes are written to the store every half minute: write them now.
	if err := s.app.FlushUsage(t.Context()); err != nil {
		t.Fatal(err)
	}
	out := mustDB(t, "insights", "docs")

	if !strings.Contains(out, "path = ?") || strings.Contains(out, "secret-value-123") || strings.Contains(out, "another-value-456") {
		t.Fatalf("insights: %q", out)
	}
}

// Searches are kept only once asked, with what found nothing; turning it off forgets them.
func TestRealSearchLog(t *testing.T) {
	s := startReal(t)
	mustDB(t, "create", "docs")

	if _, _, err := db(t, "searches", "docs"); err == nil || !strings.Contains(err.Error(), "search-log docs on") {
		t.Fatalf("a database that does not keep its searches: %v", err)
	}

	mustDB(t, "search-log", "docs", "on")

	if err := searchCmd([]string{"docs", "No Such Word"}); err != nil {
		t.Fatal(err)
	}

	if err := s.app.FlushUsage(t.Context()); err != nil {
		t.Fatal(err)
	}

	if out := mustDB(t, "searches", "docs", "-empty"); !strings.Contains(out, "no such word") {
		t.Fatalf("searches: %q", out)
	}

	mustDB(t, "search-log", "docs", "off")
	mustDB(t, "search-log", "docs", "on")

	if out := mustDB(t, "searches", "docs"); strings.Contains(out, "no such word") {
		t.Fatalf("kept after it was turned off: %q", out)
	}
}

func TestRealMetricsAnswersBeforeAnyReading(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")

	// A database that has not run for a minute has no readings: that is an answer, not an error.
	if out := mustDB(t, "metrics", "docs", "-range", "1h"); !strings.Contains(out, "no readings") && !strings.Contains(out, "TIME") {
		t.Fatalf("metrics: %q", out)
	}

	if _, _, err := db(t, "metrics", "docs", "-range", "3d"); err == nil {
		t.Fatal("a range the service does not know must be refused")
	}
}

// -n shows what a merge or reset would do, and does not do it: the source keeps what it had and
// the branch keeps what it changed.
func TestRealMergeAndResetDryRunChangeNothing(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": "# A\n", "same.md": "# Same\n"}))
	mustDB(t, "branch", "docs", "pr-1")
	must(t, uploadCmd, "pr-1", files(t, map[string]string{"b.md": "# B\n", "a.md": "# A changed\n"}))

	for _, args := range [][]string{{"merge", "pr-1", "-n"}, {"reset", "-n", "pr-1"}, {"reset", "pr-1", "-to-fork", "-n"}} {
		out := mustDB(t, args...)

		if !strings.Contains(out, "+ b.md") || !strings.Contains(out, "~ a.md") || strings.Contains(out, "same.md") ||
			!strings.Contains(out, "1 only in the branch, 0 only in the source, 1 differ, 1 the same") || !strings.Contains(out, "Nothing was changed") {
			t.Fatalf("%v: %q", args, out)
		}
	}

	if out := must(t, queryCmd, "docs", "SELECT path FROM documents ORDER BY path"); strings.Contains(out, "b.md") {
		t.Fatalf("the source was changed by a dry run: %q", out)
	}

	if out := must(t, queryCmd, "pr-1", "SELECT path FROM documents ORDER BY path"); !strings.Contains(out, "b.md") {
		t.Fatalf("the branch lost its change to a dry run: %q", out)
	}

	// A database that is no branch has no source to compare with.
	_, _, err := db(t, "merge", "-n", "docs")
	wantErr(t, err)
}

// -prune makes what is under the prefix mirror the folder, and touches nothing else.
func TestRealUploadPrune(t *testing.T) {
	s := startReal(t)
	id := mustDB(t, "create", "docs")

	dir := files(t, map[string]string{"keep.md": "# Keep\n", "old-name.md": "# Moved\n"})
	must(t, uploadCmd, "-prefix", "kb/", "docs", dir)
	must(t, uploadCmd, "docs", files(t, map[string]string{"outside.md": "# Outside\n"}))

	// Put through the API under names upload never sends.
	for _, p := range []string{"kb/.draft.md", "kb/data.txt"} {
		if err := s.c.PutDocument(t.Context(), id, p, "# Other\n"); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Rename(filepath.Join(dir, "old-name.md"), filepath.Join(dir, "new-name.md")); err != nil {
		t.Fatal(err)
	}

	paths := func() string {
		t.Helper()
		docs, err := s.c.ListDocuments(t.Context(), id, "", "", 100)
		if err != nil {
			t.Fatal(err)
		}
		var out []string

		for _, d := range docs {
			out = append(out, d.Path)
		}

		return strings.Join(out, " ")
	}
	before := paths()

	out := must(t, uploadCmd, "-prune", "-n", "-prefix", "kb/", "docs", dir)
	if !strings.Contains(out, "- kb/old-name.md") || strings.Count(out, "- ") != 1 || paths() != before {
		t.Fatalf("dry run: %q, %s", out, paths())
	}

	// A file that cannot be sent: nothing is deleted.
	big := filepath.Join(dir, "big.md")
	if err := os.WriteFile(big, make([]byte, maxDocBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err := run(t, uploadCmd, "-prune", "-prefix", "kb/", "docs", dir)
	wantErr(t, err)

	if !strings.Contains(paths(), "kb/old-name.md") {
		t.Fatalf("pruned after a failed upload: %s", paths())
	}

	if err := os.Remove(big); err != nil {
		t.Fatal(err)
	}

	out = must(t, uploadCmd, "-prune", "-prefix", "kb/", "docs", dir)
	if !strings.Contains(out, "deleted 1 documents") {
		t.Fatalf("prune: %q", out)
	}

	if got, want := paths(), "kb/.draft.md kb/data.txt kb/keep.md kb/new-name.md outside.md"; got != want {
		t.Fatalf("after: %s, want %s", got, want)
	}

	_, _, err = run(t, uploadCmd, "-prune", "docs", filepath.Join(dir, "keep.md"))
	wantErr(t, err, "directories")

	_, _, err = run(t, uploadCmd, "-prune", "-prefix", "kb", "docs", dir)
	wantErr(t, err, "folder")
}

// What the hash of a block leaves out is still a change: a merge would publish it, so the diff
// has to show it.
func TestRealDiffSeesWhatABlockHashDoesNot(t *testing.T) {
	const doc = "## H\n\n[guide](https://old.example) and ![p](a.png)\n\n```sh\nls\n```\n\n- [ ] task\n\n1. first\n2. second\n"

	startReal(t)
	mustDB(t, "create", "docs")

	for i, c := range []struct{ name, old, new string }{
		{"link", "old.example", "new.example"},
		{"image", "a.png", "b.png"},
		{"depth", "## H", "### H"},
		{"language", "```sh", "```bash"},
		{"checkbox", "[ ] task", "[x] task"},
		{"order", "1. first\n2. second", "1. second\n2. first"},
	} {
		must(t, uploadCmd, "docs", files(t, map[string]string{"d.md": doc}))
		br := "b" + strconv.Itoa(i)
		mustDB(t, "branch", "docs", br)
		must(t, uploadCmd, br, files(t, map[string]string{"d.md": strings.Replace(doc, c.old, c.new, 1)}))

		if out := mustDB(t, "diff", "docs", br); !strings.Contains(out, "~ d.md") {
			t.Errorf("%s: %q", c.name, out)
		}
		mustDB(t, "rm", br)
	}
}

// -p shows the lines that changed, and the links, which the Markdown read back does not have.
func TestRealDiffPatch(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"d.md": "# T\n\nbefore\n\n[guide](https://old.example)\n", "gone.md": "# Gone\n"}))
	mustDB(t, "branch", "docs", "pr")
	must(t, uploadCmd, "-prune", "pr", files(t, map[string]string{"d.md": "# T\n\nafter\n\n[guide](https://new.example)\n", "new.md": "# New\n"}))

	for _, out := range []string{mustDB(t, "diff", "docs", "pr", "-p"), mustDB(t, "merge", "pr", "-n", "-p")} {
		for _, want := range []string{"=== d.md", "-before", "+after", `-link "guide" -> https://old.example`, `+link "guide" -> https://new.example`, "=== new.md", "+# New", "=== gone.md", "-# Gone"} {
			if !strings.Contains(out, want) {
				t.Errorf("lacks %q: %q", want, out)
			}
		}
	}
}

// A merge onto a source that has not changed since the branch was made can be undone too, and
// what the source changed afterwards is kept.
func TestRealRevertMerge(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": "# one\n", "keep.md": "# keep\n"}))
	mustDB(t, "branch", "docs", "pr")

	_, _, err := db(t, "revert", "pr")
	wantErr(t, err, "no merge of this branch")

	// Whether the source holds exactly what these two heading texts say.
	holds := func(want ...string) {
		t.Helper()

		out := must(t, queryCmd, "docs", "SELECT b.content FROM blocks b JOIN documents d ON d.id = b.document_id ORDER BY d.path, b.pre")
		for _, s := range []string{"one", "two", "three", "keep", "new", "later"} {
			if strings.Contains(out, `"`+s+`"`) != slices.Contains(want, s) {
				t.Fatalf("source should hold %v: %s", want, out)
			}
		}
	}

	must(t, uploadCmd, "pr", files(t, map[string]string{"a.md": "# two\n"}))
	mustDB(t, "merge", "pr")
	mustDB(t, "reset", "pr")
	must(t, uploadCmd, "pr", files(t, map[string]string{"new.md": "# new\n"}))
	mustDB(t, "merge", "pr")
	must(t, uploadCmd, "docs", files(t, map[string]string{"later.md": "# later\n"}))
	holds("two", "keep", "new", "later")

	mustDB(t, "revert", "pr") // the newest
	holds("two", "keep", "later")
	mustDB(t, "revert", "pr") // and the one before it
	holds("one", "keep", "later")

	// A document changed since the merge: nothing is undone.
	mustDB(t, "reset", "pr")
	must(t, uploadCmd, "pr", files(t, map[string]string{"a.md": "# two\n"}))
	mustDB(t, "merge", "pr")
	must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": "# three\n"}))
	_, _, err = db(t, "revert", "pr")
	wantErr(t, err, "a.md")
	holds("three", "keep", "later")
}

// Tables are only carried by publishing pages, so a merge that has to keep doing that says it
// cannot be undone, and does not undo an earlier one instead.
func TestRealRevertAfterAMergeWithTables(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": "# one\n"}))
	mustDB(t, "branch", "docs", "pr")
	must(t, uploadCmd, "pr", files(t, map[string]string{"a.md": "# two\n"}))
	mustDB(t, "merge", "pr")
	mustDB(t, "reset", "pr")
	must(t, queryCmd, "pr", "CREATE TABLE t (n INTEGER)")
	must(t, queryCmd, "pr", "INSERT INTO t VALUES (7)")
	mustDB(t, "merge", "pr")

	if out := must(t, queryCmd, "docs", "SELECT n FROM t"); !strings.Contains(out, "7") {
		t.Fatalf("the table was not merged: %s", out)
	}
	_, _, err := db(t, "revert", "pr")
	wantErr(t, err, "cannot be undone")

	if out := must(t, queryCmd, "docs", "SELECT b.content FROM blocks b"); !strings.Contains(out, "two") {
		t.Fatalf("an earlier merge was undone: %s", out)
	}
}

// Asking, looking and closing from the command line. Approving takes a second member signing in,
// which the service's own tests do.
func TestRealReviewCommands(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": "# one\n"}))
	mustDB(t, "branch", "docs", "pr")
	must(t, uploadCmd, "pr", files(t, map[string]string{"a.md": "# two\n"}))
	mustDB(t, "review", "request", "pr", "-title", "second edition")

	out := mustDB(t, "review", "show", "pr", "-p")
	for _, want := range []string{"second edition", "changed by ", "not approved", "~ a.md", "+# two", "db review approve pr -revision 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q: %s", want, out)
		}
	}

	if out := mustDB(t, "review", "ls"); !strings.Contains(out, "pr") {
		t.Fatalf("ls: %s", out)
	}

	_, _, err := db(t, "review", "approve", "pr")
	wantErr(t, err, "revision")
	_, _, err = db(t, "review", "approve", "pr", "-revision", "1")
	wantErr(t, err, "sign in")

	mustDB(t, "review", "close", "pr")
	_, _, err = db(t, "review", "show", "pr")
	wantErr(t, err, "review not found")
}

func TestSavedQueriesRun(t *testing.T) {
	s := startReal(t)
	id := mustDB(t, "create", "docs")
	must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": "# A\n", "b.md": "# B\n"}))

	if _, err := s.c.CreateSavedQuery(t.Context(), id, client.SavedQuerySpec{Name: "by path", Query: "SELECT path FROM documents WHERE path = $1"}); err != nil {
		t.Fatal(err)
	}

	if out := mustDB(t, "queries", "docs"); !strings.Contains(out, "by path") || !strings.Contains(out, "only you") {
		t.Fatal(out)
	}

	if out := must(t, queryCmd, "docs", "-saved", "by path", "-p", "b.md", "-o", "csv"); out != "path\nb.md\n" {
		t.Fatalf("%q", out)
	}

	if out := must(t, queryCmd, "docs", "-read-only", "-saved", "by path", "-p", "b.md", "-o", "csv"); out != "path\nb.md\n" {
		t.Fatalf("read-only: %q", out)
	}

	if _, _, err := run(t, queryCmd, "docs", "-read-only", "DELETE FROM documents"); err == nil {
		t.Fatal("a read-only query deleted documents")
	}

	if out := must(t, queryCmd, "docs", "SELECT count(*) AS n FROM documents", "-o", "csv"); out != "n\n2\n" {
		t.Fatalf("documents left: %q", out)
	}
	_, _, err := run(t, queryCmd, "docs", "-saved", "nope")
	wantErr(t, err, "no saved query", "marquire db queries docs")
	_, _, err = run(t, queryCmd, "docs", "SELECT 1", "-saved", "by path")
	wantErr(t, err, "usage:")
	_, _, err = run(t, queryCmd, "docs", "SELECT nope FROM documents")
	wantErr(t, err, "nope")

	q, err := s.c.FindSavedQuery(t.Context(), id, "by path")
	if err != nil {
		t.Fatal(err)
	}

	if q, err = s.c.UpdateSavedQuery(t.Context(), id, q.ID, client.SavedQuerySpec{Visibility: "organization"}); err != nil || q.Visibility != "organization" || q.Name != "by path" {
		t.Fatalf("%+v %v", q, err)
	}

	if raw, err := s.c.RunSavedQuery(t.Context(), id, q.ID, "a.md"); err != nil || !strings.Contains(string(raw), "a.md") {
		t.Fatalf("%s %v", raw, err)
	}

	if err := s.c.DeleteSavedQuery(t.Context(), id, q.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.c.RunSavedQuery(t.Context(), id, "by path")
	wantErr(t, err, "no saved query")
}

func TestRealDocumentHistory(t *testing.T) {
	startReal(t)
	mustDB(t, "create", "docs")
	put := func(text string) {
		must(t, uploadCmd, "docs", files(t, map[string]string{"a.md": text}))
	}
	put("# A\n\none\n")

	if _, errOut, err := run(t, historyCmd, "docs", "a.md"); err != nil || !strings.Contains(errOut, "document-history docs on") {
		t.Fatalf("%v %q", err, errOut)
	}
	mustDB(t, "document-history", "docs", "on")
	put("# A\n\ntwo\n")
	put("# A\n\nthree\n")

	lines := strings.Split(strings.TrimSpace(must(t, historyCmd, "docs", "a.md")), "\n")
	if len(lines) != 4 {
		t.Fatalf("%q", lines)
	}
	newest, middle := strings.Fields(lines[1])[0], strings.Fields(lines[2])[0]

	if out := must(t, historyCmd, "docs", "a.md", "-diff", newest); out != "- two\n+ three\n" {
		t.Fatalf("diff: %q", out)
	}

	if out := must(t, historyCmd, "docs", "a.md", "-show", middle); !strings.Contains(out, "two") {
		t.Fatalf("show: %q", out)
	}

	must(t, restoreDocCmd, "docs", "a.md", "-version", middle)
	must(t, rmDocCmd, "docs", "a.md")

	if out := must(t, historyCmd, "docs", "-deleted"); !strings.Contains(out, "a.md") {
		t.Fatalf("deleted: %q", out)
	}
	must(t, restoreDocCmd, "docs", "a.md")

	if out := must(t, searchCmd, "docs", "two"); !strings.Contains(out, "a.md") {
		t.Fatalf("restored: %q", out)
	}
	must(t, historyCmd, "docs", "-clear", "-all")

	if out, _, err := run(t, historyCmd, "docs", "a.md"); err != nil || strings.Contains(out, "write") {
		t.Fatalf("after -clear: %v %q", err, out)
	}

	for _, bad := range [][]string{{"docs"}, {"docs", "a.md", "-all"}, {"docs", "a.md", "-clear", "-show", "x"}, {"docs", "-clear"}} {
		if err := historyCmd(bad); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("history %v: %v", bad, err)
		}
	}
}

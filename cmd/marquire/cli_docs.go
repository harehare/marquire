package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/harehare/marquire/client"
	"golang.org/x/term"
)

func queryCmd(args []string) error {
	fs := newFlags("query")

	file := fs.String("f", "", "read the query from a file (- for stdin)")
	var params listFlag
	fs.Var(&params, "p", "a value for $1, $2, ... in order; repeat it. Read as JSON where it is a number, true, false or null, else as text")
	saved := fs.String("saved", "", "run the saved query of this `name` or ID (marquire db queries <db>)")
	format := fs.String("o", "", "write `table`, json or csv (default: a table on a terminal, else json)")
	tx := fs.Bool("tx", false, "run the file or argument as a JSON array of statements that take effect together or not at all")
	readOnly := fs.Bool("read-only", false, "have the database refuse a statement that would change anything, even if you may")

	if err := fs.Parse(reorder(args, "f", "p", "saved", "o")); err != nil {
		return err
	}

	rest := fs.Args()
	if *format != "" && *format != "table" && *format != "json" && *format != "csv" {
		return misuse{"-o is table, json or csv"}
	}

	if *tx && *readOnly {
		return misuse{"-read-only does not go with -tx"}
	}
	given := 0

	for _, x := range []bool{*file != "", *saved != "", len(rest) > 1} {
		if x {
			given++
		}
	}

	if len(rest) < 1 || len(rest) > 2 || given != 1 || (*tx && len(params) > 0) {
		return errors.New(`usage: marquire query <db> "<query>" [-p value]... | -f <file> | -tx '["INSERT ...", {"query": "...", "params": []}]'`)
	}
	q := ""

	switch {
	case *file == "-":
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		q = string(b)
	case *file != "":
		b, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		q = string(b)
	case *saved == "":
		q = rest[1]
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, rest[0])
	if err != nil {
		return err
	}

	if *saved != "" {
		s, err := findSaved(ctx, c, d, *saved)
		if err != nil {
			return err
		}
		q = s.Query
	}

	out, err := runQuery(ctx, c, d.ID, q, params, *tx, *readOnly)
	if err != nil {
		return err
	}
	return printResult(out, *format)
}

// listFlag is a flag that may be given several times.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, " ") }

func (l *listFlag) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func runQuery(ctx context.Context, c *client.Client, dbID, q string, params []string, tx, readOnly bool) (json.RawMessage, error) {
	if tx {
		var raw []json.RawMessage
		if err := json.Unmarshal([]byte(q), &raw); err != nil {
			return nil, fmt.Errorf("-tx takes a JSON array of statements: %w", err)
		}
		stmts := make([]client.Statement, len(raw))

		for i, r := range raw {
			if json.Unmarshal(r, &stmts[i].Query) == nil {
				continue
			}

			if err := json.Unmarshal(r, &stmts[i]); err != nil {
				return nil, fmt.Errorf("-tx: statement %d is neither text nor {\"query\", \"params\"}: %w", i+1, err)
			}
		}

		return c.Transaction(ctx, dbID, stmts...)
	}

	if len(params) == 0 && !readOnly {
		return c.SQL(ctx, dbID, q)
	}
	values := make([]any, len(params))

	for i, p := range params {
		values[i] = paramValue(p)
	}

	if readOnly {
		return c.SQLReadOnly(ctx, dbID, q, values...)
	}

	return c.SQLParams(ctx, dbID, q, values...)
}

// paramValue is a -p as the value it names: a JSON number, boolean or null as such, and anything
// else as text. A number keeps its digits, however many.
func paramValue(s string) any {
	var v any

	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()

	if d.Decode(&v) != nil || d.InputOffset() != int64(len(s)) {
		return s
	}

	switch v.(type) {
	case json.Number, bool, nil:
		return v
	}

	return s
}

// maxDocBytes mirrors the console: the gateway refuses request bodies over 1 MiB, JSON escaping included.
const maxDocBytes = 900 * 1024

func uploadCmd(args []string) error {
	flags := newFlags("upload")
	prefix := flags.String("prefix", "", "prepend this to every document path")

	dry := flags.Bool("n", false, "list what would be uploaded without uploading")
	prune := flags.Bool("prune", false, "then delete the documents under the prefix that the directories do not hold")
	if err := flags.Parse(reorder(args, "prefix")); err != nil {
		return err
	}

	rest := flags.Args()
	if len(rest) < 2 {
		return errors.New("usage: marquire upload [-prefix p/] [-prune] [-n] <db> <dir|file>...")
	}
	// What is deleted is everything under the prefix that is not here, so both must say exactly
	// where "here" is.
	if *prune && *prefix != "" && !isDocPrefix(*prefix) {
		return errors.New(`with -prune, -prefix is a folder of documents, such as "kb/"`)
	}
	type item struct{ file, doc string }
	var items []item
	// linked are documents whose file is here but is not sent: -prune leaves them alone.
	var linked []string

	for _, root := range rest[1:] {
		info, err := os.Stat(root)
		if err != nil {
			return err
		}

		if !info.IsDir() {
			if *prune {
				return fmt.Errorf("with -prune, give directories: %s is a file", root)
			}
			items = append(items, item{root, *prefix + filepath.Base(root)})
			continue
		}

		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if d.IsDir() {
				if p != root && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}

				return nil
			}

			if ext := strings.ToLower(filepath.Ext(p)); ext != ".md" && ext != ".markdown" {
				return nil
			}
			// A link could point at any file of this computer, such as a key, under a name ending in .md.
			rel, _ := filepath.Rel(root, p)
			if !d.Type().IsRegular() {
				linked = append(linked, *prefix+filepath.ToSlash(rel))
				fprintf(os.Stderr, "%s: not a regular file (symbolic links are not followed)\n", p)
				return nil
			}
			items = append(items, item{p, *prefix + filepath.ToSlash(rel)})

			return nil
		})
		if err != nil {
			return err
		}
	}

	if len(items) == 0 {
		return errors.New("no Markdown files found")
	}

	if *dry {
		for _, it := range items {
			say(it.doc)
		}

		if !*prune {
			return nil
		}
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, rest[0])
	if err != nil {
		return err
	}

	keep := map[string]bool{}
	for _, it := range items {
		keep[documentPath(it.doc)] = true
	}

	for _, p := range linked {
		keep[documentPath(p)] = true
	}

	if *dry {
		stale, err := staleDocuments(ctx, c, d.ID, *prefix, keep)
		for _, p := range stale {
			say("- " + p)
		}

		return err
	}
	// Files are sent in batches, each one request, instead of one request per document.
	i, tooBig := 0, 0
	next := func() (client.File, bool, error) {
		for i < len(items) {
			it := items[i]
			i++

			b, err := os.ReadFile(it.file)
			if err != nil {
				return client.File{}, false, err
			}

			if len(b) > maxDocBytes {
				tooBig++
				fprintf(os.Stderr, "%s: %d bytes is over the %d byte limit\n", it.doc, len(b), maxDocBytes)
				continue
			}

			return client.File{Path: it.doc, Content: b}, true, nil
		}

		return client.File{}, false, nil
	}

	res, err := c.ImportFilesBatched(ctx, d.ID, next, func(sent int) {
		if term.IsTerminal(int(os.Stderr.Fd())) {
			fprintf(os.Stderr, "%d/%d\r", sent+tooBig, len(items))
		}
	})
	if term.IsTerminal(int(os.Stderr.Fd())) {
		fmt.Fprintln(os.Stderr)
	}

	if err != nil {
		return err
	}

	// Nothing is deleted unless everything was sent: after a half upload, what looks stale may be
	// the old name of a document whose new one did not arrive.
	if err := report(res, tooBig); err != nil || !*prune {
		return err
	}

	stale, err := staleDocuments(ctx, c, d.ID, *prefix, keep)
	if err != nil {
		return err
	}

	for _, p := range stale {
		if err := c.DeleteDocument(ctx, d.ID, p); err != nil {
			return fmt.Errorf("delete %s: %w", p, err)
		}
		say("- " + p)
	}
	printf("deleted %d documents\n", len(stale))

	return nil
}

// isDocPrefix says whether a prefix names a folder the way the service stores it.
func isDocPrefix(p string) bool {
	dir, ok := strings.CutSuffix(p, "/")

	return ok && !strings.Contains(p, `\`) && path.Clean(dir) == dir && dir != "." && dir != ".." && !strings.HasPrefix(dir, "/") && !strings.HasPrefix(dir, "../")
}

// documentPath is the path the service stores for a file sent under name.
func documentPath(name string) string { return path.Clean(strings.ReplaceAll(name, `\`, "/")) }

// prunable says whether an upload could have made the document: -prune deletes nothing else, so
// what was written by other means under a name upload never sends stays.
func prunable(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") || seg == "__MACOSX" {
			return false
		}
	}
	ext := strings.ToLower(path.Ext(p))

	return ext == ".md" || ext == ".markdown"
}

// staleDocuments lists the documents under prefix that an upload could have made and keep does not hold.
func staleDocuments(ctx context.Context, c *client.Client, dbID, prefix string, keep map[string]bool) ([]string, error) {
	const page = 1000
	var stale []string

	for after := ""; ; {
		docs, err := c.ListDocuments(ctx, dbID, prefix, after, page)
		if err != nil {
			return nil, err
		}

		for _, d := range docs {
			// The service's match of a prefix may ignore case.
			if strings.HasPrefix(d.Path, prefix) && !keep[d.Path] && prunable(d.Path) {
				stale = append(stale, d.Path)
			}
		}

		if len(docs) < page {
			return stale, nil
		}
		after = docs[len(docs)-1].Path
	}
}

// report prints what an import did, and fails if any file did not make it.
func report(res client.ImportResult, alsoSkipped int) error {
	printf("imported %d documents\n", res.Imported)

	for _, x := range res.Skipped {
		fprintf(os.Stderr, "skipped %s: %s\n", x.Path, x.Reason)
	}

	for _, x := range res.Failed {
		fprintf(os.Stderr, "failed %s: %s\n", x.Path, x.Reason)
	}

	if res.Truncated {
		fmt.Fprintln(os.Stderr, "stopped at the service's limit (5000 files or 128 MiB unpacked): import the rest separately")
	}

	if n := res.SkippedCount + res.FailedCount + alsoSkipped; n > 0 || res.Truncated {
		return fmt.Errorf("%d files were not imported", n)
	}

	return nil
}

func importCmd(args []string) error {
	fs := newFlags("import")
	strip := fs.Int("strip", 0, "drop this many leading directories from every path (a GitHub archive wraps everything in one)")

	prefix := fs.String("prefix", "", "put this in front of every document path")
	if err := fs.Parse(reorder(args, "strip", "prefix")); err != nil {
		return err
	}

	if fs.NArg() != 2 {
		return errors.New("usage: marquire import [-strip n] [-prefix p/] <db> <archive.zip|archive.tar.gz>")
	}

	f, err := os.Open(fs.Arg(1))
	if err != nil {
		return err
	}
	defer f.Close()

	if info, err := f.Stat(); err == nil && info.Size() > 32<<20 {
		return fmt.Errorf("%s is %d MiB; the limit is 32 MiB: split it, or use `marquire upload` on the unpacked folder", fs.Arg(1), info.Size()>>20)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	res, err := c.Import(ctx, d.ID, f, client.ImportOptions{Strip: *strip, Prefix: *prefix})
	if err != nil {
		return err
	}

	return report(res, 0)
}

func rmDocCmd(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: marquire rm-doc <db> <path>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, args[0])
	if err != nil {
		return err
	}

	return done(c.DeleteDocument(ctx, d.ID, args[1]), "deleted %s", args[1])
}

// tagList is a document's tags, which the service gives as a JSON array, as they read.
func tagList(raw string) string {
	var tags []string
	if json.Unmarshal([]byte(raw), &tags) != nil {
		return raw
	}

	return strings.Join(tags, ", ")
}

func docsCmd(args []string) error {
	fs := newFlags("docs")
	n := fs.Int("n", 100, "at most this many documents (up to 1000)")

	after := fs.String("after", "", "only paths after this one, to page through")
	if err := fs.Parse(reorder(args, "n", "after")); err != nil {
		return err
	}

	if fs.NArg() < 1 || fs.NArg() > 2 {
		return errors.New("usage: marquire docs <db> [prefix] [-n 100] [-after path]")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	prefix := ""
	if fs.NArg() == 2 {
		prefix = fs.Arg(1)
	}

	docs, err := c.ListDocuments(ctx, d.ID, prefix, *after, *n)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(docs)
	}
	w := newTable("no documents: marquire upload <db> <dir>")
	fmt.Fprintln(w, "PATH\tTITLE\tTAGS")

	for _, x := range docs {
		fprintf(w, "%s\t%s\t%s\n", x.Path, x.Title, tagList(x.Tags))
	}

	return w.Flush()
}

func searchCmd(args []string) error {
	fs := newFlags("search")

	n := fs.Int("n", 0, "at most this many matches: 20 unless given, up to 1000; with -all, 5 from each database, up to 50")
	all := fs.Bool("all", false, "search every database but branches; each one searched counts as a query")
	wake := fs.Bool("wake", false, "with -all: also start and search the databases that are not running")

	if err := fs.Parse(reorder(args, "n")); err != nil {
		return err
	}

	if want := map[bool]int{true: 1, false: 2}[*all]; fs.NArg() != want || (*wake && !*all) {
		return errors.New(`usage: marquire search <db> "words" [-n 20], or marquire search -all "words" [-n 5] [-wake]`)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()

	if *all {
		return searchAll(ctx, c, fs.Arg(0), *n, *wake)
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	hits, err := c.Search(ctx, d.ID, fs.Arg(1), *n)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(hits)
	}

	printHits("", hits)

	if len(hits) == 0 {
		fmt.Fprintln(os.Stderr, "no matches")
	}

	return nil
}

func searchAll(ctx context.Context, c *client.Client, words string, n int, wake bool) error {
	res, err := c.SearchAll(ctx, words, n, wake)
	if err != nil {
		return err
	}

	found := 0

	if asJSON {
		if err := writeJSON(res); err != nil {
			return err
		}
	} else {
		for _, d := range res.Databases {
			printHits(d.Name+":", d.Items)
			found += len(d.Items)
		}

		if found == 0 {
			fprintf(os.Stderr, "no matches in the %d searched\n", len(res.Databases))
		}

		for _, d := range res.Skipped {
			if d.Reason == "not_running" {
				fprintf(os.Stderr, "not searched: %s is not running (-wake starts it)\n", d.Name)
			} else {
				fprintf(os.Stderr, "not searched: %s (%s)\n", d.Name, d.Reason)
			}
		}

		for _, d := range res.Failed {
			fprintf(os.Stderr, "not searched: %s: %s\n", d.Name, d.Detail)
		}
	}

	if len(res.Failed) > 0 && len(res.Databases) == 0 {
		return errors.New("no database could be searched")
	}

	return nil
}

// printHits lists matches, each path after prefix.
func printHits(prefix string, hits []client.SearchHit) {
	for _, h := range hits {
		text := strings.Join(strings.Fields(h.Content), " ")
		if r := []rune(text); len(r) > 100 {
			text = string(r[:100]) + "…"
		}

		where := prefix + h.Path
		if h.Section != "" {
			where += "#" + h.Section
		}
		printf("%s  [%s]  %s\n", where, h.BlockType, text)
	}
}

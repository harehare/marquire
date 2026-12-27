package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/harehare/marquire/client"
)

func historyCmd(args []string) error {
	fs := newFlags("history")
	show := fs.String("show", "", "print the document as it was in this version")
	diff := fs.String("diff", "", "print what this version changed")
	deleted := fs.Bool("deleted", false, "list the deleted documents that can be restored")
	forget := fs.Bool("clear", false, "forget the versions of the document, for good")
	all := fs.Bool("all", false, "with -clear: of every document")

	if err := fs.Parse(reorder(args, "show", "diff")); err != nil {
		return err
	}

	want := 2
	if *deleted || (*forget && *all) {
		want = 1
	}

	modes := 0
	for _, on := range []bool{*show != "", *diff != "", *deleted, *forget} {
		if on {
			modes++
		}
	}

	if fs.NArg() != want || modes > 1 || (*all && !*forget) {
		return errors.New("usage: marquire history <db> <path> [-show version | -diff version | -clear], or marquire history <db> -deleted | -clear -all")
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
	path := fs.Arg(1)

	switch {
	case *deleted:
		docs, err := c.DeletedDocuments(ctx, d.ID)
		if err != nil {
			return err
		}

		if asJSON {
			return writeJSON(docs)
		}
		w := newTable("no deleted documents to restore")
		fmt.Fprintln(w, "PATH\tDELETED")

		for _, x := range docs {
			fprintf(w, "%s\t%s\n", x.Path, x.Time.Local().Format(time.DateTime))
		}

		return w.Flush()
	case *forget:
		of := path
		if *all {
			of = "every document"
		}

		return done(c.ClearDocumentHistory(ctx, d.ID, path), "forgot the versions of %s", of)
	case *show != "":
		text, err := c.ReadDocumentVersion(ctx, d.ID, path, *show)
		if err != nil {
			return err
		}
		fmt.Print(cleanLines(text))

		return nil
	}

	vs, err := c.DocumentVersions(ctx, d.ID, path)
	if err != nil {
		return err
	}

	if *diff != "" {
		at := slices.IndexFunc(vs, func(v client.DocumentVersion) bool { return v.Version == *diff })
		if at < 0 {
			return fmt.Errorf("no version %s of %s is kept", *diff, path)
		}

		var texts [2]string // before, after

		for i, v := range vs[at:min(at+2, len(vs))] {
			if v.Kind == "delete" {
				continue
			}

			if texts[1-i], err = c.ReadDocumentVersion(ctx, d.ID, path, v.Version); err != nil {
				return err
			}
		}

		for _, l := range client.DiffText(texts[0], texts[1]) {
			if l.Op != " " {
				printf("%s %s\n", l.Op, l.Text)
			}
		}

		return nil
	}

	if asJSON {
		return writeJSON(vs)
	}

	if len(vs) == 0 && (d.Config.DocumentHistory == nil || !*d.Config.DocumentHistory) {
		fprintf(os.Stderr, "versions are not kept: marquire db document-history %s on\n", d.Name)
		return nil
	}
	w := newTable("no versions yet: one is kept at the next change")
	fmt.Fprintln(w, "VERSION\tTIME\tMADE BY\tBYTES")

	for _, v := range vs {
		fprintf(w, "%s\t%s\t%s\t%d\n", v.Version, v.Time.Local().Format(time.DateTime), v.Kind, v.Size)
	}

	return w.Flush()
}

func restoreDocCmd(args []string) error {
	fs := newFlags("restore-doc")
	version := fs.String("version", "", "which version (see history); a deleted document needs none")

	if err := fs.Parse(reorder(args, "version")); err != nil {
		return err
	}

	if fs.NArg() != 2 {
		return errors.New("usage: marquire restore-doc <db> <path> [-version version]")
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

	return done(c.RestoreDocument(ctx, d.ID, fs.Arg(1), *version), "restored %s", fs.Arg(1))
}

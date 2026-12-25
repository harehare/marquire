package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/harehare/marquire/client"
)

// dbBranch makes a branch.
func dbBranch(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db branch")

	ttl := fs.Duration("ttl", 0, "how long the branch lives (5m to 720h; default 168h)")
	if err := fs.Parse(reorder(args[1:], "ttl")); err != nil || fs.NArg() != 2 {
		return errors.New("usage: marquire db branch <db> <name> [-ttl 168h]")
	}

	src, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	nd, err := c.Branch(ctx, src.ID, fs.Arg(1), *ttl)
	if err != nil {
		return err
	}
	say(nd.ID)

	return nil
}

// dbMerge publishes a branch on its source.
func dbMerge(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db merge")
	dry := fs.Bool("n", false, "only show what differs between the source and the branch; change nothing")
	patch := fs.Bool("p", false, "with -n, also show what changed in each document")
	bypass := fs.Bool("bypass-review", false, "merge without the approval the source requires (owners and admins)")

	if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db merge <branch> [-n [-p]] [-bypass-review]  (it is published on the database it was made from)")
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if *dry {
		return previewBranch(ctx, c, d, "merge publishes the branch's side of it", *patch)
	}

	fmt.Fprintln(os.Stderr, "merging; the branch and the database it was made from are stopped until it is done")

	merge := c.Merge
	if *bypass {
		merge = c.MergeWithoutReview
	}

	if err := merge(ctx, d.ID); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "merged. The branch is as it was: db reset it to take what the source now holds")

	return nil
}

// dbRevert undoes a branch's newest merge.
func dbRevert(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: marquire db revert <branch>  (undoes its newest merge)")
	}

	d, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "undoing the merge; the branch and the database it was made from are stopped until it is done")

	return done(c.RevertMerge(ctx, d.ID), "undone")
}

// dbReset takes a branch back.
func dbReset(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db reset")

	toFork := fs.Bool("to-fork", false, "go back to the commit the branch was cut from, not to its source as it is now")
	dry := fs.Bool("n", false, "only show what differs between the source and the branch; change nothing")
	patch := fs.Bool("p", false, "with -n, also show what changed in each document")

	if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db reset <branch> [-to-fork] [-n [-p]]")
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if *dry {
		note := "reset throws the branch's side away"
		if *toFork {
			note += " (to where it was cut: the source may have changed since, so this over-reports what is lost)"
		}

		return previewBranch(ctx, c, d, note, *patch)
	}

	fmt.Fprintln(os.Stderr, "resetting; the branch is stopped until it is done, and loses its changes")

	return done(c.Reset(ctx, d.ID, *toFork), "reset %s", d.Name)
}

// dbDetach makes a branch standalone.
func dbDetach(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: marquire db detach <branch>")
	}

	d, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "making the branch standalone; it is stopped until that is done")

	return done(c.Detach(ctx, d.ID), "%s is a database of its own", d.Name)
}

// dbDiff compares the documents of two databases.
func dbDiff(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db diff")
	patch := fs.Bool("p", false, "also show what changed in each document")

	if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 2 {
		return errors.New("usage: marquire db diff <before> <after> [-p]  (for a branch: the database it was made from, then the branch)")
	}

	a, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	b, err := c.FindDatabase(ctx, fs.Arg(1))
	if err != nil {
		return err
	}

	d, err := c.DiffDatabases(ctx, a.ID, b.ID)
	if err != nil {
		return err
	}

	if asJSON {
		if !*patch {
			return writeJSON(d)
		}
		docs, err := documentDiffs(ctx, c, a.ID, b.ID, d)
		if err != nil {
			return err
		}

		return writeJSON(struct {
			client.Diff
			Documents []client.DocumentDiff `json:"documents"`
		}{d, docs})
	}

	for _, x := range d.Added {
		printf("+ %s (%d blocks)\n", x.Path, x.BlocksAfter)
	}

	for _, x := range d.Removed {
		printf("- %s (%d blocks)\n", x.Path, x.BlocksBefore)
	}

	for _, x := range d.Changed {
		printf("~ %s (%d of %d blocks differ)\n", x.Path, x.BlocksChanged, max(x.BlocksBefore, x.BlocksAfter))
	}
	printf("%d added, %d removed, %d changed, %d unchanged (documents only)\n", len(d.Added), len(d.Removed), len(d.Changed), d.Unchanged)

	if !*patch {
		return nil
	}

	return printPatches(ctx, c, a.ID, b.ID, d)
}

// maxPatched is how many documents -p shows: each is several queries.
const maxPatched = 20

func documentDiffs(ctx context.Context, c *client.Client, before, after string, d client.Diff) ([]client.DocumentDiff, error) {
	out := []client.DocumentDiff{}

	for _, x := range slices.Concat(d.Added, d.Removed, d.Changed) {
		if len(out) == maxPatched {
			fprintf(os.Stderr, "only the first %d documents are shown\n", maxPatched)
			break
		}

		doc, err := c.DiffDocument(ctx, before, after, x.Path)
		if err != nil {
			return nil, err
		}
		out = append(out, doc)
	}

	return out, nil
}

// patchContext is how many unchanged lines are shown around a changed one.
const patchContext = 3

func printPatches(ctx context.Context, c *client.Client, before, after string, d client.Diff) error {
	docs, err := documentDiffs(ctx, c, before, after, d)
	if err != nil {
		return err
	}

	for _, doc := range docs {
		printf("\n=== %s\n", doc.Path)
		shown := false
		last := -1

		for i, l := range doc.Lines {
			near := slices.ContainsFunc(doc.Lines[max(i-patchContext, 0):min(i+patchContext+1, len(doc.Lines))], func(x client.DiffLine) bool { return x.Op != " " })
			if !near {
				continue
			}

			if shown && i > last+1 {
				say("...")
			}
			printf("%s%s\n", l.Op, l.Text)
			shown, last = true, i
		}

		for _, l := range doc.Links {
			printf("%s%s\n", l.Op, l.Text)
		}

		if !shown && len(doc.Links) == 0 {
			say("(it differs in something that is not shown as text)")
		}
	}

	return nil
}

// previewBranch prints what differs between a branch and the database it was made from: + only in the
// branch, - only in the source, ~ in both and different. It is what db merge -n and db reset -n show
// instead of acting. It reads both with a query each, and wakes both.
func previewBranch(ctx context.Context, c *client.Client, branch client.Database, note string, patch bool) error {
	if branch.Branch == nil {
		return fmt.Errorf("%s is not a branch", branch.Name)
	}

	d, err := c.DiffDatabases(ctx, branch.Branch.DatabaseID, branch.ID)
	if err != nil {
		return err
	}

	for _, x := range d.Added {
		printf("+ %s (%d blocks)\n", x.Path, x.BlocksAfter)
	}

	for _, x := range d.Removed {
		printf("- %s (%d blocks)\n", x.Path, x.BlocksBefore)
	}

	for _, x := range d.Changed {
		printf("~ %s (%d of %d blocks differ)\n", x.Path, x.BlocksChanged, max(x.BlocksBefore, x.BlocksAfter))
	}
	printf("%d only in the branch, %d only in the source, %d differ, %d the same (documents only); %s. Nothing was changed.\n", len(d.Added), len(d.Removed), len(d.Changed), d.Unchanged, note)

	if patch {
		return printPatches(ctx, c, branch.Branch.DatabaseID, branch.ID, d)
	}

	return nil
}

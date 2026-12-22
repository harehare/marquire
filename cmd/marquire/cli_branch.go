package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/harehare/marquire/client"
)

// dbBranch makes a branch.
func dbBranch(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db branch")

	ttl := fs.Duration("ttl", 0, "how long the branch lives (5m to 720h; default 168h)")
	at := fs.String("at", "", "make it from the database as it was then: a time (2026-01-02T15:04:05Z) or how long ago (90m, 36h)")
	if err := fs.Parse(reorder(args[1:], "ttl", "at")); err != nil || fs.NArg() != 2 {
		return errors.New("usage: marquire db branch <db> <name> [-ttl 168h] [-at 2026-01-02T15:04:05Z|90m]")
	}

	from, err := parseAt(*at, time.Now())
	if err != nil {
		return err
	}

	src, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	nd, err := c.BranchAt(ctx, src.ID, fs.Arg(1), *ttl, from)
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

	if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db merge <branch> [-n]  (a branch made with --branch-cow; it is published on the database it was made from)")
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if *dry {
		return previewBranch(ctx, c, d, "merge publishes the branch's side of it")
	}

	fmt.Fprintln(os.Stderr, "merging; the branch and the database it was made from are stopped until it is done")

	if err := c.Merge(ctx, d.ID); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "merged. The branch is as it was: db reset it to take what the source now holds")

	return nil
}

// dbReset takes a branch back.
func dbReset(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db reset")

	toFork := fs.Bool("to-fork", false, "go back to the commit the branch was cut from, not to its source as it is now")
	dry := fs.Bool("n", false, "only show what differs between the source and the branch; change nothing")

	if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db reset <branch> [-to-fork] [-n]")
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

		return previewBranch(ctx, c, d, note)
	}

	fmt.Fprintln(os.Stderr, "resetting; the branch is stopped until it is done, and loses its changes")

	return c.Reset(ctx, d.ID, *toFork)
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

	return c.Detach(ctx, d.ID)
}

// dbDiff compares the documents of two databases.
func dbDiff(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 3 {
		return errors.New("usage: marquire db diff <before> <after>  (for a branch: the database it was made from, then the branch)")
	}

	a, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}

	b, err := c.FindDatabase(ctx, args[2])
	if err != nil {
		return err
	}

	d, err := c.DiffDatabases(ctx, a.ID, b.ID)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(d)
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

	return nil
}

// previewBranch prints what differs between a branch and the database it was made from: + only in the
// branch, - only in the source, ~ in both and different. It is what db merge -n and db reset -n show
// instead of acting. It reads both with a query each, and wakes both.
func previewBranch(ctx context.Context, c *client.Client, branch client.Database, note string) error {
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

	return nil
}

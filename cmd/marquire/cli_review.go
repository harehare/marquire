package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/harehare/marquire/client"
)

const reviewUsage = "usage: marquire db review ls | request <branch> [-title t] | show <branch> [-p] | approve <branch> -revision n | close <branch>"

// dbReview asks for, looks at and approves reviews of branches.
func dbReview(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 2 {
		return errors.New(reviewUsage)
	}

	fs := newFlags("db review")
	title := fs.String("title", "", "what the branch is for")
	patch := fs.Bool("p", false, "also show what changed in each document")
	revision := fs.String("revision", "", "the revision you looked at, as `show` prints it")

	if err := fs.Parse(reorder(args[2:], "title", "revision")); err != nil {
		return errors.New(reviewUsage)
	}

	if args[1] == "ls" {
		all, err := c.ListReviews(ctx)
		if err != nil {
			return err
		}

		if asJSON {
			return writeJSON(all)
		}
		w := newTable("no open reviews")
		fmt.Fprintln(w, "BRANCH\tREQUESTED BY\tAPPROVED BY\tTITLE")

		for _, r := range all {
			fprintf(w, "%s\t%s\t%s\t%s\n", r.Branch, r.RequestedBy, r.ApprovedBy, r.Title)
		}

		return w.Flush()
	}

	if fs.NArg() != 1 {
		return errors.New(reviewUsage)
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	switch args[1] {
	case "request":
		r, err := c.RequestReview(ctx, d.ID, strings.TrimSpace(*title))
		if err != nil {
			return err
		}

		if asJSON {
			return writeJSON(r)
		}
		fprintf(os.Stderr, "asked. Another member signs in and runs: marquire db review show %s -p\n", d.Name)

		return nil
	case "show":
		// The revision is read first: a write after this is not covered by approving it.
		r, err := c.GetReview(ctx, d.ID)
		if err != nil {
			return err
		}

		if asJSON {
			return writeJSON(r)
		}
		printf("%s: %q asked for by %s, revision %d\n", r.Branch, r.Title, r.RequestedBy, r.Revision)

		if len(r.ChangedBy) > 0 {
			printf("changed by %s\n", strings.Join(r.ChangedBy, ", "))
		}

		if r.Approved {
			printf("approved by %s\n", r.ApprovedBy)
		} else {
			say("not approved")
		}

		if err := previewBranch(ctx, c, d, "merge publishes the branch's side of it", *patch); err != nil {
			return err
		}

		if !r.Approved {
			printf("to approve this: marquire db review approve %s -revision %d\n", r.Branch, r.Revision)
		}

		return nil
	case "approve":
		n, err := strconv.ParseInt(*revision, 10, 64)
		if err != nil {
			return errors.New("give the revision you looked at: marquire db review show " + d.Name + " prints it")
		}

		if _, err := c.ApproveReview(ctx, d.ID, n); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "approved")

		return nil
	case "close":
		return done(c.CloseReview(ctx, d.ID), "closed")
	}

	return errors.New(reviewUsage)
}

// dbRequireReview turns the requirement of a review on or off.
func dbRequireReview(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db " + args[0])
	admins := fs.Bool("admins-only", false, "only owners and admins approve")

	if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
		return fmt.Errorf("usage: marquire db %s <db>", args[0])
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	on := args[0] == "require-review"
	byAdmins := on && *admins

	_, err = c.UpdateDatabase(ctx, d.ID, client.DatabasePatch{Config: &client.DatabaseConfig{RequireReview: &on, ReviewByAdmins: &byAdmins}})
	if on {
		return done(err, "%s takes a branch's changes only once approved", d.Name)
	}

	return done(err, "%s takes changes without approval", d.Name)
}

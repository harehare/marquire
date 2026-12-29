package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/harehare/marquire/client"
)

const dbChecksUsage = "usage: marquire db checks <db> [-run] | <db> add <check|saved query> [-every day|week|manual] | <db> rm <check|saved query>"

var builtinChecks = []string{"broken-links", "unlinked", "no-heading", "no-tags"}

// dbChecks shows what the checks of a database found, runs them, or changes which there are. It ends
// with an error if one found something, so a script can go by it.
func dbChecks(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db checks")
	run := fs.Bool("run", false, "run them now")
	every := fs.String("every", client.EveryDay, "with add: day, week, or manual to run it only when asked")

	if err := fs.Parse(reorder(args[1:], "every")); err != nil || fs.NArg() != 1 && fs.NArg() != 3 {
		return errors.New(dbChecksUsage)
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if fs.NArg() == 3 {
		id := fs.Arg(2)

		if !slices.Contains(builtinChecks, id) {
			q, err := c.FindSavedQuery(ctx, d.ID, id)
			if err != nil {
				return fmt.Errorf("%q is not a check (%s): %w", id, strings.Join(builtinChecks, ", "), err)
			}
			id = q.ID
		}

		switch fs.Arg(1) {
		case "add":
			_, err := c.SetCheck(ctx, d.ID, id, *every)
			return done(err, "%s has the check %s", d.Name, fs.Arg(2))
		case "rm":
			return done(c.DeleteCheck(ctx, d.ID, id), "%s no longer has the check %s", d.Name, fs.Arg(2))
		}

		return errors.New(dbChecksUsage)
	}
	read := c.ListChecks
	if *run {
		read = c.RunChecks
	}

	all, err := read(ctx, d.ID)
	if err != nil {
		return err
	}
	bad := 0

	for _, x := range all {
		if x.State == "found" || x.State == "failed" {
			bad++
		}
	}

	if asJSON {
		if err := writeJSON(all); err != nil {
			return err
		}
	} else if err := printChecks(all); err != nil {
		return err
	}

	if bad > 0 {
		return fmt.Errorf("%d of %d checks found something", bad, len(all))
	}

	return nil
}

func printChecks(all []client.Check) error {
	w := newTable("no checks: marquire db checks <db> add broken-links")
	fmt.Fprintln(w, "CHECK\tEVERY\tSTATE\tFOUND\tRUN")

	for _, x := range all {
		at := "-"
		if x.RunTime != nil {
			at = x.RunTime.Local().Format("2006-01-02 15:04")
		}
		fprintf(w, "%s\t%s\t%s\t%d\t%s\n", x.Name, x.Every, strings.ReplaceAll(x.State, "_", " "), x.Found, at)
	}

	if err := w.Flush(); err != nil {
		return err
	}

	for _, x := range all {
		if x.State != "found" && x.State != "failed" {
			continue
		}
		fmt.Println()
		say(x.Name + ":")

		if x.Detail != "" {
			say("  " + x.Detail)
		}

		for _, row := range x.Rows {
			say("  " + checkRow(row))
		}

		if more := x.Found - len(x.Rows); more > 0 {
			say(fmt.Sprintf("  and %d more", more))
		}
	}

	return nil
}

// checkRow is a row on a line: its path first, then the rest by name.
func checkRow(row map[string]any) string {
	var keys, out []string
	for k := range row {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(b2i(a != "path"), b2i(b != "path")), cmp.Compare(a, b))
	})

	for _, k := range keys {
		v := strings.Join(strings.Fields(fmt.Sprint(row[k])), " ")
		if k != "path" {
			v = k + "=" + v
		}
		out = append(out, v)
	}

	return strings.Join(out, "  ")
}

func b2i(b bool) int {
	if b {
		return 1
	}

	return 0
}

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/harehare/marquire/client"
)

// dbCommands are what follows `marquire db`. Each gets the arguments from its own name on.
var dbCommands = map[string]func(context.Context, *client.Client, []string) error{
	"ls":                dbLs,
	"create":            dbCreate,
	"protect":           dbProtect,
	"unprotect":         dbProtect,
	"review":            dbReview,
	"require-review":    dbRequireReview,
	"no-require-review": dbRequireReview,
	"branch":            dbBranch,
	"merge":             dbMerge,
	"reset":             dbReset,
	"revert":            dbRevert,
	"compact":           dbCompact,
	"detach":            dbDetach,
	"wake":              dbWake,
	"diff":              dbDiff,
	"insights":          dbInsights,
	"searches":          dbSearches,
	"search-log":        dbSwitch,
	"semantic-search":   dbSwitch,
	"metrics":           dbMetrics,
	"rm":                dbRm,
	"deleted":           dbDeleted,
	"undelete":          dbUndelete,
	"purge":             dbPurge,
	"rotate-key":        dbRotateKey,
}

func dbCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire db ls | create <name> [-idle-after s] | branch <db> <name> [-ttl 168h] | merge <branch> [-n [-p]] [-bypass-review] | reset <branch> [-to-fork] [-n [-p]] | revert <branch> | detach <branch> | protect <db> | unprotect <db> | require-review <db> [-admins-only] | no-require-review <db> | review ls|request|show|approve|close | compact <db> | wake <db> [-wait] | diff <before> <after> [-p] | insights <db> [-sort total_time|count|max_time|errors|bytes_out] [-days 7] [-n 20] | searches <db> [-empty] [-days 7] [-n 20] | search-log <db> on|off | semantic-search <db> on|off | metrics <db> [-range 1h|24h|7d] | rotate-key <db> [-revoke-previous] | rm [-purge] <db> | deleted | undelete <id|name> [new name] | purge <id|name>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(6 * time.Minute)
	defer cancel()

	run, ok := dbCommands[args[0]]
	if !ok {
		return fmt.Errorf("unknown db command %q", args[0])
	}

	return run(ctx, c, args)
}

// dbLs lists the databases.
func dbLs(ctx context.Context, c *client.Client, args []string) error {
	dbs, err := c.ListDatabases(ctx)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(dbs)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tID\tSTATE\tCREATED\tBRANCH OF")

	for _, d := range dbs {
		of := ""
		if d.Branch != nil {
			of = d.Branch.DatabaseID + " until " + d.Branch.ExpireTime
		}
		fprintf(w, "%s\t%s\t%s\t%s\t%s\n", d.Name, d.ID, d.State, d.CreateTime, of)
	}

	return w.Flush()
}

// dbCreate makes one.
func dbCreate(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db create")

	idle := fs.Int("idle-after", -1, "seconds without a query before it scales to zero (30 and up; 0 keeps it running; default: the service's)")
	if err := fs.Parse(reorder(args[1:], "idle-after")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db create <name> [-idle-after s]")
	}

	spec := client.DatabaseSpec{Name: fs.Arg(0)}
	if *idle >= 0 {
		spec.Config = &client.DatabaseConfig{IdleAfterS: idle}
	}

	d, err := c.CreateDatabaseWith(ctx, spec)
	if err != nil {
		return err
	}
	say(d.ID)

	return nil
}

// dbProtect turns protection on or off.
func dbProtect(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: marquire db %s <db>", args[0])
	}

	src, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}
	on := args[0] == "protect"

	_, err = c.UpdateDatabase(ctx, src.ID, client.DatabasePatch{Config: &client.DatabaseConfig{Protected: &on}})

	return err
}

// dbCompact rewrites the store without its garbage.
func dbCompact(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: marquire db compact <db>")
	}

	d, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "compacting; the database is stopped until it is done")

	return c.Compact(ctx, d.ID)
}

// dbWake starts a stopped database.
func dbWake(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db wake")

	wait := fs.Bool("wait", false, "wait until it serves queries, showing its phase")
	if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db wake <db> [-wait]")
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if !*wait {
		state, err := c.Wake(ctx, d.ID)
		if err != nil {
			return err
		}
		say(state)

		return nil
	}

	last := ""

	if err := c.WakeAndWait(ctx, d.ID, func(p string) {
		if p != last {
			fprintf(os.Stderr, "phase: %s\n", p)
			last = p
		}
	}); err != nil {
		return err
	}
	fmt.Println("running")

	return nil
}

// dbRm deletes a database.
func dbRm(ctx context.Context, c *client.Client, args []string) error {
	rest, purge := args[1:], false
	if len(rest) > 0 && (rest[0] == "-purge" || rest[0] == "--purge") {
		rest, purge = rest[1:], true
	}

	if len(rest) != 1 {
		return errors.New("usage: marquire db rm [-purge] <db>")
	}

	d, err := c.FindDatabase(ctx, rest[0])
	if err != nil {
		return err
	}

	if purge {
		return c.DeleteDatabaseNow(ctx, d.ID)
	}

	return c.DeleteDatabase(ctx, d.ID)
}

// dbDeleted lists the deleted ones.
func dbDeleted(ctx context.Context, c *client.Client, args []string) error {
	list, err := c.ListDeletedDatabases(ctx)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(list)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAME\tREMOVED AT")

	for _, d := range list {
		fprintf(w, "%s\t%s\t%s\n", d.ID, d.Name, d.PurgeTime)
	}

	return w.Flush()
}

// dbUndelete brings a deleted one back.
func dbUndelete(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 && len(args) != 3 {
		return errors.New("usage: marquire db undelete <id|name> [new name]")
	}

	d, err := findDeleted(ctx, c, args[1])
	if err != nil {
		return err
	}
	name := ""

	if len(args) == 3 {
		name = args[2]
	}
	_, err = c.UndeleteDatabase(ctx, d.ID, name)

	return err
}

// dbPurge removes a deleted one for good.
func dbPurge(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: marquire db purge <id|name>")
	}

	d, err := findDeleted(ctx, c, args[1])
	if err != nil {
		return err
	}

	return c.PurgeDatabase(ctx, d.ID)
}

// findDeleted is the deleted database with that ID or name. Names are free to be used again once
// deleted, so two can share one; those are told apart by ID.
func findDeleted(ctx context.Context, c *client.Client, idOrName string) (client.Database, error) {
	list, err := c.ListDeletedDatabases(ctx)
	if err != nil {
		return client.Database{}, err
	}
	var named []client.Database

	for _, d := range list {
		if d.ID == idOrName {
			return d, nil
		}

		if d.Name == idOrName {
			named = append(named, d)
		}
	}

	switch len(named) {
	case 1:
		return named[0], nil
	case 0:
		return client.Database{}, fmt.Errorf("no deleted database %q", idOrName)
	}

	return client.Database{}, fmt.Errorf("%d deleted databases are named %q: use the ID (marquire db deleted)", len(named), idOrName)
}

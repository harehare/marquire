package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/harehare/marquire/client"
)

const dbAccessUsage = "usage: marquire db access <db> [<email|user-id> none|read|write|default]"

// dbAccess shows what each member may do with a database, or sets it for one.
func dbAccess(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 && len(args) != 4 {
		return errors.New(dbAccessUsage)
	}

	d, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}

	if len(args) == 4 {
		org, err := orgID(ctx, c)
		if err != nil {
			return err
		}

		id, err := memberID(ctx, c, org, args[2])
		if err != nil {
			return err
		}

		if args[3] == "default" {
			return done(c.ResetDatabaseAccess(ctx, d.ID, id), "%s has the organization's default on %s", args[2], d.Name)
		}

		_, err = c.SetDatabaseAccess(ctx, d.ID, id, args[3])

		return done(err, "%s has %s access to %s", args[2], args[3], d.Name)
	}

	all, err := c.ListDatabaseAccess(ctx, d.ID)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(all)
	}
	w := newTable("")
	fmt.Fprintln(w, "EMAIL\tROLE\tACCESS\tFROM")

	for _, a := range all {
		from := "the organization"

		switch {
		case a.Own:
			from = "this database"
		case a.Role != "member":
			from = "the role"
		}
		fprintf(w, "%s\t%s\t%s\t%s\n", a.Email, a.Role, a.Access, from)
	}

	return w.Flush()
}

package main

import (
	"errors"
	"fmt"
	"os"
	"text/tabwriter"
	"time"
)

const opUsage = "usage: marquire op ls [db] [-n 20] | cancel <operation-id>"

// opCmd shows and cancels the work the service is doing on databases.
func opCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(opUsage)
	}

	fs := newFlags("op")
	n := fs.Int("n", 20, "at most this many (up to 200)")

	if err := fs.Parse(reorder(args[1:], "n")); err != nil {
		return errors.New(opUsage)
	}

	if (args[0] == "ls" && fs.NArg() > 1) || (args[0] == "cancel" && fs.NArg() != 1) || (args[0] != "ls" && args[0] != "cancel") {
		return errors.New(opUsage)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	if args[0] == "cancel" {
		return c.CancelOperation(ctx, fs.Arg(0))
	}

	dbID := ""

	if fs.NArg() == 1 {
		d, err := c.FindDatabase(ctx, fs.Arg(0))
		if err != nil {
			return err
		}
		dbID = d.ID
	}

	ops, err := c.ListOperations(ctx, dbID, *n)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(ops)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tTYPE\tSTATE\tTARGET\tERROR")

	for _, o := range ops {
		why := ""
		if o.Error != nil {
			why = o.Error.Detail
		}
		fprintf(w, "%s\t%s\t%s\t%s\t%s\n", o.ID, o.Type, o.State, o.Target, why)
	}

	return w.Flush()
}

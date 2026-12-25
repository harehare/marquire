package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/harehare/marquire/client"
)

// dbQueries lists the saved queries of a database.
func dbQueries(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: marquire db queries <db>")
	}

	d, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}

	all, err := c.ListSavedQueries(ctx, d.ID)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(all)
	}
	w := newTable("no saved queries: the console's Query tab saves them")
	fmt.Fprintln(w, "NAME\tSEEN BY\tAUTHOR\tID\tQUERY")

	for _, q := range all {
		fprintf(w, "%s\t%s\t%s\t%s\t%s\n", q.Name, map[bool]string{true: "organization", false: "only you"}[q.Visibility == "organization"], author(q), q.ID,
			shorten(strings.Join(strings.Fields(q.Query), " "), cellWidth))
	}

	return w.Flush()
}

func author(q client.SavedQuery) string {
	switch {
	case q.Mine:
		return "you"
	case q.Author == "":
		return "a former member"
	}

	return q.Author
}

// findSaved is the saved query of that ID or name. One of someone else's is shown: it is their text,
// and may have changed since it was last run.
func findSaved(ctx context.Context, c *client.Client, d client.Database, idOrName string) (client.SavedQuery, error) {
	q, err := c.FindSavedQuery(ctx, d.ID, idOrName)
	if err != nil {
		var p *client.Error
		if errors.As(err, &p) && (p.Status == 404 || p.Status == 409) {
			err = fmt.Errorf("%s\n  marquire db queries %s lists them", p.Detail, d.Name)
		}

		return q, err
	}

	if !q.Mine {
		fprintf(os.Stderr, "running %q, shared by %s: %s\n", q.Name, author(q), strings.Join(strings.Fields(q.Query), " "))
	}

	return q, nil
}

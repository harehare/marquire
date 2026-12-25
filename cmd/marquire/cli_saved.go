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

// findSaved is the query of that ID or name. The caller's own goes before someone else's.
func findSaved(ctx context.Context, c *client.Client, d client.Database, idOrName string) (client.SavedQuery, error) {
	all, err := c.ListSavedQueries(ctx, d.ID)
	if err != nil {
		return client.SavedQuery{}, err
	}
	var named []client.SavedQuery

	for _, q := range all {
		if q.ID == idOrName || (q.Name == idOrName && q.Mine) {
			return q, nil
		}

		if q.Name == idOrName {
			named = append(named, q)
		}
	}

	switch len(named) {
	case 0:
		return client.SavedQuery{}, fmt.Errorf("no saved query %q in %s\n  marquire db queries %s lists them", idOrName, d.Name, d.Name)
	case 1:
		// It is someone else's text, and it may have changed since it was last run.
		fprintf(os.Stderr, "running %q, shared by %s: %s\n", named[0].Name, author(named[0]), strings.Join(strings.Fields(named[0].Query), " "))
		return named[0], nil
	}

	return client.SavedQuery{}, fmt.Errorf("%d members share a query named %q: use its ID\n  marquire db queries %s lists them", len(named), idOrName, d.Name)
}

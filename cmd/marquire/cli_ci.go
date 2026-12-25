package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/harehare/marquire/client"
)

const ciUsage = "usage: marquire ci ls | add <owner/repo> -db a[,b] [-scope db:read,db:write] [-ref refs/heads/main] [-environment name] | rm <id> | token"

// ciToken gets a token for a workflow that was given no secret: MARQUIRE_CI_TRUST names a CI trust
// and the runner vouches for the workflow. It returns "" where there is nothing to do that with.
func ciToken(url string) (string, error) {
	trust := os.Getenv("MARQUIRE_CI_TRUST")
	requestURL, requestToken := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL"), os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN")

	if trust == "" || url == "" {
		return "", nil
	}

	if requestURL == "" || requestToken == "" {
		return "", errors.New("MARQUIRE_CI_TRUST is set, but the runner offers no identity token: give the job `permissions: id-token: write` (pull requests from forks get none)")
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	idToken, err := client.GitHubIDToken(ctx, requestURL, requestToken, url)
	if err != nil {
		return "", err
	}

	return newClient(url, "").ExchangeGitHubToken(ctx, trust, idToken)
}

func ciCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(ciUsage)
	}

	// For a script in a workflow that makes several calls, so that it asks once.
	if args[0] == "token" {
		tok, err := ciToken(loadConfig().URL)
		if err == nil && tok == "" {
			err = errors.New("set MARQUIRE_URL and MARQUIRE_CI_TRUST")
		}

		if err != nil {
			return err
		}
		fmt.Println(tok)

		return nil
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	switch args[0] {
	case "ls":
		trusts, err := c.ListCITrusts(ctx)
		if err != nil {
			return err
		}

		if asJSON {
			return writeJSON(trusts)
		}
		w := newTable("no repository is trusted: marquire ci add <owner/repo> -db <db>")
		fmt.Fprintln(w, "ID\tREPOSITORY\tONLY\tSCOPES\tDATABASES\tLAST USED")

		for _, t := range trusts {
			only, used := "any workflow", "never"
			if t.Ref != "" || t.Environment != "" {
				only = strings.TrimSpace(t.Ref + " " + t.Environment)
			}

			if t.LastUsed != nil {
				used = when(t.LastUsed.Format(time.RFC3339))
			}
			fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Repository, only, strings.Join(t.Scopes, ","), strings.Join(t.DatabaseIDs, ","), used)
		}

		return w.Flush()
	case "add":
		return ciAdd(ctx, c, args[1:])
	case "rm":
		if len(args) != 2 {
			return errors.New(ciUsage)
		}

		return done(c.DeleteCITrust(ctx, args[1]), "removed it; its tokens are revoked")
	}

	return errors.New(ciUsage)
}

func ciAdd(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("ci add")
	dbs := fs.String("db", "", "the databases the workflows may use (with their branches), by name or ID, comma separated")
	scopes := fs.String("scope", "db:read,db:write", "comma separated")
	ref := fs.String("ref", "", "only this ref")
	env := fs.String("environment", "", "only jobs of this environment")

	if err := fs.Parse(reorder(args, "db", "scope", "ref", "environment")); err != nil || fs.NArg() != 1 || *dbs == "" {
		return errors.New(ciUsage)
	}
	t := client.CITrust{Repository: fs.Arg(0), Ref: *ref, Environment: *env, Scopes: strings.Split(*scopes, ",")}

	for _, name := range strings.Split(*dbs, ",") {
		d, err := c.FindDatabase(ctx, name)
		if err != nil {
			return err
		}
		t.DatabaseIDs = append(t.DatabaseIDs, d.ID)
	}

	got, err := c.CreateCITrust(ctx, t)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(got)
	}
	printf("%s\n", got.ID)
	fprintf(os.Stderr, "In the workflow: give the job `permissions: id-token: write` and set MARQUIRE_URL and MARQUIRE_CI_TRUST=%s\n", got.ID)

	if t.Ref == "" && t.Environment == "" {
		fmt.Fprintln(os.Stderr, "Any workflow of the repository that asks for an identity token gets this access; -ref or -environment narrows it.")
	}

	return nil
}

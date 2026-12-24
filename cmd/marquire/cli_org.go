package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/harehare/marquire/client"
)

func usageCmd(args []string) error {
	fs := newFlags("usage")

	month := fs.String("month", "", "UTC month, YYYY-MM (default: this month)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	out, err := c.Usage(ctx, *month)
	if err != nil {
		return err
	}
	printJSON(out)

	return nil
}

// orgID is the organization the saved token acts in.
func orgID(ctx context.Context, c *client.Client) (string, error) {
	me, err := c.Me(ctx)
	return me.Org.ID, err
}

func memberCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire member ls | rm <user-id>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	switch args[0] {
	case "ls":
		ms, err := c.ListMembers(ctx, org)
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSON(ms)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "EMAIL\tROLE\tUSER ID\tJOINED")

		for _, m := range ms {
			fprintf(w, "%s\t%s\t%s\t%s\n", m.Email, m.Role, m.UserID, m.CreateTime)
		}

		return w.Flush()
	case "rm":
		if len(args) != 2 {
			return errors.New("usage: marquire member rm <user-id>")
		}

		return c.RemoveMember(ctx, org, args[1])
	}

	return fmt.Errorf("unknown member command %q", args[0])
}

func inviteCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire invite create <email> [-role member|admin|owner] | ls | rm <id> | accept <token>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	if args[0] == "accept" {
		if len(args) != 2 {
			return errors.New("usage: marquire invite accept <token>")
		}

		o, err := c.AcceptInvitation(ctx, args[1])
		if err != nil {
			return err
		}
		printf("joined %s as %s\n", o.Name, o.Role)

		return nil
	}

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	switch args[0] {
	case "create":
		fs := newFlags("invite create")

		role := fs.String("role", "member", "member, admin or owner")
		if err := fs.Parse(reorder(args[1:], "role")); err != nil {
			return err
		}

		if fs.NArg() != 1 {
			return errors.New("usage: marquire invite create <email> [-role member|admin|owner]")
		}

		inv, err := c.Invite(ctx, org, fs.Arg(0), *role)
		if err != nil {
			return err
		}
		printf("invited %s as %s; the invitation expires %s\n", inv.Email, inv.Role, inv.ExpireTime)

		return nil
	case "ls":
		is, err := c.ListInvitations(ctx, org)
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSON(is)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "EMAIL\tROLE\tID\tEXPIRES")

		for _, i := range is {
			fprintf(w, "%s\t%s\t%s\t%s\n", i.Email, i.Role, i.ID, i.ExpireTime)
		}

		return w.Flush()
	case "rm":
		if len(args) != 2 {
			return errors.New("usage: marquire invite rm <id>")
		}

		return c.RevokeInvitation(ctx, org, args[1])
	}

	return fmt.Errorf("unknown invite command %q", args[0])
}

func activityCmd(args []string) error {
	fs := newFlags("activity")
	action := fs.String("action", "", "only events whose action starts with this (token., invitation., member., ...)")

	n := fs.Int("n", 50, "at most this many events")
	if err := fs.Parse(args); err != nil {
		return err
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	evs, err := c.AuditLog(ctx, org, *action, *n)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(evs)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TIME\tACTION\tACTOR\tTARGET\tDETAIL")

	for _, e := range evs {
		fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.Time, e.Action, e.Actor, e.Target, e.Detail)
	}

	return w.Flush()
}

func webhookCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire webhook ls | create <url> [-events operation.failed,member.joined] [-desc text] | test <id> | log <id> | pause <id> | resume <id> | rm <id>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}
	need1 := func() (string, error) {
		if len(args) != 2 {
			return "", fmt.Errorf("usage: marquire webhook %s <id>", args[0])
		}

		return args[1], nil
	}

	switch args[0] {
	case "ls":
		ws, err := c.ListWebhooks(ctx, org)
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSON(ws)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tENABLED\tEVENTS\tURL")

		for _, x := range ws {
			fprintf(w, "%s\t%v\t%s\t%s\n", x.ID, x.Enabled, strings.Join(x.Events, ","), x.URL)
		}

		return w.Flush()
	case "create":
		fs := newFlags("webhook create")
		events := fs.String("events", "*", "comma-separated: operation.succeeded, operation.failed, member.joined, review.requested, review.approved, or *")

		desc := fs.String("desc", "", "a note")
		if err := fs.Parse(reorder(args[1:], "events", "desc")); err != nil {
			return err
		}

		if fs.NArg() != 1 {
			return errors.New("usage: marquire webhook create <https-url> [-events a,b] [-desc text]")
		}

		made, err := c.CreateWebhook(ctx, org, fs.Arg(0), strings.Split(*events, ","), *desc)
		if err != nil {
			return err
		}
		say(made.Webhook.ID)
		fprintf(os.Stderr, "signing secret (shown only once): %s\n", made.Secret)

		return nil
	case "test":
		id, err := need1()
		if err != nil {
			return err
		}

		_, err = c.TestWebhook(ctx, org, id)
		if err == nil {
			say("queued; see the result with: marquire webhook log " + id)
		}

		return err
	case "log":
		id, err := need1()
		if err != nil {
			return err
		}

		ds, err := c.WebhookDeliveries(ctx, org, id)
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSON(ds)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "TIME\tEVENT\tSTATE\tTRIES\tSTATUS\tERROR")

		for _, d := range ds {
			fprintf(w, "%s\t%s\t%s\t%d\t%d\t%s\n", d.CreateTime, d.EventType, d.State, d.Attempts, d.LastStatus, d.LastError)
		}

		return w.Flush()
	case "pause", "resume":
		id, err := need1()
		if err != nil {
			return err
		}
		_, err = c.SetWebhookEnabled(ctx, org, id, args[0] == "resume")

		return err
	case "rm":
		id, err := need1()
		if err != nil {
			return err
		}

		return c.DeleteWebhook(ctx, org, id)
	}

	return fmt.Errorf("unknown webhook command %q", args[0])
}

const orgUsage = "usage: marquire org ls | create <name>"

// orgCmd lists and makes organizations.
func orgCmd(args []string) error {
	if len(args) == 0 || (args[0] == "ls" && len(args) != 1) || (args[0] == "create" && len(args) != 2) || (args[0] != "ls" && args[0] != "create") {
		return errors.New(orgUsage)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()

	if args[0] == "create" {
		o, err := c.CreateOrg(ctx, args[1])
		if err != nil {
			return err
		}
		say(o.ID)
		fprintf(os.Stderr, "to work in it: marquire login -email <you> -org %s\n", o.ID)

		return nil
	}

	orgs, err := c.ListOrgs(ctx)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(orgs)
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tID\tPLAN\tROLE")

	for _, o := range orgs {
		fprintf(w, "%s\t%s\t%s\t%s\n", o.Name, o.ID, o.Plan, o.Role)
	}

	return w.Flush()
}

const windowUsage = "usage: marquire maintenance show | set <days> <HH:MM> [-for 2h] [-auto-compact] | clear"

// maintenanceCmd manages when scheduled work may run, in UTC.
func maintenanceCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(windowUsage)
	}

	fs := newFlags("maintenance")
	length := fs.Duration("for", 2*time.Hour, "how long the window is open (15m to 24h)")
	compact := fs.Bool("auto-compact", false, "compact stopped databases that would shrink enough")

	if err := fs.Parse(reorder(args[1:], "for")); err != nil {
		return errors.New(windowUsage)
	}

	if (args[0] == "set" && fs.NArg() != 2) || (args[0] != "set" && fs.NArg() != 0) || (args[0] != "set" && args[0] != "show" && args[0] != "clear") {
		return errors.New(windowUsage)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()

	id, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	switch args[0] {
	case "set":
		return c.SetMaintenanceWindow(ctx, id, client.MaintenanceWindow{Days: strings.Split(fs.Arg(0), ","), Start: fs.Arg(1),
			DurationMinutes: int(length.Minutes()), AutoCompact: *compact})
	case "clear":
		return c.DeleteMaintenanceWindow(ctx, id)
	}

	w, err := c.GetMaintenanceWindow(ctx, id)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(w)
	}

	if w == nil {
		say("none: scheduled work runs at any time")
		return nil
	}
	printf("%s from %s UTC for %s, auto-compact %v\n", strings.Join(w.Days, ","), w.Start, time.Duration(w.DurationMinutes)*time.Minute, w.AutoCompact)

	return nil
}

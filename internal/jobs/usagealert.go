package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// UsageAlerter mails an organization's owners and admins when its queries this month reach 80%
// and 100% of the plan's limit, once per threshold per month. If usage jumps past both at once,
// only the 100% mail is sent. Several processes may run it: the claim in the store is atomic, so
// a warning is mailed once.
type UsageAlerter struct {
	Store  store.Store
	Mailer mail.Mailer
	Log    *slog.Logger
	Now    func() time.Time
}

var alertThresholds = []int{80, 100}

// Run checks every interval until ctx ends.
func (a *UsageAlerter) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()

	for {
		if err := a.RunOnce(ctx); err != nil && ctx.Err() == nil {
			a.Log.Error("usage alerts", "error", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *UsageAlerter) RunOnce(ctx context.Context) error {
	now := a.Now().UTC()
	month := now.Format("2006-01")

	orgs, err := a.Store.QueriesByOrg(ctx, month+"-01", now.Format("2006-01-02"))
	if err != nil {
		return err
	}
	var first error

	for _, o := range orgs {
		limit := plan.For(o.Plan, o.Overrides).MaxQueriesPerMonth
		if limit <= 0 {
			continue
		}
		pct := int(o.Queries * 100 / limit)
		top := 0

		for _, th := range alertThresholds {
			if pct >= th {
				top = th
			}
		}

		if top == 0 {
			continue
		}

		if err := a.alert(ctx, o, month, top, limit, now); err != nil {
			a.Log.Error("usage alert", "org_id", o.OrgID, "error", err)

			if first == nil {
				first = err
			}
		}
	}

	return first
}

func (a *UsageAlerter) alert(ctx context.Context, o store.OrgQueries, month string, top int, limit int64, now time.Time) error {
	// Claim every threshold up to the one reached; the warning goes out only if the highest is new.
	fresh := false

	for _, th := range alertThresholds {
		if th > top {
			break
		}

		ok, err := a.Store.ClaimUsageAlert(ctx, o.OrgID, month, th, now)
		if err != nil {
			return err
		}

		if th == top {
			fresh = ok
		}
	}

	if !fresh {
		return nil
	}

	org, err := a.Store.GetOrg(ctx, o.OrgID)
	if err != nil {
		return err
	}
	subject := fmt.Sprintf("Marquire: %s has used %d%% of this month's queries", org.Name, top)

	body := fmt.Sprintf("Your organization %q has made %d of the %d queries its %s plan allows in %s (%d%%).\n\n", org.Name, o.Queries, limit, org.Plan, month, top)
	if top >= 100 {
		body += "Further queries are refused until the month ends or the plan changes.\n"
	} else {
		body += "Queries are refused once the limit is reached. The count starts again on the first of next month (UTC).\n"
	}

	var cursor *store.Cursor
	for {
		members, next, err := a.Store.ListMembers(ctx, o.OrgID, store.Page{Size: 100, After: cursor})
		if err != nil {
			return err
		}

		for _, m := range members {
			if m.Role == store.RoleOwner || m.Role == store.RoleAdmin {
				if err := a.Mailer.Send(ctx, mail.Message{To: m.Email, Subject: subject, Body: body}); err != nil {
					a.Log.Warn("usage alert: send", "org_id", o.OrgID, "error", err)
				}
			}
		}

		if next == nil {
			return nil
		}
		cursor = next
	}
}

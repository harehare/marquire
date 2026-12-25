package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/harehare/marquire/internal/alert"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// UsageAlerter mails an organization's owners and admins when its queries this month reach 80%
// and 100% of the plan's limit, once per threshold per month. If usage jumps past both at once,
// only the 100% mail is sent. It also opens the problem of storage running out. Several processes may run it: the claim in the store is atomic, so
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
	first := a.storage(ctx)

	for _, o := range orgs {
		limits := plan.For(o.Plan, o.Overrides)
		limit := limits.MaxQueriesPerMonth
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

		if err := a.alert(ctx, o, month, top, limits, now); err != nil {
			a.Log.Error("usage alert", "org_id", o.OrgID, "error", err)

			if first == nil {
				first = err
			}
		}
	}

	return first
}

func (a *UsageAlerter) alert(ctx context.Context, o store.OrgQueries, month string, top int, limits plan.Limits, now time.Time) error {
	limit := limits.MaxQueriesPerMonth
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
	subject := fmt.Sprintf("%s has used %d%% of this month's queries", org.Name, top)

	body := fmt.Sprintf("Your organization %q has made %d of the %d queries its %s plan allows in %s (%d%%).\n\n", org.Name, o.Queries, limit, org.Plan, month, top)
	refusedAt := "the limit"

	if limits.QueryOveragePercent > 0 {
		refusedAt = fmt.Sprintf("%d queries, %d%% over the limit", limit+limit*int64(limits.QueryOveragePercent)/100, limits.QueryOveragePercent)
	}

	if top >= 100 && limits.QueryOveragePercent == 0 {
		body += "Further queries are refused until the month ends or the plan changes.\n"
	} else {
		body += "Queries are refused from " + refusedAt + ". The count starts again on the first of next month (UTC).\n"
	}

	return mailTopic(ctx, a.Store, a.Mailer, a.Log, o.OrgID, store.TopicUsage, subject, body)
}

// storage opens and ends the problem of an organization running out of room. It ends a little below
// where it began, so an organization at the edge is not told over and over.
func (a *UsageAlerter) storage(ctx context.Context) error {
	alerts, err := a.Store.ListAllAlerts(ctx)
	if err != nil {
		return err
	}
	open := map[ids.OrgID]map[store.AlertKind]store.Alert{}

	for _, x := range alerts {
		if x.DatabaseID == "" && x.ResolvedAt == nil {
			if open[x.OrgID] == nil {
				open[x.OrgID] = map[store.AlertKind]store.Alert{}
			}
			open[x.OrgID][x.Kind] = x
		}
	}
	var errs []error
	var cursor *store.Cursor

	for {
		orgs, next, err := a.Store.ListOrgs(ctx, store.Page{Size: 200, After: cursor})
		if err != nil {
			return errors.Join(append(errs, err)...)
		}

		for _, o := range orgs {
			errs = append(errs, a.storageOf(ctx, o, open[o.ID]))
		}

		if next == nil {
			return errors.Join(errs...)
		}
		cursor = next
	}
}

func (a *UsageAlerter) storageOf(ctx context.Context, o store.Org, open map[store.AlertKind]store.Alert) error {
	used, err := a.Store.StorageUsed(ctx, o.ID)
	if err != nil {
		return err
	}
	limit := plan.For(o.Plan, o.LimitOverrides).MaxStorageBytes
	near, isNear := open[store.AlertStorageNear]
	_, isFull := open[store.AlertStorageFull]
	over := func(pct int64) bool { return limit > 0 && used >= limit/100*pct }

	return a.Store.Tx(ctx, func(tx store.Store) error {
		raise := func(kind store.AlertKind, quiet bool) error {
			return alert.Raise(ctx, tx, store.Alert{OrgID: o.ID, Kind: kind, Mailed: quiet}, a.Now())
		}

		switch {
		case over(100) && !isFull:
			if err := raise(store.AlertStorageFull, false); err != nil {
				return err
			}

			return raise(store.AlertStorageNear, true) // so that falling back under the limit is not news of its own
		case isFull && !over(95):
			if err := alert.Clear(ctx, tx, o.ID, store.AlertStorageFull, "", a.Now()); err != nil {
				return err
			}
		case over(80) && !isNear:
			return raise(store.AlertStorageNear, false)
		}

		if isNear && !over(75) {
			_, err := tx.DeleteAlert(ctx, near)
			return err
		}

		return nil
	})
}

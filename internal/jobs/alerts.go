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
	"github.com/harehare/marquire/internal/store"
)

// staleBackupAlert is how long a failed backup stays a problem for a database without a schedule.
const staleBackupAlert = 7 * 24 * time.Hour

// tokenWarning is how long before an API token expires its owner is told.
const tokenWarning = 7 * 24 * time.Hour

// Alerts finds the databases that cannot start, drops problems that no longer matter, and mails the
// owners and admins once when a problem opens and once when it is over. Several processes may run it:
// each mail is claimed in the store first. One that cannot be sent is logged, not sent again.
type Alerts struct {
	Store  store.Store
	Mailer mail.Mailer
	Log    *slog.Logger
	Now    func() time.Time
}

// Run calls RunOnce every interval until ctx ends.
func (a *Alerts) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()

	for {
		if err := a.RunOnce(ctx); err != nil && ctx.Err() == nil {
			a.Log.ErrorContext(ctx, "alerts", "error", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *Alerts) RunOnce(ctx context.Context) error {
	failed, err := a.Store.ListFailedInstances(ctx)
	if err != nil {
		return err
	}
	var errs []error

	for _, in := range failed {
		errs = append(errs, a.Store.Tx(ctx, func(tx store.Store) error {
			return alert.Raise(ctx, tx, store.Alert{OrgID: in.OrgID, Kind: store.AlertDatabaseDown, DatabaseID: in.DatabaseID}, a.Now())
		}))
	}

	open, err := a.Store.ListAllAlerts(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}

	for _, x := range open {
		if x.ResolvedAt == nil && x.DatabaseID != "" {
			errs = append(errs, a.review(ctx, x))
		}
	}

	if open, err = a.Store.ListAllAlerts(ctx); err != nil {
		return errors.Join(append(errs, err)...)
	}

	for _, x := range open {
		errs = append(errs, a.tell(ctx, x))
	}
	errs = append(errs, a.warnExpiring(ctx))

	return errors.Join(errs...)
}

// warnExpiring tells the owner of an API token, once, that it stops working soon. It is mail about
// their own credential, so it cannot be turned off.
func (a *Alerts) warnExpiring(ctx context.Context) error {
	now := a.Now()
	due, err := a.Store.ListExpiringTokens(ctx, now, now.Add(tokenWarning), 100)
	if err != nil {
		return err
	}
	var errs []error

	for _, t := range due {
		mine, err := a.Store.MarkTokenExpiryWarned(ctx, t.ID, now)
		if err != nil || !mine {
			errs = append(errs, err)
			continue
		}
		on := t.ExpiresAt.UTC().Format("2006-01-02 15:04") + " UTC"
		body := fmt.Sprintf("Your API token %q (%s…) in the organization %q expires on %s. Whatever uses it is refused from then on.\n\n"+
			"Make a new token, put it where this one is used, and revoke this one: in the console under Tokens, or with marquire token create.\n", t.Name, t.Prefix, t.Org, on)

		if err := a.Mailer.Send(ctx, mail.Message{To: t.Email, Subject: "Marquire: your token " + t.Name + " expires soon", Body: body}); err != nil {
			a.Log.WarnContext(ctx, "alerts: send", "error", err)
		}
	}

	return errors.Join(errs...)
}

// review resolves or drops a database's open problem if it is over or beside the point.
func (a *Alerts) review(ctx context.Context, x store.Alert) error {
	drop := func() error {
		_, err := a.Store.DeleteAlert(ctx, x)
		return err
	}

	d, err := a.Store.GetDatabaseAny(ctx, x.DatabaseID)
	if errors.Is(err, store.ErrNotFound) || err == nil && d.State != store.DatabaseActive {
		return drop()
	} else if err != nil {
		return err
	}

	if id, ok := x.Kind.Check(); ok {
		if _, err := a.Store.GetCheck(ctx, x.DatabaseID, id); errors.Is(err, store.ErrNotFound) {
			return drop()
		} else if err != nil {
			return err
		}

		return nil
	}

	if x.Kind == store.AlertDatabaseDown {
		in, err := a.Store.GetInstance(ctx, x.DatabaseID)
		if errors.Is(err, store.ErrNotFound) {
			return drop()
		} else if err != nil || in.Phase != store.PhaseRunning {
			return err
		}

		return a.Store.Tx(ctx, func(tx store.Store) error { return alert.Clear(ctx, tx, x.OrgID, x.Kind, x.DatabaseID, a.Now()) })
	}

	p, err := a.Store.GetBackupPolicy(ctx, x.OrgID, x.DatabaseID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}

	if (err != nil || !p.Enabled) && (x.Kind == store.AlertBackupSkipped || a.Now().Sub(x.OpenedAt) > staleBackupAlert) {
		return drop()
	}

	return nil
}

func (a *Alerts) tell(ctx context.Context, x store.Alert) error {
	if x.ResolvedAt == nil && x.Mailed {
		return nil
	}
	claim := a.Store.DeleteAlert
	if x.ResolvedAt == nil {
		claim = a.Store.MarkAlertMailed
	}

	mine, err := claim(ctx, x)
	if err != nil || !mine || x.ResolvedAt != nil && !x.Mailed { // over before anyone was told of it
		return err
	}

	name, err := alertSubject(ctx, a.Store, x)
	if err != nil {
		return err
	}

	t := alert.Describe(x.Kind, name)
	subject, body := t.Title, t.Title+".\n\n"

	if x.ResolvedAt != nil {
		subject, body = t.Resolved, t.After+"\n"
		if _, ok := x.Kind.Check(); ok { // which one
			body += "\n" + x.Detail + "\n"
		}
	} else {
		if x.Detail != "" {
			body += x.Detail + "\n\n"
		}
		body += t.Advice + "\n\nYou get one more mail when this is over.\n"

		if t.Resolved == "" {
			body = t.Title + ".\n\n" + t.Advice + "\n"
		}
	}

	return mailTopic(ctx, a.Store, a.Mailer, a.Log, x.OrgID, t.Topic, subject, body)
}

func alertSubject(ctx context.Context, st store.Store, x store.Alert) (string, error) {
	if x.DatabaseID == "" {
		o, err := st.GetOrg(ctx, x.OrgID)
		return o.Name, err
	}
	d, err := st.GetDatabaseAny(ctx, x.DatabaseID)

	return d.Name, err
}

// mailTopic mails the organization's owners and admins who want to hear about the topic.
func mailTopic(ctx context.Context, st store.Store, m mail.Mailer, log *slog.Logger, org ids.OrgID, topic store.Topic, subject, body string) error {
	to, err := st.ListNotified(ctx, org, topic)
	if err != nil {
		return err
	}
	body += "\nChoose what you are mailed about on your account page in the console.\n"

	for _, addr := range to {
		if err := m.Send(ctx, mail.Message{To: addr, Subject: "Marquire: " + subject, Body: body}); err != nil {
			log.WarnContext(ctx, "notify: send", "org_id", org, "error", err)
		}
	}

	return nil
}

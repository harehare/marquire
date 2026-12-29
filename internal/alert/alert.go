// Package alert records the problems an organization should hear about. A problem is opened once and
// resolved once, however often it is seen: webhooks are told at both, and so is the mail (jobs.Alerts).
package alert

import (
	"context"
	"fmt"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/webhook"
)

func event(a store.Alert) map[string]any {
	ev := map[string]any{"kind": a.Kind.Public(), "detail": a.Detail}
	if id, ok := a.Kind.Check(); ok {
		ev["check"] = id
	}

	if a.DatabaseID != "" {
		ev["database_id"] = a.DatabaseID
	}

	return map[string]any{"alert": ev}
}

// Raise opens the problem, if it is not open. Call it with a transaction's store.
func Raise(ctx context.Context, tx store.Store, a store.Alert, now time.Time) error {
	a.OpenedAt = now

	opened, err := tx.OpenAlert(ctx, a)
	if err != nil || !opened || a.Mailed {
		return err
	}

	return webhook.Emit(ctx, tx, a.OrgID, webhook.AlertOpened, event(a), now)
}

// Clear resolves the problem, if it is open. Call it with a transaction's store.
func Clear(ctx context.Context, tx store.Store, org ids.OrgID, kind store.AlertKind, db ids.DatabaseID, now time.Time) error {
	was, err := tx.ResolveAlert(ctx, org, kind, db, now)
	if err != nil || !was {
		return err
	}

	return webhook.Emit(ctx, tx, org, webhook.AlertResolved, event(store.Alert{Kind: kind, DatabaseID: db}), now)
}

// Text is what people read about a kind of problem.
type Text struct {
	Topic           store.Topic
	Title, Advice   string
	Resolved, After string // the title and the text once it is over
}

// Describe words a problem; name is the database's, or the organization's.
func Describe(kind store.AlertKind, name string) Text {
	if _, ok := kind.Check(); ok {
		return Text{store.TopicDocuments, fmt.Sprintf("A check of %s found something", name), "The database's Checks tab in the console lists it, and marquire db checks does.",
			fmt.Sprintf("A check of %s finds nothing any more", name), "It is clean again."}
	}

	switch kind {
	case store.AlertBackupFailed:
		return Text{store.TopicBackups, fmt.Sprintf("The last backup of %s failed", name), "A backup on a schedule is tried again when the next one is due. You can also take one now.",
			fmt.Sprintf("%s is backed up again", name), "A backup was taken after the one that failed."}
	case store.AlertBackupSkipped:
		return Text{store.TopicBackups, fmt.Sprintf("%s is no longer backed up on its schedule", name), "It has as many backups as the plan allows, and only scheduled ones are removed by themselves. Delete manual backups you no longer need, or keep fewer scheduled ones.",
			fmt.Sprintf("%s is backed up on its schedule again", name), "There is room for scheduled backups again."}
	case store.AlertDatabaseDown:
		return Text{store.TopicDatabases, fmt.Sprintf("%s cannot start", name), "Queries to it fail for now. The service keeps trying to start it. If this lasts, ask whoever runs the service: its log says why.",
			fmt.Sprintf("%s is running again", name), "It takes queries again."}
	case store.AlertStorageNear:
		return Text{store.TopicUsage, fmt.Sprintf("%s has used over 80%% of its storage", name), "At the limit, writes, manual backups and restores are refused. Delete databases or backups you no longer need, or change the plan.", "", ""}
	case store.AlertStorageFull:
		return Text{store.TopicUsage, fmt.Sprintf("%s is out of storage", name), "Writes, manual backups and restores are refused. Delete databases or backups you no longer need, or change the plan.",
			fmt.Sprintf("%s has room for more again", name), "Writes, backups and restores work again."}
	}

	return Text{store.TopicDatabases, string(kind), "", string(kind) + " is over", ""}
}

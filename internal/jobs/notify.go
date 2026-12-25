package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/harehare/marquire/internal/alert"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// notifyRewrite mails an organization's owners and admins how a compaction or a detach ended.
// Both stop the database for a while and are started by the service as well as by a person
// (automatic compaction), so someone should hear of it. The webhook event goes out for every
// operation already; this is the same news for people who have no webhook. It is best effort: a
// mail that cannot be sent is logged, never an error of the operation.
func (w *Worker) notifyRewrite(ctx context.Context, op store.Operation, state store.OperationState) {
	if w.Mailer == nil || (op.Type != store.OpCompactDatabase && op.Type != store.OpDetachDatabase) {
		return
	}
	name := string(dbID(op))

	if d, err := w.Store.GetDatabaseAny(ctx, dbID(op)); err == nil {
		name = d.Name
	}

	what := "compacted"
	if op.Type == store.OpDetachDatabase {
		what = "made standalone"
	}

	var subject, body string

	switch state {
	case store.OperationSucceeded:
		subject = fmt.Sprintf("%s was %s", name, what)
		body = fmt.Sprintf("The database %q was %s. It was stopped while that ran and starts again with the next query. A new base backup was taken (backups/%s).\n", name, what, backupID(op))
	case store.OperationFailed:
		subject = fmt.Sprintf("%s could not be %s", name, what)
		body = fmt.Sprintf("The database %q could not be %s. It serves queries again. Nothing was lost.\n\n"+
			"If its store had already been rewritten when this failed, a new backup was queued at once so the new log is covered; check the database's backups. "+
			"Otherwise the database is as it was. Details are in the operation (%s) and the activity log.\n", name, what, op.ID)
	default:
		return
	}

	if err := mailTopic(ctx, w.Store, w.Mailer, w.Log, op.OrgID, store.TopicDatabases, subject, body); err != nil {
		w.Log.WarnContext(ctx, "notify", "org_id", op.OrgID, "error", err)
	}
}

// backupAlert opens a problem when a backup failed, and ends it with the next good one.
func backupAlert(ctx context.Context, tx store.Store, op store.Operation, state store.OperationState, now time.Time) error {
	if op.Type != store.OpCreateBackup {
		return nil
	}

	switch state {
	case store.OperationSucceeded:
		return alert.Clear(ctx, tx, op.OrgID, store.AlertBackupFailed, dbID(op), now)
	case store.OperationFailed:
		last, err := lastGoodBackup(ctx, tx, op.OrgID, dbID(op))
		if err != nil {
			return err
		}

		return alert.Raise(ctx, tx, store.Alert{OrgID: op.OrgID, Kind: store.AlertBackupFailed, DatabaseID: dbID(op), Detail: last}, now)
	}

	return nil
}

func lastGoodBackup(ctx context.Context, st store.Store, org ids.OrgID, db ids.DatabaseID) (string, error) {
	all, err := allBackups(ctx, st, org, db)
	if err != nil {
		return "", err
	}
	var at time.Time

	for _, b := range all {
		if b.State == store.BackupAvailable && b.CreatedAt.After(at) {
			at = b.CreatedAt
		}
	}

	if at.IsZero() {
		return "It has no good backup.", nil
	}

	return "Its last good backup is from " + at.UTC().Format("2006-01-02 15:04") + " UTC.", nil
}

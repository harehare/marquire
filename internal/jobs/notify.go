package jobs

import (
	"context"
	"fmt"

	"github.com/harehare/marquire/internal/mail"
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
		subject = fmt.Sprintf("Marquire: %s was %s", name, what)
		body = fmt.Sprintf("The database %q was %s. It was stopped while that ran and starts again with the next query. A new base backup was taken (backups/%s).\n", name, what, backupID(op))
	case store.OperationFailed:
		subject = fmt.Sprintf("Marquire: %s could not be %s", name, what)
		body = fmt.Sprintf("The database %q could not be %s. It serves queries again. Nothing was lost.\n\n"+
			"If its store had already been rewritten when this failed, a new backup was queued at once so the new log is covered; check the database's backups. "+
			"Otherwise the database is as it was. Details are in the operation (%s) and the activity log.\n", name, what, op.ID)
	default:
		return
	}

	var cursor *store.Cursor
	for {
		members, next, err := w.Store.ListMembers(ctx, op.OrgID, store.Page{Size: 100, After: cursor})
		if err != nil {
			w.Log.WarnContext(ctx, "notify: list members", "org_id", op.OrgID, "error", err)
			return
		}

		for _, m := range members {
			if m.Role != store.RoleOwner && m.Role != store.RoleAdmin {
				continue
			}

			if err := w.Mailer.Send(ctx, mail.Message{To: m.Email, Subject: subject, Body: body}); err != nil {
				w.Log.WarnContext(ctx, "notify: send", "org_id", op.OrgID, "error", err)
			}
		}

		if next == nil {
			return
		}
		cursor = next
	}
}

package jobs

import (
	"context"
	"errors"

	"github.com/harehare/marquire/internal/store"
)

// expireBranchesBatch bounds the work of one pass; the next pass takes the rest.
const expireBranchesBatch = 100

// ExpireBranches deletes branches whose time is up, through the same operation a person's delete
// makes. It does not wait for a maintenance window: a branch is a scratch copy, and holding its
// storage past its time is the cost the time was there to cap. It returns how many it started
// deleting.
func (s *Scheduler) ExpireBranches(ctx context.Context) (int, error) {
	now := s.Now()

	due, err := s.Store.ListExpiredBranches(ctx, now, expireBranchesBatch)
	if err != nil {
		return 0, err
	}
	n := 0

	var first error

	for _, d := range due {
		err := s.Store.Tx(ctx, func(tx store.Store) error {
			cur, err := tx.GetDatabase(ctx, d.OrgID, d.ID)
			if errors.Is(err, store.ErrNotFound) || (err == nil && cur.State == store.DatabaseDeleting) {
				return nil // gone, or a person deleted it first
			}

			if err != nil {
				return err
			}
			// Being made standalone (or compacted): it is looked at again after.
			if busy, err := tx.HasActiveOperation(ctx, cur.ID.Resource()); err != nil || busy {
				return err
			}
			// Its own branches read its pages: they go first, and it is looked at again after.
			if n, err := tx.CountCowBranches(ctx, cur.ID); err != nil || n > 0 {
				return err
			}
			cur.State = store.DatabaseDeleting
			cur.Version++
			cur.Generation++
			cur.UpdatedAt = now

			if err := tx.UpdateDatabase(ctx, cur); err != nil {
				return err // a conflict means someone changed it just now: the next pass looks again
			}

			if err := tx.CreateOperation(ctx, s.operation(ctx, cur.OrgID, store.OpDeleteDatabase, cur.ID.Resource(), cur.ID.Resource(), now)); err != nil {
				return err
			}
			n++

			return s.audit(ctx, tx, cur.OrgID, store.AuditDatabaseBranchExpire, cur.ID.Resource(), "branch of databases/"+string(cur.BranchedFrom)+" reached its time", now)
		})
		if err != nil && !errors.Is(err, store.ErrConflict) {
			s.Log.ErrorContext(ctx, "scheduler: expire branch", "database_id", d.ID, "tenant", d.OrgID, "error", err)

			if first == nil {
				first = err
			}
		}
	}

	return n, first
}

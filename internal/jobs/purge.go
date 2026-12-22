package jobs

import (
	"context"
	"errors"

	"github.com/harehare/marquire/internal/store"
)

// purgeBatch bounds the work of one pass; the next pass takes the rest.
const purgeBatch = 100

// PurgeDeleted removes for good the deleted databases whose time to be brought back is over. It
// returns how many it started removing. One whose removal failed is picked up again.
func (s *Scheduler) PurgeDeleted(ctx context.Context) (int, error) {
	now := s.Now()

	due, err := s.Store.ListPurgeDue(ctx, now, purgeBatch)
	if err != nil {
		return 0, err
	}
	n := 0

	var first error

	for _, d := range due {
		err := s.Store.Tx(ctx, func(tx store.Store) error {
			_, err := tx.GetDeletedDatabase(ctx, d.OrgID, d.ID)
			if errors.Is(err, store.ErrNotFound) {
				return nil // brought back meanwhile
			}

			if err != nil {
				return err
			}

			if busy, err := tx.HasActiveOperation(ctx, d.ID.Resource()); err != nil || busy {
				return err
			}

			if err := tx.CreateOperation(ctx, s.operation(ctx, d.OrgID, store.OpDeleteDatabase, d.ID.Resource(), d.ID.Resource(), now)); err != nil {
				return err
			}
			n++

			return s.audit(ctx, tx, d.OrgID, store.AuditDatabasePurge, d.ID.Resource(), "the time to bring it back is over", now)
		})
		if err != nil {
			s.Log.ErrorContext(ctx, "scheduler: purge", "database_id", d.ID, "tenant", d.OrgID, "error", err)

			if first == nil {
				first = err
			}
		}
	}

	return n, first
}

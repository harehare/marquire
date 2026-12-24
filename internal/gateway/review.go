package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// underReview says whether a branch has a review open, and whether it is being merged just now.
func (g *Gateway) underReview(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID) (open, merging bool, err error) {
	r, err := g.Store.GetReview(ctx, orgID, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, false, nil
	}

	if err != nil || r.MergeOp == "" {
		return err == nil, false, err
	}

	op, err := g.Store.GetOperation(ctx, orgID, r.MergeOp)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return true, false, nil
	case err != nil:
		return false, false, err
	}
	running := op.State == store.OperationPending || op.State == store.OperationRunning

	return op.State != store.OperationSucceeded, running, nil
}

// beginReviewedWrite notes that documents of a branch are changing, and returns what notes that
// they have stopped. An approval is of the branch as it was, so both move it on.
func (g *Gateway) beginReviewedWrite(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID, reviewed bool) (func(), *refusal) {
	done := func(writing int) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()

		if err := g.Store.WriteReviewed(ctx, id, writing, g.Now()); err != nil {
			g.Log.ErrorContext(ctx, "gateway: note a write to a reviewed branch", "database", id, "error", err)
		}
	}

	if !reviewed {
		// One may be asked for while this write is still going: it is noted when it ends.
		return func() { done(0) }, nil
	}

	// In one transaction with the look for a merge, which is accepted only while nothing writes.
	err := g.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, orgID); err != nil {
			return err
		}

		if busy, err := tx.HasActiveOperation(ctx, id.Resource()); err != nil {
			return err
		} else if busy {
			return errBusy
		}

		return tx.WriteReviewed(ctx, id, 1, g.Now())
	})

	switch {
	case errors.Is(err, errBusy):
		return nil, &refusal{"merging", http.StatusConflict, problem.Conflict, "Conflict", "another operation is changing the branch; retry when it is done", time.Second}
	case err != nil:
		g.Log.ErrorContext(ctx, "gateway: note a write to a reviewed branch", "database", id, "error", err)
		return nil, refuseStoreUnavailable
	}

	// Word that it is still going, or it would be taken for one whose gateway died.
	ended := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()

		for {
			select {
			case <-ended:
				return
			case <-t.C:
				done(0)
			}
		}
	}()

	return func() { close(ended); done(-1) }, nil
}

var errBusy = errors.New("an operation is changing the database")

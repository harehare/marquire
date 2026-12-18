package handler

import (
	"context"
	"errors"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// MinIdleAfterS is the shortest time a database may be asked to wait before it scales to zero. A
// shorter one would stop it between two queries of one page.
const MinIdleAfterS = 30

// checkIdle refuses an idle time that cannot work: under the minimum, or an always-on database
// beyond what the plan allows. self is the database being changed, which does not count against
// itself; it is empty for one that is being created.
func (s *Server) checkIdle(ctx context.Context, tx store.Store, org store.Org, cfg store.DatabaseConfig, self ids.DatabaseID) error {
	if cfg.IdleAfterS == nil {
		return nil
	}

	if n := *cfg.IdleAfterS; n != 0 && n < MinIdleAfterS {
		return errInvalid("config.idle_after_s", "must be 0 (always on) or at least 30 seconds")
	}

	if !cfg.AlwaysOn() {
		return nil
	}
	limit := plan.For(org.Plan, org.LimitOverrides).MaxAlwaysOnDatabases
	if limit == 0 {
		return errQuota("always-on databases (this plan has none)", 0)
	}

	n, err := countAlwaysOn(ctx, tx, org.ID, self)
	if err != nil {
		return err
	}

	if n >= limit {
		return errQuota("always-on databases", limit)
	}

	return nil
}

// countAlwaysOn counts the databases of an organization that are kept running, except one.
func countAlwaysOn(ctx context.Context, tx store.Store, orgID ids.OrgID, except ids.DatabaseID) (int, error) {
	var after *store.Cursor
	n := 0

	for {
		page, next, err := tx.ListDatabases(ctx, orgID, store.Page{Size: 200, After: after})
		if err != nil {
			return 0, err
		}

		for _, d := range page {
			if d.ID != except && d.State != store.DatabaseDeleting && d.Config.AlwaysOn() {
				n++
			}
		}

		if next == nil {
			return n, nil
		}
		after = next
	}
}

func (s *Server) WakeDatabase(ctx context.Context, req gen.WakeDatabaseRequestObject) (gen.WakeDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	id := ids.DatabaseID(req.Id)
	if !p.mayUse(id) {
		return nil, errNotFound("database")
	}

	d, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("database")
	}

	if err != nil {
		return nil, err
	}

	if d.State != store.DatabaseActive {
		return nil, errConflict("database is " + string(d.State))
	}

	in, err := s.cfg.Store.GetInstance(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("database")
	}

	if err != nil {
		return nil, err
	}

	if in.Run == store.RunAbsent {
		return nil, errConflict("database is being removed")
	}

	if in.Run != store.RunRunning {
		if err := s.cfg.Store.SetInstanceRun(ctx, id, store.RunRunning, s.cfg.Now()); errors.Is(err, store.ErrHeld) {
			return nil, errConflict("the database is being compacted; try again when that is done")
		} else if err != nil {
			return nil, err
		}
	}
	// A wake is a sign of use: without it the reaper could stop the database again before the
	// person it was started for has typed the query.
	if err := s.cfg.Store.TouchInstance(ctx, id, s.cfg.Now()); err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	phase := gen.WakeStatusPhase(in.Phase)
	if in.Run != store.RunRunning {
		phase = gen.WakeStatusPhaseStopped // it was stopped when we looked; it is now asked to start
	}

	if phase == "" || phase == "absent" {
		phase = gen.WakeStatusPhaseStopped
	}

	if in.Run == store.RunRunning && in.Phase == store.PhaseRunning {
		return gen.WakeDatabase202JSONResponse{State: gen.WakeStatusStateRunning, Phase: &phase}, nil
	}
	wait := 2

	return gen.WakeDatabase202JSONResponse{State: gen.WakeStatusStateStarting, Phase: &phase, RetryAfterSeconds: &wait}, nil
}

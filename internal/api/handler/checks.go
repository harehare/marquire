package handler

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/checks"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

const (
	maxChecks = 20
	// checksWithin bounds a run someone waits for; proxies commonly give up at 60 seconds.
	checksWithin = 50 * time.Second
)

func toCheck(c store.Check) gen.Check {
	out := gen.Check{Id: c.ID, Name: checks.Name(c), Every: gen.CheckEvery(c.Every), State: gen.CheckState(c.State), Found: c.Found, Rows: []map[string]any{}}
	if c.State == "" {
		out.State = "never_run"
	}

	_ = json.Unmarshal([]byte(c.Rows), &out.Rows)

	if c.Detail != "" {
		out.Detail = &c.Detail
	}

	if !c.RunAt.IsZero() {
		out.RunTime = &c.RunAt
	}

	if !c.NextRunAt.IsZero() {
		out.NextRunTime = &c.NextRunAt
	}

	return out
}

func toCheckList(list []store.Check) gen.CheckList {
	out := gen.CheckList{Items: []gen.Check{}}
	for _, c := range list {
		out.Items = append(out.Items, toCheck(c))
	}

	return out
}

// checkedDatabase returns the caller and the database, if they hold scope and can reach it.
func (s *Server) checkedDatabase(ctx context.Context, scope gen.Scope, id string) (*principal, store.Database, error) {
	p, err := need(ctx, scope)
	if err != nil {
		return nil, store.Database{}, err
	}

	d, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, ids.DatabaseID(id))
	if errors.Is(err, store.ErrNotFound) {
		err = errNotFound("database")
	}

	return p, d, err
}

// checksOf lists the checks of a database. A branch has those of the one it was made from, and none
// of the results.
func (s *Server) checksOf(ctx context.Context, d store.Database) ([]store.Check, error) {
	from := d

	for from.BranchedFrom != "" {
		var err error

		from, err = s.cfg.Store.GetDatabase(ctx, d.OrgID, from.BranchedFrom)
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
	}

	list, err := s.cfg.Store.ListChecks(ctx, from.ID)

	if from.ID != d.ID {
		for i := range list {
			list[i].CheckResult, list[i].NextRunAt = store.CheckResult{}, time.Time{}
		}
	}

	return list, err
}

func (s *Server) ListChecks(ctx context.Context, req gen.ListChecksRequestObject) (gen.ListChecksResponseObject, error) {
	_, d, err := s.checkedDatabase(ctx, gen.DbRead, req.Id)
	if err != nil {
		return nil, err
	}

	list, err := s.checksOf(ctx, d)
	if err != nil {
		return nil, err
	}

	return gen.ListChecks200JSONResponse(toCheckList(list)), nil
}

func (s *Server) PutCheck(ctx context.Context, req gen.PutCheckRequestObject) (gen.PutCheckResponseObject, error) {
	p, d, err := s.checkedDatabase(ctx, gen.DbWrite, req.Id)
	if err != nil {
		return nil, err
	}

	if d.BranchedFrom != "" {
		return nil, errConflict("a branch has the checks of the database it was made from: change them there")
	}
	c := store.Check{OrgID: p.OrgID, DatabaseID: d.ID, ID: req.CheckId, Every: store.CheckEvery(req.Body.Every), CreatedAt: s.cfg.Now()}

	if c.Every != store.CheckManual {
		c.NextRunAt = s.cfg.Now()
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if !checks.Builtin(c.ID) {
			q, err := tx.GetSavedQuery(ctx, d.ID, c.ID)
			if errors.Is(err, store.ErrNotFound) || err == nil && !q.VisibleTo(p.UserID) {
				return errNotFound("saved query")
			} else if err != nil {
				return err
			}

			if !q.Shared {
				return errConflict("share the saved query with the organization first: everyone who can read the database sees what a check finds")
			}
		}

		was, err := tx.GetCheck(ctx, d.ID, c.ID)
		if errors.Is(err, store.ErrNotFound) {
			all, err := tx.ListChecks(ctx, d.ID)
			if err != nil {
				return err
			}

			if len(all) >= maxChecks {
				return errQuota("checks in a database", maxChecks)
			}
		} else if err != nil {
			return err
		} else if was.Every == c.Every {
			c = was
			return nil
		}

		if err := tx.PutCheck(ctx, c); err != nil {
			return err
		}

		if c, err = tx.GetCheck(ctx, d.ID, c.ID); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditCheckSet, d.ID.Resource(), c.ID+" "+string(c.Every))
	})
	if err != nil {
		return nil, err
	}

	return gen.PutCheck200JSONResponse(toCheck(c)), nil
}

func (s *Server) DeleteCheck(ctx context.Context, req gen.DeleteCheckRequestObject) (gen.DeleteCheckResponseObject, error) {
	p, d, err := s.checkedDatabase(ctx, gen.DbWrite, req.Id)
	if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if err := tx.DeleteCheck(ctx, d.ID, req.CheckId); errors.Is(err, store.ErrNotFound) {
			return errNotFound("check")
		} else if err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditCheckDelete, d.ID.Resource(), req.CheckId)
	})
	if err != nil {
		return nil, err
	}

	return gen.DeleteCheck204Response{}, nil
}

func (s *Server) RunChecks(ctx context.Context, req gen.RunChecksRequestObject) (gen.RunChecksResponseObject, error) {
	_, d, err := s.checkedDatabase(ctx, gen.DbWrite, req.Id)
	if err != nil {
		return nil, err
	}

	list, err := s.checksOf(ctx, d)
	if err != nil {
		return nil, err
	}

	if len(list) > 0 {
		if s.cfg.Checks == nil {
			return nil, errConflict("this service cannot run checks")
		}
		run := s.cfg.Checks.RunAndSave

		if d.BranchedFrom != "" {
			run = s.cfg.Checks.Run
		}

		ctx, cancel := context.WithTimeout(ctx, checksWithin)
		defer cancel()

		list, err = run(ctx, d.ID, list)
		var away *checks.Unavailable

		if errors.As(err, &away) {
			return nil, newError(away.Status, away.Code, "The checks did not run", away.Detail)
		} else if err != nil {
			return nil, err
		}
	}

	return gen.RunChecks200JSONResponse(toCheckList(list)), nil
}

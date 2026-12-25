package handler

import (
	"context"
	"errors"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/insights"
	"github.com/harehare/marquire/internal/store"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

const (
	defaultInsightDays  = 7
	defaultInsightLimit = 50
)

// GetInsights reports what a database was asked, by the shape of the statement. It reads figures
// the gateway has written; it does not wake the database.
func (s *Server) GetInsights(ctx context.Context, req gen.GetInsightsRequestObject) (gen.GetInsightsResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	id := ids.DatabaseID(req.Id)
	if !p.mayUse(id) {
		return nil, errNotFound("database")
	}

	if _, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, id); errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("database")
	} else if err != nil {
		return nil, err
	}

	from, to, err := s.insightDays(req.Params.From, req.Params.To)
	if err != nil {
		return nil, err
	}

	limit := defaultInsightLimit
	if req.Params.Limit != nil {
		limit = min(max(*req.Params.Limit, 1), 200)
	}

	order := store.InsightByTotalTime
	if req.Params.Sort != nil {
		switch o := store.InsightSort(*req.Params.Sort); o {
		case store.InsightByTotalTime, store.InsightByCount, store.InsightByMaxTime, store.InsightByErrors, store.InsightByBytes:
			order = o
		default:
			return nil, errInvalid("sort", "sort must be total_time, count, max_time, errors or bytes_out")
		}
	}

	rows, err := s.cfg.Store.ListInsights(ctx, p.OrgID, id, from.Format("2006-01-02"), to.Format("2006-01-02"), order, limit)
	if err != nil {
		return nil, err
	}

	out := gen.InsightReport{From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to}, RetentionDays: insights.RetentionDays, Items: []gen.InsightShape{}}
	for _, r := range rows {
		out.Items = append(out.Items, gen.InsightShape{ShapeId: r.ShapeID, Shape: r.Shape, Queries: r.Queries, Errors: r.Errors,
			TotalMs: r.TotalMS, AvgMs: float32(r.TotalMS) / float32(max(r.Queries, 1)), MaxMs: r.MaxMS, BytesOut: r.BytesOut})
	}

	return gen.GetInsights200JSONResponse(out), nil
}

// insightDays is the range of days to report on: what was asked for, or the last week.
func (s *Server) insightDays(first, last *openapi_types.Date) (from, to time.Time, err error) {
	today := s.cfg.Now().UTC().Truncate(24 * time.Hour)
	to = today

	if last != nil {
		to = last.Time.UTC()
	}

	from = to.AddDate(0, 0, -(defaultInsightDays - 1))
	if first != nil {
		from = first.Time.UTC()
	}

	if from.After(to) {
		return from, to, errInvalid("from", "from must not be after to")
	}

	// Older days are gone; asking for them is not an error, they are just empty.
	if oldest := today.AddDate(0, 0, -insights.RetentionDays); from.Before(oldest) {
		from = oldest
	}

	return from, to, nil
}

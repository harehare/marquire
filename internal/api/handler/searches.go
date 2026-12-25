package handler

import (
	"context"
	"errors"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/insights"
	"github.com/harehare/marquire/internal/store"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// GetSearches reports what was searched for in a database that keeps it (config search_log). It
// reads what the gateway has written; it does not wake the database.
func (s *Server) GetSearches(ctx context.Context, req gen.GetSearchesRequestObject) (gen.GetSearchesResponseObject, error) {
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

	rows, err := s.cfg.Store.ListSearches(ctx, p.OrgID, id, from.Format("2006-01-02"), to.Format("2006-01-02"), req.Params.Empty != nil && *req.Params.Empty, limit)
	if err != nil {
		return nil, err
	}

	out := gen.SearchReport{Enabled: d.Config.LogsSearches(), From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to}, RetentionDays: insights.RetentionDays, Items: []gen.SearchTerm{}}
	for _, r := range rows {
		out.Items = append(out.Items, gen.SearchTerm{Query: r.Words, Searches: r.Searches, Empty: r.Empty})
	}

	return gen.GetSearches200JSONResponse(out), nil
}

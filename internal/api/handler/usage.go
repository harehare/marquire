package handler

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"sort"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// monthBounds returns the first and last day (UTC, "YYYY-MM-DD") of t's month.
func monthBounds(t time.Time) (string, string) {
	u := t.UTC()
	first := time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)

	return first.Format("2006-01-02"), first.AddDate(0, 1, -1).Format("2006-01-02")
}

func (s *Server) GetUsage(ctx context.Context, req gen.GetUsageRequestObject) (gen.GetUsageResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}
	at := s.cfg.Now()

	if req.Params.Month != nil {
		t, err := time.Parse("2006-01", *req.Params.Month)
		if err != nil {
			return nil, errInvalid("month", "month must be YYYY-MM")
		}
		at = t
	}
	from, to := monthBounds(at)

	org, err := s.cfg.Store.GetOrg(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}

	rows, err := s.cfg.Store.ListUsage(ctx, p.OrgID, from, to)
	if err != nil {
		return nil, err
	}
	limits := plan.For(org.Plan, org.LimitOverrides)
	hard := limits.MaxQueriesPerMonth + limits.MaxQueriesPerMonth*int64(limits.QueryOveragePercent)/100
	out := gen.UsageReport{Month: at.UTC().Format("2006-01"), From: from, To: to, QueriesLimit: limits.MaxQueriesPerMonth, QueriesRefusedAbove: &hard,
		Databases: []gen.UsageByDatabase{}, Days: []gen.UsageByDay{}}
	byDB, byDay := map[string]*store.UsageRow{}, map[string]*store.UsageRow{}
	add := func(m map[string]*store.UsageRow, k string, r store.UsageRow) {
		c := m[k]
		if c == nil {
			c = &store.UsageRow{}
			m[k] = c
		}
		c.Queries += r.Queries
		c.Errors += r.Errors
		c.BytesOut += r.BytesOut
		c.RunningSeconds += r.RunningSeconds
		c.ColdStarts += r.ColdStarts
	}
	var total store.UsageRow

	for _, r := range rows {
		if req.Params.DatabaseId != nil && (r.DatabaseID != ids.DatabaseID(*req.Params.DatabaseId) || !p.mayUse(r.DatabaseID)) {
			continue
		}
		// The totals are the organization's, which its limits are about; what a database the caller
		// may not see did is in them, but not told apart.
		if p.mayUse(r.DatabaseID) {
			add(byDB, string(r.DatabaseID), r)
		}
		add(byDay, r.Day, r)
		total.Queries += r.Queries
		total.Errors += r.Errors
		total.BytesOut += r.BytesOut
		total.RunningSeconds += r.RunningSeconds
		total.ColdStarts += r.ColdStarts
	}
	out.Totals = amounts(total)
	if req.Params.DatabaseId == nil {
		out.Forecast = forecastQueries(total.Queries, limits.MaxQueriesPerMonth, s.cfg.Now(), at)
	}
	// Sizes are as of now, whatever the month; a database that took no queries still has one.
	insts, err := s.cfg.Store.ListOrgInstances(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	size := map[string]store.Instance{}

	for _, in := range insts {
		if p.mayUse(in.DatabaseID) && (req.Params.DatabaseId == nil || in.DatabaseID == ids.DatabaseID(*req.Params.DatabaseId)) {
			size[string(in.DatabaseID)] = in
			if byDB[string(in.DatabaseID)] == nil {
				byDB[string(in.DatabaseID)] = &store.UsageRow{}
			}
		}
	}

	for _, k := range sortedKeys(byDB) {
		r := byDB[k]

		u := gen.UsageByDatabase{DatabaseId: k, Queries: r.Queries, Errors: r.Errors, BytesOut: r.BytesOut, RunningSeconds: r.RunningSeconds, ColdStarts: r.ColdStarts}
		if in, ok := size[k]; ok && in.StoreBytes != nil && in.Documents != nil {
			u.SizeBytes, u.DocumentCount, u.MeasuredTime = in.StoreBytes, in.Documents, in.MeasuredAt
		}
		out.Databases = append(out.Databases, u)
	}

	for _, k := range sortedKeys(byDay) {
		r := byDay[k]
		out.Days = append(out.Days, gen.UsageByDay{Day: k, Queries: r.Queries, Errors: r.Errors, BytesOut: r.BytesOut, RunningSeconds: r.RunningSeconds, ColdStarts: r.ColdStarts})
	}

	return gen.GetUsage200JSONResponse(out), nil
}

func amounts(r store.UsageRow) gen.UsageAmounts {
	return gen.UsageAmounts{Queries: r.Queries, Errors: r.Errors, BytesOut: r.BytesOut, RunningSeconds: r.RunningSeconds, ColdStarts: r.ColdStarts}
}

func sortedKeys(m map[string]*store.UsageRow) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)

	return ks
}

// forecastQueries says where the month is heading if queries keep coming at the pace so far. It is
// only for the month that is running, and only once a day has passed, as the first hours say
// little. It is a straight line: a quiet weekend or a burst will move it.
func forecastQueries(so, limit int64, now, month time.Time) *gen.QueryForecast {
	from, to := monthBounds(month)
	start, _ := time.Parse("2006-01-02", from)
	end, _ := time.Parse("2006-01-02", to)
	now = now.UTC()

	if now.Before(start) || !now.Before(end.AddDate(0, 0, 1)) {
		return nil // not this month
	}
	days := now.Sub(start).Hours() / 24
	if days < 1 || so <= 0 {
		return nil
	}
	total := end.AddDate(0, 0, 1).Sub(start).Hours() / 24
	perDay := float64(so) / days
	out := &gen.QueryForecast{ProjectedQueries: int64(perDay * total)}

	if limit > 0 && so < limit && out.ProjectedQueries > limit {
		at := start.Add(time.Duration(float64(limit) / perDay * 24 * float64(time.Hour)))
		d := at.Format("2006-01-02")
		out.ReachesLimitOn = &d
	}

	return out
}

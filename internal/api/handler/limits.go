package handler

import (
	"context"
	"encoding/json"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/plan"
)

func toLimits(l plan.Limits) gen.Limits {
	return gen.Limits{MaxDatabases: l.MaxDatabases, MaxBackupsPerDatabase: l.MaxBackupsPerDatabase, MaxTokens: l.MaxTokens, MaxMembers: l.MaxMembers,
		MaxQueriesPerMonth: l.MaxQueriesPerMonth, MaxStorageBytes: l.MaxStorageBytes, DbMemoryBytes: &l.DBMemoryBytes, DbCpus: &l.DBCPUs,
		MaxAlwaysOnDatabases: &l.MaxAlwaysOnDatabases, MaxBranches: &l.MaxBranches, QueryOveragePercent: &l.QueryOveragePercent}
}

func toOverrides(o plan.Override) gen.LimitOverrides {
	return gen.LimitOverrides{MaxDatabases: o.MaxDatabases, MaxBackupsPerDatabase: o.MaxBackupsPerDatabase, MaxTokens: o.MaxTokens, MaxMembers: o.MaxMembers,
		MaxQueriesPerMonth: o.MaxQueriesPerMonth, MaxStorageBytes: o.MaxStorageBytes, DbMemoryBytes: o.DBMemoryBytes, DbCpus: o.DBCPUs,
		MaxAlwaysOnDatabases: o.MaxAlwaysOnDatabases, MaxBranches: o.MaxBranches, QueryOveragePercent: o.QueryOveragePercent}
}

func fromOverrides(o gen.LimitOverrides) plan.Override {
	return plan.Override{MaxDatabases: o.MaxDatabases, MaxBackupsPerDatabase: o.MaxBackupsPerDatabase, MaxTokens: o.MaxTokens, MaxMembers: o.MaxMembers,
		MaxQueriesPerMonth: o.MaxQueriesPerMonth, MaxStorageBytes: o.MaxStorageBytes, DBMemoryBytes: o.DbMemoryBytes, DBCPUs: o.DbCpus,
		MaxAlwaysOnDatabases: o.MaxAlwaysOnDatabases, MaxBranches: o.MaxBranches, QueryOveragePercent: o.QueryOveragePercent}
}

// describeOverrides is what the audit log says about a change of an organization's own limits.
func describeOverrides(o plan.Override) string {
	if o.IsZero() {
		return "none"
	}
	b, _ := json.Marshal(o)

	return string(b)
}

func (s *Server) ListAdminPlans(ctx context.Context, _ gen.ListAdminPlansRequestObject) (gen.ListAdminPlansResponseObject, error) {
	if _, err := s.needAdmin(ctx); err != nil {
		return nil, err
	}

	out := gen.ListAdminPlans200JSONResponse{}
	for _, p := range plan.All() {
		out.Items = append(out.Items, struct {
			Limits gen.Limits `json:"limits"`
			Name   string     `json:"name"`
		}{toLimits(p.Limits), p.Name})
	}

	return out, nil
}

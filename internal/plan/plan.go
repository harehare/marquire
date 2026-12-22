// Package plan defines what each plan allows, and what an operator may change for one organization.
package plan

import (
	"cmp"
	"fmt"
	"slices"
	"sync/atomic"
)

type Limits struct {
	MaxDatabases          int
	MaxBackupsPerDatabase int
	MaxTokens             int
	MaxMembers            int
	// MaxQueriesPerMonth is the number of queries through the gateway per UTC calendar month.
	MaxQueriesPerMonth int64
	// MaxStorageBytes caps the databases and backups of an organization together.
	MaxStorageBytes int64
	// DBMemoryBytes and DBCPUs are what each database of the organization may use while it runs.
	// Zero leaves it to the agent's own default.
	DBMemoryBytes int64
	DBCPUs        float64
	// MaxAlwaysOnDatabases is how many databases of the organization may stay running without
	// ever being scaled to zero (config idle_after_s of 0). Each holds memory all month.
	MaxAlwaysOnDatabases int
	// MaxBranches is how many branches (short-lived copies of a database) the organization may
	// hold at once. They are not counted in MaxDatabases, but their storage is counted.
	MaxBranches int
	// QueryOveragePercent lets queries pass MaxQueriesPerMonth by this many percent of it before
	// they are refused. 0 refuses at the limit. The usage warnings still come at 80% and 100%.
	QueryOveragePercent int
	// QueryTimeoutS is the longest one request may run in a database, in seconds. A database may
	// set less for itself (config timeout_s), not more. Zero means the plan does not say.
	QueryTimeoutS int
	// MaxConcurrentQueries and MaxRequestsPerSecond are what the whole organization may have in
	// flight at the gateway and send to it, so that one organization cannot take the room of the
	// others. Zero means no limit of its own.
	MaxConcurrentQueries int
	MaxRequestsPerSecond int
}

// MinDBFile is the least a database's files may each grow to, whatever the storage limit.
const MinDBFile = 256 << 20

// MaxDBFileBytes is the size no file of one database may pass. The storage limit is measured
// about once a minute, so this is what stops a single statement from filling the disk in
// between. It is twice the storage limit: a store does not shrink when documents are deleted,
// and deleting appends to it.
func (l Limits) MaxDBFileBytes() int64 {
	return max(2*l.MaxStorageBytes, MinDBFile)
}

// Override replaces some limits of one organization. A nil field keeps the plan's.
type Override struct {
	MaxDatabases          *int     `json:"max_databases,omitempty"`
	MaxBackupsPerDatabase *int     `json:"max_backups_per_database,omitempty"`
	MaxTokens             *int     `json:"max_tokens,omitempty"`
	MaxMembers            *int     `json:"max_members,omitempty"`
	MaxQueriesPerMonth    *int64   `json:"max_queries_per_month,omitempty"`
	MaxStorageBytes       *int64   `json:"max_storage_bytes,omitempty"`
	DBMemoryBytes         *int64   `json:"db_memory_bytes,omitempty"`
	DBCPUs                *float64 `json:"db_cpus,omitempty"`
	MaxAlwaysOnDatabases  *int     `json:"max_always_on_databases,omitempty"`
	MaxBranches           *int     `json:"max_branches,omitempty"`
	QueryOveragePercent   *int     `json:"query_overage_percent,omitempty"`
	QueryTimeoutS         *int     `json:"query_timeout_s,omitempty"`
	MaxConcurrentQueries  *int     `json:"max_concurrent_queries,omitempty"`
	MaxRequestsPerSecond  *int     `json:"max_requests_per_second,omitempty"`
}

// IsZero says whether nothing is overridden.
func (o Override) IsZero() bool { return o == Override{} }

// Validate refuses what no organization could run with.
func (o Override) Validate() error {
	return Limits{
		MaxDatabases: deref(o.MaxDatabases), MaxBackupsPerDatabase: deref(o.MaxBackupsPerDatabase), MaxTokens: deref(o.MaxTokens),
		MaxMembers: deref(o.MaxMembers), MaxQueriesPerMonth: deref(o.MaxQueriesPerMonth), MaxStorageBytes: deref(o.MaxStorageBytes),
		DBMemoryBytes: deref(o.DBMemoryBytes), DBCPUs: deref(o.DBCPUs),
		MaxAlwaysOnDatabases: deref(o.MaxAlwaysOnDatabases), MaxBranches: deref(o.MaxBranches), QueryOveragePercent: deref(o.QueryOveragePercent),
		QueryTimeoutS: deref(o.QueryTimeoutS), MaxConcurrentQueries: deref(o.MaxConcurrentQueries), MaxRequestsPerSecond: deref(o.MaxRequestsPerSecond),
	}.Validate()
}

// Validate refuses negative numbers, and a database too small or too slow to start.
func (l Limits) Validate() error {
	switch {
	case l.MaxAlwaysOnDatabases < 0 || l.MaxBranches < 0:
		return fmt.Errorf("a limit cannot be negative")
	case l.QueryOveragePercent < 0 || l.QueryOveragePercent > 1000:
		return fmt.Errorf("query_overage_percent must be from 0 to 1000")
	case l.QueryTimeoutS < 0 || l.QueryTimeoutS > 300:
		return fmt.Errorf("query_timeout_s must be from 0 to 300")
	case l.MaxConcurrentQueries < 0 || l.MaxRequestsPerSecond < 0:
		return fmt.Errorf("a limit cannot be negative")
	case l.MaxDatabases < 0 || l.MaxBackupsPerDatabase < 0 || l.MaxTokens < 0 || l.MaxMembers < 0 || l.MaxQueriesPerMonth < 0 || l.MaxStorageBytes < 0:
		return fmt.Errorf("a limit cannot be negative")
	case l.DBMemoryBytes != 0 && l.DBMemoryBytes < MinDBMemory:
		return fmt.Errorf("db_memory_bytes must be 0 (the agent's default) or at least %d (64 MiB)", MinDBMemory)
	case l.DBCPUs < 0 || (l.DBCPUs > 0 && l.DBCPUs < 0.1) || l.DBCPUs > 256:
		return fmt.Errorf("db_cpus must be 0 (the agent's default) or from 0.1 to 256")
	}

	return nil
}

// MinDBMemory is the least memory a database can be given.
const MinDBMemory = 64 << 20

// With returns l with the overrides applied. An override of zero is a limit of zero.
func (l Limits) With(o Override) Limits {
	l.MaxDatabases = pick(l.MaxDatabases, o.MaxDatabases)
	l.MaxBackupsPerDatabase = pick(l.MaxBackupsPerDatabase, o.MaxBackupsPerDatabase)
	l.MaxTokens = pick(l.MaxTokens, o.MaxTokens)
	l.MaxMembers = pick(l.MaxMembers, o.MaxMembers)
	l.MaxQueriesPerMonth = pick(l.MaxQueriesPerMonth, o.MaxQueriesPerMonth)
	l.MaxStorageBytes = pick(l.MaxStorageBytes, o.MaxStorageBytes)
	l.DBMemoryBytes = pick(l.DBMemoryBytes, o.DBMemoryBytes)
	l.DBCPUs = pick(l.DBCPUs, o.DBCPUs)
	l.MaxAlwaysOnDatabases = pick(l.MaxAlwaysOnDatabases, o.MaxAlwaysOnDatabases)
	l.MaxBranches = pick(l.MaxBranches, o.MaxBranches)
	l.QueryOveragePercent = pick(l.QueryOveragePercent, o.QueryOveragePercent)
	l.QueryTimeoutS = pick(l.QueryTimeoutS, o.QueryTimeoutS)
	l.MaxConcurrentQueries = pick(l.MaxConcurrentQueries, o.MaxConcurrentQueries)
	l.MaxRequestsPerSecond = pick(l.MaxRequestsPerSecond, o.MaxRequestsPerSecond)

	return l
}

func pick[T any](base T, over *T) T {
	if over != nil {
		return *over
	}

	return base
}

func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}

	return v
}

// Defaults are the plans of a service that has no plans file.
func Defaults() map[string]Limits {
	return map[string]Limits{
		"free": {MaxDatabases: 3, MaxBackupsPerDatabase: 5, MaxTokens: 20, MaxMembers: 3, MaxQueriesPerMonth: 10_000, MaxStorageBytes: 100_000_000, DBMemoryBytes: 256 << 20, DBCPUs: 0.5, MaxBranches: 2, QueryTimeoutS: 10, MaxConcurrentQueries: 32, MaxRequestsPerSecond: 20},
		"pro":  {MaxDatabases: 50, MaxBackupsPerDatabase: 100, MaxTokens: 200, MaxMembers: 50, MaxQueriesPerMonth: 1_000_000, MaxStorageBytes: 10_000_000_000, DBMemoryBytes: 2 << 30, DBCPUs: 2, MaxAlwaysOnDatabases: 5, MaxBranches: 20, QueryOveragePercent: 10, QueryTimeoutS: 60, MaxConcurrentQueries: 256, MaxRequestsPerSecond: 200},
	}
}

var current atomic.Pointer[map[string]Limits]

// Use makes plans the plans of this process. It must include "free", which an unknown plan falls back to.
func Use(plans map[string]Limits) error {
	if _, ok := plans["free"]; !ok {
		return fmt.Errorf(`there must be a plan named "free": it is what a new organization starts on`)
	}

	for name, l := range plans {
		if err := l.Validate(); err != nil {
			return fmt.Errorf("plan %q: %w", name, err)
		}
	}
	current.Store(&plans)

	return nil
}

func plans() map[string]Limits {
	if p := current.Load(); p != nil {
		return *p
	}

	return Defaults()
}

// For returns the limits of an organization on the named plan with its overrides. An unknown plan
// gets the free limits.
func For(name string, o Override) Limits {
	p := plans()

	l, ok := p[name]
	if !ok {
		l = p["free"]
	}

	return l.With(o)
}

// Exists says whether there is a plan of that name.
func Exists(name string) bool { _, ok := plans()[name]; return ok }

// Named is a plan with its name.
type Named struct {
	Name string
	Limits
}

// All lists the plans by name.
func All() []Named {
	var out []Named
	for n, l := range plans() {
		out = append(out, Named{n, l})
	}
	slices.SortFunc(out, func(a, b Named) int { return cmp.Compare(a.Name, b.Name) })

	return out
}

// MaxFreeOrgsPerUser is how many free organizations one person can own; without it the limits
// per organization could be multiplied at will.
const MaxFreeOrgsPerUser = 3

// Package plan defines what each plan allows.
package plan

type Limits struct {
	MaxDatabases          int
	MaxBackupsPerDatabase int
	MaxTokens             int
	MaxMembers            int
	// MaxQueriesPerMonth is the number of queries through the gateway per UTC calendar month.
	MaxQueriesPerMonth int64
	// MaxStorageBytes caps the databases and backups of an organization together.
	MaxStorageBytes int64
}

var plans = map[string]Limits{
	"free": {MaxDatabases: 3, MaxBackupsPerDatabase: 5, MaxTokens: 20, MaxMembers: 3, MaxQueriesPerMonth: 10_000, MaxStorageBytes: 100_000_000},
	"pro":  {MaxDatabases: 50, MaxBackupsPerDatabase: 100, MaxTokens: 200, MaxMembers: 50, MaxQueriesPerMonth: 1_000_000, MaxStorageBytes: 10_000_000_000},
}

// For returns the limits of a plan; an unknown plan gets the free limits.
func For(name string) Limits {
	if l, ok := plans[name]; ok {
		return l
	}

	return plans["free"]
}

// MaxFreeOrgsPerUser is how many free organizations one person can own; without it the limits
// per organization could be multiplied at will.
const MaxFreeOrgsPerUser = 3

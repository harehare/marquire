package plan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/harehare/marquire/internal/cgroup"
)

// Size is a number of bytes in a plans file: a number, or text such as "512MiB" or "10GB".
type Size int64

func (s *Size) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var text string
		if err := json.Unmarshal(b, &text); err != nil {
			return err
		}

		n, err := cgroup.ParseBytes(text)
		*s = Size(n)

		return err
	}

	n, err := strconv.ParseInt(string(b), 10, 64)
	*s = Size(n)

	return err
}

// fileLimits are the fields of a plan in a file. One left out is the built-in plan's of the same
// name, or else the free plan's.
type fileLimits struct {
	MaxDatabases          *int     `json:"max_databases"`
	MaxBackupsPerDatabase *int     `json:"max_backups_per_database"`
	MaxTokens             *int     `json:"max_tokens"`
	MaxMembers            *int     `json:"max_members"`
	MaxQueriesPerMonth    *int64   `json:"max_queries_per_month"`
	MaxStorageBytes       *Size    `json:"max_storage_bytes"`
	DBMemoryBytes         *Size    `json:"db_memory_bytes"`
	DBCPUs                *float64 `json:"db_cpus"`
	MaxAlwaysOnDatabases  *int     `json:"max_always_on_databases"`
	MaxBranches           *int     `json:"max_branches"`
	QueryOveragePercent   *int     `json:"query_overage_percent"`
	QueryTimeoutS         *int     `json:"query_timeout_s"`
	MaxConcurrentQueries  *int     `json:"max_concurrent_queries"`
	MaxRequestsPerSecond  *int     `json:"max_requests_per_second"`
}

// Load reads a plans file and uses its plans, in addition to the built-in ones. An empty path
// uses the built-in ones only. The file is JSON:
//
//	{"plans": {"team": {"max_databases": 200, "max_storage_bytes": "100GB", "db_memory_bytes": "4GiB", "db_cpus": 4}}}
func Load(path string) error {
	plans := Defaults()

	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		var f struct {
			Plans map[string]fileLimits `json:"plans"`
		}

		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()

		if err := dec.Decode(&f); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		for name, fl := range f.Plans {
			if name == "" {
				return fmt.Errorf("%s: a plan needs a name", path)
			}

			base, ok := plans[name]
			if !ok {
				base = plans["free"]
			}
			plans[name] = fl.over(base)
		}
	}

	return Use(plans)
}

func (f fileLimits) over(l Limits) Limits {
	set := func(dst *int, v *int) {
		if v != nil {
			*dst = *v
		}
	}
	set(&l.MaxDatabases, f.MaxDatabases)
	set(&l.MaxBackupsPerDatabase, f.MaxBackupsPerDatabase)
	set(&l.MaxTokens, f.MaxTokens)
	set(&l.MaxMembers, f.MaxMembers)
	set(&l.MaxAlwaysOnDatabases, f.MaxAlwaysOnDatabases)
	set(&l.MaxBranches, f.MaxBranches)
	set(&l.QueryOveragePercent, f.QueryOveragePercent)
	set(&l.QueryTimeoutS, f.QueryTimeoutS)
	set(&l.MaxConcurrentQueries, f.MaxConcurrentQueries)
	set(&l.MaxRequestsPerSecond, f.MaxRequestsPerSecond)

	if f.MaxQueriesPerMonth != nil {
		l.MaxQueriesPerMonth = *f.MaxQueriesPerMonth
	}

	if f.MaxStorageBytes != nil {
		l.MaxStorageBytes = int64(*f.MaxStorageBytes)
	}

	if f.DBMemoryBytes != nil {
		l.DBMemoryBytes = int64(*f.DBMemoryBytes)
	}

	if f.DBCPUs != nil {
		l.DBCPUs = *f.DBCPUs
	}

	return l
}

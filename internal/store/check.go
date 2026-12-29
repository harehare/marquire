package store

import (
	"strings"
	"time"

	"github.com/harehare/marquire/internal/ids"
)

// CheckEvery is how often a check runs by itself.
type CheckEvery string

const (
	CheckDaily  CheckEvery = "day"
	CheckWeekly CheckEvery = "week"
	CheckManual CheckEvery = "manual"
)

// Period is the time between two runs, zero for a check that only runs when asked.
func (e CheckEvery) Period() time.Duration {
	switch e {
	case CheckDaily:
		return 24 * time.Hour
	case CheckWeekly:
		return 7 * 24 * time.Hour
	}

	return 0
}

// CheckState is how the newest run of a check ended; empty before the first.
type CheckState string

const (
	CheckPassed CheckState = "passed"
	CheckFound  CheckState = "found"
	CheckFailed CheckState = "failed" // the database refused the query
)

// Check is a question asked of a database again and again, whose answer should be empty.
type Check struct {
	OrgID      ids.OrgID
	DatabaseID ids.DatabaseID
	// ID names one that comes with the service, or is that of a saved query.
	ID    string
	Every CheckEvery
	// NextRunAt is zero for one that only runs when asked.
	NextRunAt time.Time
	// QueryName and Query are the saved query's, and only read. Both are empty for one of the service's.
	QueryName, Query string
	CreatedAt        time.Time
	CheckResult
}

// CheckResult is what a run of a check found.
type CheckResult struct {
	State CheckState
	// Found is how many rows there were, and Rows the first of them, a JSON array of objects.
	Found int
	Rows  string
	// Detail says why the check could not run.
	Detail string
	RunAt  time.Time
}

const checkAlertPrefix = "check.found:"

// CheckAlert is the kind of the problem that a check found something: each check has its own, so
// that one finding something is news while another still does.
func CheckAlert(checkID string) AlertKind { return AlertKind(checkAlertPrefix + checkID) }

// Check returns the check that the problem is about, if it is about one.
func (k AlertKind) Check() (id string, ok bool) {
	return strings.CutPrefix(string(k), checkAlertPrefix)
}

// Public is the kind as the API and webhooks name it.
func (k AlertKind) Public() string {
	if _, ok := k.Check(); ok {
		return strings.TrimSuffix(checkAlertPrefix, ":")
	}

	return string(k)
}

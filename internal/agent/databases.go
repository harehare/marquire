package agent

import (
	"sync"
	"time"
)

// databaseState is what the agent remembers about one database.
type databaseState struct {
	// listed says the control plane's work list names the database. The mq-db version and the
	// replicated and moving flags are only meaningful while it does.
	listed     bool
	version    string
	replicated bool
	moving     bool  // being handed to another agent, which needs the copy
	epoch      int64 // raised by each takeover

	copiedAt     time.Time // up to when the data is off this host; zero if it is not
	replicaError string    // why the last copy failed, so a steady failure is logged once
	compacting   bool      // its log is not archived meanwhile
}

// databases holds a databaseState per database. It calls nothing while locked, so it may be used
// with any other lock of the agent held.
type databases struct {
	mu sync.Mutex
	m  map[string]*databaseState
}

func newDatabases() *databases { return &databases{m: map[string]*databaseState{}} }

// entry returns the state of a database, making it if there is none. d.mu must be held.
func (d *databases) entry(id string) *databaseState {
	s := d.m[id]
	if s == nil {
		s = &databaseState{}
		d.m[id] = s
	}

	return s
}

// get returns a copy of the state of a database; the zero state if nothing is known of it.
func (d *databases) get(id string) databaseState {
	d.mu.Lock()
	defer d.mu.Unlock()

	if s := d.m[id]; s != nil {
		return *s
	}

	return databaseState{}
}

// list records what the work list says about a database.
func (d *databases) list(id, version string, replicated, moving bool, epoch int64) {
	d.mu.Lock()
	defer d.mu.Unlock()

	s := d.entry(id)
	if s.epoch != epoch {
		s.copiedAt = time.Time{}
	}
	s.listed, s.version, s.replicated, s.moving, s.epoch = true, version, replicated, moving, epoch
}

// unlist forgets what came from the work list. The epoch, a compaction under way and the last
// copy failure stay: they are about what this host has done.
func (d *databases) unlist(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if s := d.m[id]; s != nil {
		s.listed, s.version, s.replicated, s.moving, s.copiedAt = false, "", false, false, time.Time{}
	}
}

// versions returns the mq-db version of every listed database.
func (d *databases) versions() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()

	out := map[string]string{}
	for id, s := range d.m {
		if s.listed {
			out[id] = s.version
		}
	}

	return out
}

// toReplicate returns the mq-db version of every database the replica loop copies. The hand-over
// makes a moving database's copy.
func (d *databases) toReplicate() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()

	out := map[string]string{}
	for id, s := range d.m {
		if s.replicated && !s.moving {
			out[id] = s.version
		}
	}

	return out
}

func (d *databases) forgetCopy(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if s := d.m[id]; s != nil {
		s.copiedAt = time.Time{}
	}
}

// copied records a copy started at at, unless a takeover has happened since it began.
func (d *databases) copied(id string, epoch int64, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if s := d.entry(id); s.epoch == epoch {
		s.copiedAt = at
	}
}

// replicaResult records how a copy went and says whether this failure is news.
func (d *databases) replicaResult(id string, err error) (news bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	s := d.entry(id)
	if err == nil {
		s.replicaError = ""
		return false
	}

	if s.replicaError == err.Error() {
		return false
	}
	s.replicaError = err.Error()

	return true
}

func (d *databases) setCompacting(id string, on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.entry(id).compacting = on
}

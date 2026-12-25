package gateway

import (
	"crypto/sha256"
	"github.com/harehare/marquire/internal/ids"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// Resilience of the data path. Three independent protections:
//
//   - A bulkhead caps concurrent requests per database and overall, so one busy database cannot
//     use up the gateway, and a surge is answered with 429 instead of queueing until it times out.
//   - A circuit breaker stops sending requests to an instance whose connections keep failing,
//     so callers get an immediate 503 instead of each waiting out a dial timeout.
//   - Stale-if-error memory lets queries to a running database continue while the control
//     plane's store is unreachable. It is used only when the store fails, never when it answers.

// Outcome of authenticating a request.
type Outcome int

const (
	Authenticated Outcome = iota
	// Denied: the credential is wrong; the response has been written.
	Denied
	// Unavailable: the credential could not be checked (the store failed); nothing was written.
	Unavailable
)

type memory struct {
	mu      sync.Mutex
	callers map[[32]byte]memCaller
	dbs     map[string]memDB
	insts   map[ids.DatabaseID]memInst
}

type memCaller struct {
	c  Caller
	at time.Time
}
type memDB struct {
	d  store.Database
	at time.Time
}
type memInst struct {
	i  store.Instance
	at time.Time
}

func newMemory() *memory {
	return &memory{callers: map[[32]byte]memCaller{}, dbs: map[string]memDB{}, insts: map[ids.DatabaseID]memInst{}}
}

func tokenKey(authorization string) [32]byte { return sha256.Sum256([]byte(authorization)) }

func (m *memory) putCaller(authz string, c Caller, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.callers[tokenKey(authz)] = memCaller{c, now}
	if len(m.callers) > 10000 { // bounded: drop everything rather than track recency
		m.callers = map[[32]byte]memCaller{tokenKey(authz): {c, now}}
	}
}

func (m *memory) caller(authz string, now time.Time, maxAge time.Duration) (Caller, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.callers[tokenKey(authz)]

	return e.c, ok && now.Sub(e.at) < maxAge
}

func (m *memory) putDB(org ids.OrgID, d store.Database, now time.Time) {
	m.mu.Lock()
	m.dbs[string(org)+"/"+string(d.ID)] = memDB{d, now}
	m.mu.Unlock()
}

func (m *memory) db(org ids.OrgID, id ids.DatabaseID, now time.Time, maxAge time.Duration) (store.Database, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.dbs[string(org)+"/"+string(id)]

	return e.d, ok && now.Sub(e.at) < maxAge
}

func (m *memory) putInst(i store.Instance, now time.Time) {
	m.mu.Lock()
	m.insts[i.DatabaseID] = memInst{i, now}
	m.mu.Unlock()
}

func (m *memory) inst(id ids.DatabaseID, now time.Time, maxAge time.Duration) (store.Instance, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.insts[id]

	return e.i, ok && now.Sub(e.at) < maxAge
}

func (m *memory) forget(id ids.DatabaseID) {
	m.mu.Lock()
	delete(m.insts, id)
	m.mu.Unlock()
}

// prune forgets databases and instances too old for stale-if-error to use. Callers are bounded
// separately, by putCaller.
func (m *memory) prune(now time.Time, maxAge time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for k, e := range m.dbs {
		if now.Sub(e.at) >= maxAge {
			delete(m.dbs, k)
		}
	}

	for k, e := range m.insts {
		if now.Sub(e.at) >= maxAge {
			delete(m.insts, k)
		}
	}
}

// breaker is one instance's circuit: closed, open (fail fast), or half-open (one trial).
type breaker struct {
	fails     int
	openUntil time.Time
	trial     *trial // the one under way, if any
}

// trial tells one trial from another. It is not empty, so that each has an address of its own.
type trial struct{ _ byte }

type breakers struct {
	mu sync.Mutex
	m  map[ids.DatabaseID]*breaker
}

// allow reports whether a request may go to the instance. A request that is allowed while the
// circuit was open is the trial; its result decides whether the circuit closes. The caller must
// call giveBack when it is done: a trial that ended without a result makes room for another.
func (b *breakers) allow(id ids.DatabaseID, now time.Time, threshold int) (ok bool, giveBack func()) {
	b.mu.Lock()
	defer b.mu.Unlock()

	c := b.m[id]
	if c == nil || c.fails < threshold {
		return true, func() {}
	}

	if now.Before(c.openUntil) || c.trial != nil {
		return false, func() {}
	}

	mine := new(trial)
	c.trial = mine

	return true, func() {
		b.mu.Lock()
		defer b.mu.Unlock()

		if c.trial == mine { // not another's, begun since this one had its result
			c.trial = nil
		}
	}
}

func (b *breakers) record(id ids.DatabaseID, ok bool, now time.Time, threshold int, openFor time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.m == nil {
		b.m = map[ids.DatabaseID]*breaker{}
	}

	c := b.m[id]
	if c == nil {
		c = &breaker{}
		b.m[id] = c
	}
	c.trial = nil

	if ok {
		delete(b.m, id)
		return
	}

	c.fails++
	if c.fails >= threshold {
		c.openUntil = now.Add(openFor)
	}
}

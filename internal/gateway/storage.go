package gateway

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/plan"
)

// The storage limit is checked against what the agents last measured, about once a minute, plus
// the documents this process has let through since then. It is approximate: SQL writes show up
// only at the next measurement, and several gateways each see only their own writes.

// storageReload bounds how long a measurement, a deletion or a plan change takes to be noticed.
const storageReload = 10 * time.Second

type storageState struct {
	used, limit int64 // used is measured: databases and backups
	measured    map[ids.DatabaseID]time.Time
	loadedAt    time.Time
}

type written struct {
	at    time.Time
	bytes int64
}

type storageMeter struct {
	mu   sync.Mutex
	orgs map[ids.OrgID]*storageState
	// unmeasured is what was written to each database (by org, then ID) that no measurement
	// has seen yet, in one entry per second.
	unmeasured map[ids.OrgID]map[ids.DatabaseID][]written
}

func newStorageMeter() *storageMeter {
	return &storageMeter{orgs: map[ids.OrgID]*storageState{}, unmeasured: map[ids.OrgID]map[ids.DatabaseID][]written{}}
}

// reserve counts n more bytes for a database if they fit under its organization's limit; with
// n zero it only asks whether there is any room left. A store that cannot be read admits, as
// with the query allowance.
func (g *Gateway) reserve(ctx context.Context, orgID ids.OrgID, dbID ids.DatabaseID, n int64) (ok bool, limit int64) {
	now := g.Now()
	m := g.storage
	m.mu.Lock()
	st := m.orgs[orgID]
	m.mu.Unlock()

	if st == nil || now.Sub(st.loadedAt) >= storageReload {
		if st = g.loadStorage(ctx, orgID, now); st == nil {
			return true, 0
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	used := st.used
	for _, entries := range m.unmeasured[orgID] {
		for _, w := range entries {
			used += w.bytes
		}
	}

	if used >= st.limit || used+n > st.limit {
		return false, st.limit
	}

	if n > 0 {
		if m.unmeasured[orgID] == nil {
			m.unmeasured[orgID] = map[ids.DatabaseID][]written{}
		}
		at := now.Truncate(time.Second)

		if e := m.unmeasured[orgID][dbID]; len(e) > 0 && e[len(e)-1].at.Equal(at) {
			e[len(e)-1].bytes += n
		} else {
			m.unmeasured[orgID][dbID] = append(e, written{at, n})
		}
	}

	return true, st.limit
}

func (g *Gateway) loadStorage(ctx context.Context, orgID ids.OrgID, now time.Time) *storageState {
	org, err := g.Store.GetOrg(ctx, orgID)
	if err != nil {
		g.Log.WarnContext(ctx, "gateway: storage limit: plan lookup failed; admitting", "error", err)
		return nil
	}

	used, err := g.Store.StorageUsed(ctx, orgID)
	if err != nil {
		g.Log.WarnContext(ctx, "gateway: storage limit: size lookup failed; admitting", "error", err)
		return nil
	}

	instances, err := g.Store.ListOrgInstances(ctx, orgID)
	if err != nil {
		g.Log.WarnContext(ctx, "gateway: storage limit: size lookup failed; admitting", "error", err)
		return nil
	}
	st := &storageState{used: used, limit: plan.For(org.Plan, org.LimitOverrides).MaxStorageBytes, measured: map[ids.DatabaseID]time.Time{}, loadedAt: now}

	for _, in := range instances {
		var at time.Time
		if in.MeasuredAt != nil {
			at = *in.MeasuredAt
		}
		st.measured[in.DatabaseID] = at
	}
	m := g.storage
	m.mu.Lock()
	defer m.mu.Unlock()

	// Forget what a measurement has since seen, and databases that are gone.
	for id, entries := range m.unmeasured[orgID] {
		measuredAt, exists := st.measured[id]
		i := 0

		for i < len(entries) && entries[i].at.Before(measuredAt) {
			i++
		}

		if !exists || i == len(entries) {
			delete(m.unmeasured[orgID], id)
		} else {
			m.unmeasured[orgID][id] = entries[i:]
		}
	}
	m.orgs[orgID] = st

	return st
}

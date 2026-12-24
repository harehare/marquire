package gateway

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/ids"
)

// inflight counts the requests being served, in total and for each database.
type inflight struct {
	mu    sync.Mutex
	total int
	perDB map[ids.DatabaseID]int
}

// acquire counts one more request for a database, unless either limit is reached.
func (f *inflight) acquire(id ids.DatabaseID, maxPerDB, maxTotal int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.perDB[id] >= maxPerDB || f.total >= maxTotal {
		return false
	}

	if f.perDB == nil {
		f.perDB = map[ids.DatabaseID]int{}
	}
	f.perDB[id]++
	f.total++

	return true
}

func (f *inflight) release(id ids.DatabaseID) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.total--
	if f.perDB[id]--; f.perDB[id] <= 0 {
		delete(f.perDB, id)
	}
}

func (f *inflight) busy(id ids.DatabaseID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.perDB[id] > 0
}

func (f *inflight) ids() []ids.DatabaseID {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Collect(maps.Keys(f.perDB))
}

// activity remembers when each database's last request was written to the store.
type activity struct {
	mu   sync.Mutex
	last map[ids.DatabaseID]time.Time
}

// due says whether the database's activity should be written again, and if so counts it as
// written at now.
func (a *activity) due(id ids.DatabaseID, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	if now.Sub(a.last[id]) < touchEvery {
		return false
	}

	if a.last == nil {
		a.last = map[ids.DatabaseID]time.Time{}
	}
	a.last[id] = now

	return true
}

// prune drops the entries that no longer hold a write back.
func (a *activity) prune(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()

	for id, at := range a.last {
		if now.Sub(at) >= touchEvery {
			delete(a.last, id)
		}
	}
}

type cachedKey struct {
	plain string
	used  time.Time
}

// keyCache holds opened instance keys, by their sealed value.
type keyCache struct {
	mu sync.Mutex
	m  map[string]cachedKey
}

func (c *keyCache) get(sealed string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	k, ok := c.m[sealed]
	if ok {
		c.m[sealed] = cachedKey{k.plain, now}
	}

	return k.plain, ok
}

func (c *keyCache) put(sealed, plain string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.m == nil {
		c.m = map[string]cachedKey{}
	}
	c.m[sealed] = cachedKey{plain, now}
}

// prune drops the keys not used for ttl.
func (c *keyCache) prune(now time.Time, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for sealed, k := range c.m {
		if now.Sub(k.used) >= ttl {
			delete(c.m, sealed)
		}
	}
}

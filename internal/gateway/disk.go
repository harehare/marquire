package gateway

import (
	"context"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/ids"
)

// Every database on a host shares its disk. When an agent reports little room left, the gateway
// stops taking writes for the databases there, while reading and deleting go on.

// DefaultMinFreeDisk is the free space below which a host takes no more writes.
const DefaultMinFreeDisk = 1 << 30

type diskWatch struct {
	mu       sync.Mutex
	low      map[string]bool // agents short of room
	loadedAt time.Time
}

// hostLow says whether the database is on a host that is short of disk. A store that cannot be
// read leaves the last answer, and a host that never said how much it has is taken to have room.
func (g *Gateway) hostLow(ctx context.Context, dbID ids.DatabaseID) bool {
	if g.MinFreeDisk < 0 {
		return false
	}
	now := g.Now()
	d := &g.disks

	d.mu.Lock()
	low := d.low
	stale := d.loadedAt.IsZero() || now.Sub(d.loadedAt) >= storageReload
	d.mu.Unlock()

	if stale {
		agents, err := g.Store.ListAgents(ctx)
		if err != nil {
			g.Log.WarnContext(ctx, "gateway: disk space: agent lookup failed", "error", err)
		} else {
			low = map[string]bool{}
			for _, a := range agents {
				if a.FreeBytes >= 0 && a.FreeBytes < g.MinFreeDisk {
					low[a.ID] = true
				}
			}
			d.mu.Lock()
			d.low, d.loadedAt = low, now
			d.mu.Unlock()
		}
	}

	if len(low) == 0 {
		return false
	}

	in, err := g.Store.GetInstance(ctx, dbID)

	return err == nil && low[in.AgentID]
}

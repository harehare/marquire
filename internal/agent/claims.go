package agent

import (
	"os"
	"sync"
)

// claims is the set of databases this agent owns or is claiming. It is filled from the data
// directory the first time it is needed, since a restarted agent owns what is there.
type claims struct {
	mu    sync.Mutex
	owned map[string]bool
}

// reserve says whether the database id may be taken: it is owned already, or there is room
// under max (zero means no limit). A true answer counts id as owned until release.
func (c *claims) reserve(id, dir string, max int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.owned == nil {
		c.owned = map[string]bool{}
		if es, err := os.ReadDir(dir); err == nil {
			for _, e := range es {
				if e.IsDir() && e.Name() != "backups" && e.Name() != setAsideDir {
					c.owned[e.Name()] = true
				}
			}
		}
	}

	if c.owned[id] {
		return true
	}

	if max > 0 && len(c.owned) >= max {
		return false
	}
	c.owned[id] = true

	return true
}

// release forgets a database the agent does not own: it was refused, or it was deleted.
func (c *claims) release(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.owned, id)
}

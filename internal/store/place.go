package store

import (
	"slices"
	"time"
)

// Place chooses the agent for a database (ADR-0038): of those in touch with room, not from,
// the one with the most free disk for each database it would then hold, so that hosts fill in
// proportion to their disks. Equal ones are told apart by name, so that everyone who asks gets
// the same answer. Empty if there is none.
func Place(agents []Agent, from string, now time.Time) string {
	var best string
	var most int64 = -1

	sorted := slices.SortedFunc(slices.Values(agents), func(a, b Agent) int {
		if a.ID < b.ID {
			return -1
		}

		return 1
	})
	for _, a := range sorted {
		if a.ID == from || LostAgent(agents, a.ID, now) || (a.MaxDatabases > 0 && a.Databases >= a.MaxDatabases) {
			continue
		}

		if room := max(a.FreeBytes, 0) / int64(a.Databases+1); room > most {
			best, most = a.ID, room
		}
	}

	return best
}

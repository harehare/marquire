package store

import (
	"time"

	"github.com/harehare/marquire/internal/ids"
)

// SavedQuery is a statement kept by name for one database: its author's alone, or, if Shared,
// everyone's who can read the database.
type SavedQuery struct {
	ID         string
	OrgID      ids.OrgID
	DatabaseID ids.DatabaseID
	// UserID is the author, empty once their account is gone.
	UserID string
	// Author is their address, empty once they have left the organization. It is only read.
	Author               string
	Name, Query          string
	Shared               bool
	CreatedAt, UpdatedAt time.Time
}

// VisibleTo says whether the user may see it at all.
func (q SavedQuery) VisibleTo(userID string) bool { return q.Shared || q.UserID == userID }

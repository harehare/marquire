package store

import (
	"time"

	"github.com/harehare/marquire/internal/ids"
)

// TokenCI is a short-lived token issued to a CI workflow a CITrust names. GrantID holds the
// trust's ID. It is not listed with API tokens and does not count against their limit.
const TokenCI = "ci"

// CITrust lets the workflows of one GitHub repository get tokens of one member.
type CITrust struct {
	ID     string
	OrgID  ids.OrgID
	UserID string
	// Repository is "owner/name"; RepositoryID is GitHub's own, empty until first used.
	Repository, RepositoryID string
	// Ref and Environment, if not empty, are the only ones accepted.
	Ref, Environment string
	Scopes           []string
	DatabaseIDs      []ids.DatabaseID
	CreatedAt        time.Time
	LastUsedAt       *time.Time
}

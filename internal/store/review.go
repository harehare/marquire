package store

import (
	"time"

	"github.com/harehare/marquire/internal/ids"
)

// ReviewWriteLapse is how long a write to a branch counts as in progress without word of it. A
// gateway says so every minute; past this one has died, and an approval need not wait for it.
const ReviewWriteLapse = 5 * time.Minute

// Review is a request to have a branch looked at before it is merged.
type Review struct {
	BranchID    ids.DatabaseID
	OrgID       ids.OrgID
	Title       string
	RequestedBy string
	// Revision counts writes to the branch since the request; Writing, those in progress.
	Revision int64
	Writing  int
	// ApprovedBy approved ApprovedRevision; "" when nobody has.
	ApprovedBy       string
	ApprovedRevision int64
	// MergeOp is the operation of the last merge made with it; "" if none.
	MergeOp   string
	CreatedAt time.Time
}

// Approved says whether the branch as it is now has been approved.
func (r Review) Approved() bool {
	return r.ApprovedBy != "" && r.ApprovedRevision == r.Revision && r.Writing == 0
}

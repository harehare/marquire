package client

import (
	"context"
	"time"
)

// Review is a request to have a branch looked at before it is merged.
type Review struct {
	BranchID    string `json:"branch_id"`
	Branch      string `json:"branch"`
	BaseID      string `json:"base_id"`
	Title       string `json:"title"`
	RequestedBy string `json:"requested_by"`
	// Revision grows with each write to the branch; an approval names the one that was looked at.
	Revision   int64  `json:"revision"`
	Approved   bool   `json:"approved"`
	ApprovedBy string `json:"approved_by,omitempty"`
	// ChangedBy is who has changed the branch, and so cannot approve it.
	ChangedBy  []string  `json:"changed_by"`
	Merging    bool      `json:"merging"`
	CreateTime time.Time `json:"create_time"`
}

// ListReviews lists the reviews that are open.
func (c *Client) ListReviews(ctx context.Context) ([]Review, error) {
	var out struct {
		Items []Review `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/reviews", nil, nil, &out)

	return out.Items, err
}

// GetReview returns a branch's open review.
func (c *Client) GetReview(ctx context.Context, branchID string) (Review, error) {
	var out Review
	_, err := c.do(ctx, "GET", "/v1/databases/"+branchID+"/review", nil, nil, &out)

	return out, err
}

// RequestReview asks for a branch to be reviewed. While it is open, SQL on the branch only reads.
func (c *Client) RequestReview(ctx context.Context, branchID, title string) (Review, error) {
	var out Review
	_, err := c.do(ctx, "POST", "/v1/databases/"+branchID+"/review", map[string]any{"title": title}, nil, &out)

	return out, err
}

// ApproveReview approves the branch as it was at revision. Only a signed-in person who did not
// ask for the review can.
func (c *Client) ApproveReview(ctx context.Context, branchID string, revision int64) (Review, error) {
	var out Review
	_, err := c.do(ctx, "POST", "/v1/databases/"+branchID+"/review/approve", map[string]any{"revision": revision}, nil, &out)

	return out, err
}

// CloseReview closes a branch's review.
func (c *Client) CloseReview(ctx context.Context, branchID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/databases/"+branchID+"/review", nil, nil, nil)
	return err
}

// MergeWithoutReview is Merge past the approval the source requires, which only an owner or
// admin who is signed in may do. The audit log records it.
func (c *Client) MergeWithoutReview(ctx context.Context, branchID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+branchID+"/merge", map[string]any{"bypass_review": true}, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

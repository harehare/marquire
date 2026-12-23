package sqlstore

import (
	"context"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

const reviewCols = `branch_id, org_id, title, requested_by, revision, writing, approved_by, approved_revision, merge_op, created_at`

func scanReview(r scanner) (store.Review, error) {
	var v store.Review
	var created int64

	if err := r.Scan(&v.BranchID, &v.OrgID, &v.Title, &v.RequestedBy, &v.Revision, &v.Writing, &v.ApprovedBy, &v.ApprovedRevision, &v.MergeOp, &created); err != nil {
		return v, notFound(err)
	}
	v.CreatedAt = fromMicros(created)

	return v, nil
}

// PutReview opens a request for the branch, replacing any there was.
func (s *Store) PutReview(ctx context.Context, v store.Review) error {
	if _, err := s.exec(ctx, `DELETE FROM reviews WHERE branch_id = ?`, v.BranchID); err != nil {
		return err
	}
	_, err := s.exec(ctx, `INSERT INTO reviews (`+reviewCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.BranchID, v.OrgID, v.Title, v.RequestedBy, v.Revision, v.Writing, v.ApprovedBy, v.ApprovedRevision, v.MergeOp, micros(v.CreatedAt))

	return err
}

func (s *Store) GetReview(ctx context.Context, orgID ids.OrgID, branchID ids.DatabaseID) (store.Review, error) {
	return scanReview(s.queryRow(ctx, `SELECT `+reviewCols+` FROM reviews WHERE branch_id = ? AND org_id = ?`, branchID, orgID))
}

func (s *Store) ListReviews(ctx context.Context, orgID ids.OrgID) ([]store.Review, error) {
	rows, err := s.query(ctx, `SELECT `+reviewCols+` FROM reviews WHERE org_id = ? ORDER BY created_at, branch_id`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Review

	for rows.Next() {
		v, err := scanReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}

	return out, rows.Err()
}

func (s *Store) DeleteReview(ctx context.Context, orgID ids.OrgID, branchID ids.DatabaseID) error {
	return s.one(ctx, `DELETE FROM reviews WHERE branch_id = ? AND org_id = ?`, branchID, orgID)
}

// ApproveReview approves the revision the reviewer saw: ErrNotFound if the branch has been written
// to since, or is being.
func (s *Store) ApproveReview(ctx context.Context, branchID ids.DatabaseID, userID string, revision int64) error {
	return s.one(ctx, `UPDATE reviews SET approved_by = ?, approved_revision = ? WHERE branch_id = ? AND revision = ? AND writing = 0`, userID, revision, branchID, revision)
}

// UseReview spends the approval on the merge made by opID.
func (s *Store) UseReview(ctx context.Context, branchID ids.DatabaseID, opID string) error {
	return s.one(ctx, `UPDATE reviews SET merge_op = ?, approved_by = '' WHERE branch_id = ?`, opID, branchID)
}

// WriteReviewed notes a write to the branch: it leaves any approval behind. writing is +1 as a
// write begins, -1 as it ends, and 0 for a change made at once. A branch without a request is
// left alone.
func (s *Store) WriteReviewed(ctx context.Context, branchID ids.DatabaseID, writing int) error {
	_, err := s.exec(ctx, `UPDATE reviews SET revision = revision + 1, writing = CASE WHEN writing + ? < 0 THEN 0 ELSE writing + ? END WHERE branch_id = ?`, writing, writing, branchID)
	return err
}

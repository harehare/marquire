package handler

// Review of a branch before it is merged. Someone asks for it; another member, signed in, approves
// the branch as they saw it; any later write to the branch leaves that approval behind. A database
// with require_review takes a branch's changes only so approved, or past it by an owner or admin
// who says so.

import (
	"context"
	"errors"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/webhook"
)

// signedIn says whether the caller is a person who signed in, not a token made for code: an
// approval is a person's. A session an API token made for itself does not count.
func (p *principal) signedIn() bool { return p.Kind == store.TokenSession && p.person }

// manages says whether the caller's role is one that runs the organization.
func (p *principal) manages() bool { return p.Role != store.RoleMember }

// merging says whether the review's last merge is still under way, and merged whether it was made.
func merging(ctx context.Context, st store.Store, r store.Review) (running, merged bool, err error) {
	if r.MergeOp == "" {
		return false, false, nil
	}

	op, err := st.GetOperation(ctx, r.OrgID, r.MergeOp)
	if errors.Is(err, store.ErrNotFound) {
		return false, false, nil
	} else if err != nil {
		return false, false, err
	}

	return op.State == store.OperationPending || op.State == store.OperationRunning, op.State == store.OperationSucceeded, nil
}

// openReview is the branch's request that is still to be merged.
func openReview(ctx context.Context, st store.Store, orgID ids.OrgID, branch ids.DatabaseID) (store.Review, error) {
	r, err := st.GetReview(ctx, orgID, branch)
	if err != nil {
		return r, err
	}

	if _, merged, err := merging(ctx, st, r); err != nil {
		return r, err
	} else if merged {
		return r, store.ErrNotFound
	}

	return r, nil
}

// approved says whether the branch as it is now may be merged into base on the strength of the
// review. Whoever approved it must still be one who could: a member of the organization, not
// suspended, let to change the database, and an owner or admin if base asks for that.
func approved(ctx context.Context, st store.Store, r store.Review, base store.Database) (bool, error) {
	if !r.Approved() {
		return false, nil
	}

	m, err := st.GetMembership(ctx, r.OrgID, r.ApprovedBy)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	u, err := st.GetUser(ctx, r.ApprovedBy)
	if err != nil {
		return false, err
	}

	if u.Suspended || base.Config.AdminsReview() && m.Role == store.RoleMember {
		return false, nil
	}

	a, err := memberAccess(ctx, st, r.OrgID, m.UserID, m.Role, r.BranchID)

	return a == store.AccessWrite, err
}

func (s *Server) toReview(ctx context.Context, st store.Store, r store.Review) (gen.Review, error) {
	d, err := st.GetDatabase(ctx, r.OrgID, r.BranchID)
	if err != nil {
		return gen.Review{}, err
	}

	running, _, err := merging(ctx, st, r)
	if err != nil {
		return gen.Review{}, err
	}

	base, err := st.GetDatabase(ctx, r.OrgID, d.BranchedFrom)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return gen.Review{}, err
	}

	stands, err := approved(ctx, st, r, base)
	if err != nil {
		return gen.Review{}, err
	}
	out := gen.Review{BranchId: string(r.BranchID), Branch: d.Name, BaseId: string(d.BranchedFrom), Title: r.Title, Revision: r.Revision,
		Approved: stands, Merging: running, CreateTime: r.CreatedAt}

	author, err := st.GetUser(ctx, r.RequestedBy)
	if err != nil {
		return out, err
	}
	out.RequestedBy = author.Email

	writers, err := st.ListBranchWriters(ctx, r.BranchID)
	if err != nil {
		return out, err
	}
	out.ChangedBy = []string{}

	for _, w := range writers {
		out.ChangedBy = append(out.ChangedBy, w.Email)
	}

	if stands {
		by, err := st.GetUser(ctx, r.ApprovedBy)
		if err != nil {
			return out, err
		}
		out.ApprovedBy = &by.Email
	}

	return out, nil
}

// reviewable returns a branch the caller may act on, or the error to answer with.
func (s *Server) reviewable(ctx context.Context, st store.Store, p *principal, id ids.DatabaseID) (store.Database, error) {
	if !p.mayUse(id) {
		return store.Database{}, errNotFound("database")
	}
	d, _, err := cowBranchOf(ctx, st, p, id)

	return d, err
}

func (s *Server) ListReviews(ctx context.Context, _ gen.ListReviewsRequestObject) (gen.ListReviewsResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	all, err := s.cfg.Store.ListReviews(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	out := gen.ReviewList{Items: []gen.Review{}}

	for _, r := range all {
		if _, merged, err := merging(ctx, s.cfg.Store, r); err != nil {
			return nil, err
		} else if merged || !p.mayUse(r.BranchID) {
			continue
		}

		v, err := s.toReview(ctx, s.cfg.Store, r)
		if errors.Is(err, store.ErrNotFound) {
			continue // the branch is gone
		} else if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, v)
	}

	return gen.ListReviews200JSONResponse(out), nil
}

func (s *Server) GetReview(ctx context.Context, req gen.GetReviewRequestObject) (gen.GetReviewResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}
	id := ids.DatabaseID(req.Id)

	if !p.mayUse(id) {
		return nil, errNotFound("database")
	}

	r, err := openReview(ctx, s.cfg.Store, p.OrgID, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("review")
	} else if err != nil {
		return nil, err
	}

	v, err := s.toReview(ctx, s.cfg.Store, r)
	if err != nil {
		return nil, err
	}

	return gen.GetReview200JSONResponse(v), nil
}

func (s *Server) RequestReview(ctx context.Context, req gen.RequestReviewRequestObject) (gen.RequestReviewResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}
	id := ids.DatabaseID(req.Id)
	title := ""

	if req.Body != nil && req.Body.Title != nil {
		title = strings.TrimSpace(*req.Body.Title)
	}
	var out gen.Review

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if _, err := s.reviewable(ctx, tx, p, id); err != nil {
			return err
		}

		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if _, err := openReview(ctx, tx, p.OrgID, id); err == nil {
			return errConflict("a review of this branch is already open; close it to ask again")
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		r := store.Review{BranchID: id, OrgID: p.OrgID, Title: title, RequestedBy: p.UserID, Revision: 1, CreatedAt: s.cfg.Now()}

		if err := tx.PutReview(ctx, r); err != nil {
			return err
		}

		if out, err = s.toReview(ctx, tx, r); err != nil {
			return err
		}

		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditReviewRequest, id.Resource(), title); err != nil {
			return err
		}

		return webhook.Emit(ctx, tx, p.OrgID, webhook.ReviewRequested, out, s.cfg.Now())
	})
	if err != nil {
		return nil, err
	}
	s.mailReviewers(ctx, p.OrgID, out)

	return gen.RequestReview201JSONResponse(out), nil
}

func (s *Server) ApproveReview(ctx context.Context, req gen.ApproveReviewRequestObject) (gen.ApproveReviewResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}

	if !p.signedIn() {
		return nil, errForbidden("only a person who signed in can approve: sign in with your password or provider (marquire login); the token from signing up, API tokens, CI workflows and applications do not count")
	}
	id := ids.DatabaseID(req.Id)
	var out gen.Review

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		d, err := s.reviewable(ctx, tx, p, id)
		if err != nil {
			return err
		}

		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		r, err := openReview(ctx, tx, p.OrgID, id)
		if errors.Is(err, store.ErrNotFound) {
			return errNotFound("review")
		} else if err != nil {
			return err
		}

		if r.RequestedBy == p.UserID {
			return errForbidden("you asked for this review: someone else has to approve it")
		}

		writers, err := tx.ListBranchWriters(ctx, id)
		if err != nil {
			return err
		}

		for _, w := range writers {
			if w.ID == p.UserID {
				return errForbidden("you have changed this branch: someone who has not has to approve it")
			}
		}

		base, err := tx.GetDatabase(ctx, p.OrgID, d.BranchedFrom)
		if err != nil {
			return err
		}

		if base.Config.AdminsReview() && !p.manages() {
			return errForbidden("only an owner or admin can approve changes to " + base.Name)
		}

		if err := tx.ApproveReview(ctx, id, p.UserID, req.Body.Revision, s.cfg.Now()); errors.Is(err, store.ErrNotFound) {
			return errConflict("the branch has been written to since you looked, or is being written to: look again")
		} else if err != nil {
			return err
		}
		r.ApprovedBy, r.ApprovedRevision = p.UserID, req.Body.Revision

		if out, err = s.toReview(ctx, tx, r); err != nil {
			return err
		}

		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditReviewApprove, id.Resource(), "requested by "+out.RequestedBy); err != nil {
			return err
		}

		return webhook.Emit(ctx, tx, p.OrgID, webhook.ReviewApproved, out, s.cfg.Now())
	})
	if err != nil {
		return nil, err
	}
	s.mailApproved(ctx, p.OrgID, out)

	return gen.ApproveReview200JSONResponse(out), nil
}

func (s *Server) CloseReview(ctx context.Context, req gen.CloseReviewRequestObject) (gen.CloseReviewResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}
	id := ids.DatabaseID(req.Id)

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if !p.mayUse(id) {
			return errNotFound("database")
		}

		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		r, err := tx.GetReview(ctx, p.OrgID, id)
		if errors.Is(err, store.ErrNotFound) {
			return errNotFound("review")
		} else if err != nil {
			return err
		}

		if r.RequestedBy != p.UserID && !p.manages() {
			return errForbidden("only the one who asked for it, an owner or an admin can close it")
		}

		if running, _, err := merging(ctx, tx, r); err != nil {
			return err
		} else if running {
			return errConflict("the branch is being merged")
		}

		if err := tx.DeleteReview(ctx, p.OrgID, id); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditReviewClose, id.Resource(), "")
	})
	if err != nil {
		return nil, err
	}

	return gen.CloseReview204Response{}, nil
}

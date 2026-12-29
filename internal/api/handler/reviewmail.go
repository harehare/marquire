package handler

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// Mail sent this way is best effort and sent after the answer: a slow mail server must not hold
// up, or fail, what it is about. Webhooks carry the same news, and are retried.
const backgroundMailTimeout = 2 * time.Minute

func (s *Server) inBackground(ctx context.Context, what string, f func(context.Context)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backgroundMailTimeout)

	go func() {
		defer cancel()
		defer func() {
			if v := recover(); v != nil {
				s.cfg.Logger.ErrorContext(ctx, what, slog.Any("panic", v))
			}
		}()
		f(ctx)
	}()
}

// mailReviewers tells the members who may approve a branch that they are asked to.
func (s *Server) mailReviewers(ctx context.Context, orgID ids.OrgID, r gen.Review) {
	// Closing and asking again mails everyone again, so it is only done so often.
	if ok, _ := s.lim.reviewMail.Allow(string(orgID)); !ok {
		return
	}
	s.lim.reviewMail.Fail(string(orgID))

	s.inBackground(ctx, "review mail", func(ctx context.Context) {
		base, err := s.cfg.Store.GetDatabase(ctx, orgID, ids.DatabaseID(r.BaseId))
		if err != nil {
			s.cfg.Logger.ErrorContext(ctx, "review mail", slog.Any("err", err))
			return
		}
		body := r.RequestedBy + " asks for a review of the branch " + r.Branch + " of " + base.Name + " before it is merged.\n\n" +
			reviewTitle(r) + s.reviewLink(orgID, r) +
			"Or from a terminal, signed in:\n\n  marquire db review show " + r.Branch + " -p\n"

		var cursor *store.Cursor
		for {
			members, next, err := s.cfg.Store.ListMembers(ctx, orgID, store.Page{Size: 100, After: cursor})
			if err != nil {
				s.cfg.Logger.ErrorContext(ctx, "review mail", slog.Any("err", err))
				return
			}

			for _, m := range members {
				if m.Email == r.RequestedBy || slices.Contains(r.ChangedBy, m.Email) || (base.Config.AdminsReview() && m.Role == store.RoleMember) {
					continue // they could not approve it
				}

				if a, err := memberAccess(ctx, s.cfg.Store, orgID, m.UserID, m.Role, base.ID); err != nil {
					s.cfg.Logger.ErrorContext(ctx, "review mail", slog.Any("err", err))
					return
				} else if a != store.AccessWrite {
					continue
				}
				s.notify(ctx, m.Email, "Review requested: "+r.Branch, body)
			}

			if next == nil {
				return
			}
			cursor = next
		}
	})
}

// mailApproved tells whoever asked for a review that the branch is approved.
func (s *Server) mailApproved(ctx context.Context, orgID ids.OrgID, r gen.Review) {
	s.inBackground(ctx, "review mail", func(ctx context.Context) {
		s.notify(ctx, r.RequestedBy, "Approved: "+r.Branch, deref(r.ApprovedBy)+" approved the branch "+r.Branch+". It can be merged, unless it is changed first: that takes the approval back.\n\n"+
			reviewTitle(r)+s.reviewLink(orgID, r))
	})
}

// reviewTitle is what the one who asked wrote, quoted so that it cannot pass for the service's words.
func reviewTitle(r gen.Review) string {
	if r.Title == "" {
		return ""
	}

	return "Title: " + strconv.Quote(r.Title) + "\n\n"
}

func (s *Server) reviewLink(orgID ids.OrgID, r gen.Review) string {
	if s.cfg.PublicURL == "" {
		return ""
	}

	return strings.TrimRight(s.cfg.PublicURL, "/") + "/orgs/" + string(orgID) + "/databases/" + r.BranchId + " (Backups tab)\n\n"
}

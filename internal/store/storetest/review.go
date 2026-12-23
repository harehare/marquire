package storetest

import (
	"testing"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func reviewCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"a review approves one revision, and a write leaves it behind": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			d := newDatabase(t, s, o.ID, "pr", base)

			r := store.Review{BranchID: d.ID, OrgID: o.ID, Title: "t", RequestedBy: u.ID, Revision: 1, CreatedAt: base}
			if err := s.PutReview(ctx, r); err != nil {
				t.Fatal(err)
			}
			get := func() store.Review {
				got, err := s.GetReview(ctx, o.ID, d.ID)
				if err != nil {
					t.Fatal(err)
				}

				return got
			}
			write := func(n int) {
				if err := s.WriteReviewed(ctx, d.ID, n); err != nil {
					t.Fatal(err)
				}
			}

			write(1)
			// A write in progress: nothing to approve yet.
			is(t, s.ApproveReview(ctx, d.ID, u.ID, get().Revision), store.ErrNotFound)
			write(-1)
			is(t, s.ApproveReview(ctx, d.ID, u.ID, 1), store.ErrNotFound)

			if err := s.ApproveReview(ctx, d.ID, u.ID, get().Revision); err != nil || !get().Approved() {
				t.Fatalf("%v %+v", err, get())
			}

			write(0)

			if get().Approved() {
				t.Fatal("still approved after a write")
			}

			if err := s.UseReview(ctx, d.ID, ids.New()); err != nil || get().MergeOp == "" || get().ApprovedBy != "" {
				t.Fatalf("%v %+v", err, get())
			}
			// Asking again starts over.
			if err := s.PutReview(ctx, r); err != nil || get().MergeOp != "" {
				t.Fatalf("%v %+v", err, get())
			}
			_, err := s.GetReview(ctx, "another-org", d.ID)
			is(t, err, store.ErrNotFound)

			if err := s.DeleteReview(ctx, o.ID, d.ID); err != nil {
				t.Fatal(err)
			}
			_, err = s.GetReview(ctx, o.ID, d.ID)
			is(t, err, store.ErrNotFound)
		},
	}
}

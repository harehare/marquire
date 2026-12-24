package storetest

import (
	"testing"
	"time"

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
				if err := s.WriteReviewed(ctx, d.ID, n, base); err != nil {
					t.Fatal(err)
				}
			}

			write(1)
			// A write in progress: nothing to approve yet.
			is(t, s.ApproveReview(ctx, d.ID, u.ID, get().Revision, base), store.ErrNotFound)
			write(-1)
			is(t, s.ApproveReview(ctx, d.ID, u.ID, 1, base), store.ErrNotFound)

			if err := s.ApproveReview(ctx, d.ID, u.ID, get().Revision, base); err != nil || !get().Approved() {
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
		"a write nothing is heard of stops holding an approval back": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			d := newDatabase(t, s, o.ID, "pr", base)

			if err := s.PutReview(ctx, store.Review{BranchID: d.ID, OrgID: o.ID, RequestedBy: u.ID, Revision: 1, CreatedAt: base}); err != nil {
				t.Fatal(err)
			}

			if err := s.WriteReviewed(ctx, d.ID, 1, base); err != nil { // and its gateway dies
				t.Fatal(err)
			}
			is(t, s.ApproveReview(ctx, d.ID, u.ID, 2, base.Add(store.ReviewWriteLapse)), store.ErrNotFound)

			if err := s.ApproveReview(ctx, d.ID, u.ID, 2, base.Add(store.ReviewWriteLapse+time.Second)); err != nil {
				t.Fatal(err)
			}

			if r, err := s.GetReview(ctx, o.ID, d.ID); err != nil || !r.Approved() {
				t.Fatalf("%v %+v", err, r)
			}
		},
		"who changed a branch is noted once, and goes with their account": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			d := newDatabase(t, s, o.ID, "pr", base)

			for range 2 {
				if err := s.AddBranchWriter(ctx, d.ID, u.ID); err != nil {
					t.Fatal(err)
				}
			}

			if w, err := s.ListBranchWriters(ctx, d.ID); err != nil || len(w) != 1 || w[0].ID != u.ID || w[0].Email != u.Email {
				t.Fatalf("%v %+v", err, w)
			}

			if err := s.PutReview(ctx, store.Review{BranchID: d.ID, OrgID: o.ID, RequestedBy: u.ID, Revision: 1, CreatedAt: base}); err != nil {
				t.Fatal(err)
			}

			if err := s.DeleteUser(ctx, u.ID, u.Email); err != nil {
				t.Fatal(err)
			}

			if w, err := s.ListBranchWriters(ctx, d.ID); err != nil || len(w) != 0 {
				t.Fatalf("%v %+v", err, w)
			}
		},
	}
}

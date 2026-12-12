package storetest

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func opCases() map[string]func(*testing.T, store.Store) {
	mk := func(id string, kind store.InstanceOpKind, agent string) store.InstanceOp {
		return store.InstanceOp{ID: id, Kind: kind, AgentID: agent, DatabaseID: "db1", BackupID: "b1", MqdbVersion: "0.4.2", CreatedAt: base}
	}

	return map[string]func(*testing.T, store.Store){
		"an op is asked for once, listed to its agent only, and reported by its agent only": func(t *testing.T, s store.Store) {
			first := mk("op1", "backup", "a1")
			first.ToTime = "2026-01-01T00:00:03.250Z"

			a, err := s.PutOp(ctx, first)
			if err != nil || a.State != "pending" || a.ToTime != first.ToTime {
				t.Fatalf("%+v %v", a, err)
			}

			again, err := s.PutOp(ctx, mk("op2", "backup", "a1"))
			if err != nil || again.ID != "op1" {
				t.Fatalf("asking again made a second op: %+v %v", again, err)
			}

			if got, _ := s.ListPendingOps(ctx, "a1"); len(got) != 1 || got[0].ID != "op1" {
				t.Fatalf("a1: %+v", got)
			}

			if got, _ := s.ListPendingOps(ctx, "a2"); len(got) != 0 {
				t.Fatalf("another agent sees it: %+v", got)
			}
			is(t, s.ReportOp(ctx, "op1", "a2", "succeeded", 1, "", base), store.ErrConflict)
			is(t, s.ReportOp(ctx, "nope", "a1", "succeeded", 1, "", base), store.ErrNotFound)

			if err := s.ReportOp(ctx, "op1", "a1", "succeeded", 4096, "", base.Add(time.Second)); err != nil {
				t.Fatal(err)
			}

			got, err := s.GetOp(ctx, "backup", "db1", "b1")
			if err != nil || got.State != "succeeded" || got.Bytes != 4096 {
				t.Fatalf("%+v %v", got, err)
			}

			if pend, _ := s.ListPendingOps(ctx, "a1"); len(pend) != 0 {
				t.Fatalf("a finished op is still pending: %+v", pend)
			}
			// Finished is final: asking again does not rerun it.
			if again, _ := s.PutOp(ctx, mk("op3", "backup", "a1")); again.State != "succeeded" {
				t.Fatalf("%+v", again)
			}
		},
		"a failed op is retried by asking again, a rejected one is not": func(t *testing.T, s store.Store) {
			op, _ := s.PutOp(ctx, mk("op1", "backup", "a1"))
			_ = s.ReportOp(ctx, op.ID, "a1", "failed", 0, "disk full", base)

			again, _ := s.PutOp(ctx, mk("op2", "backup", "a1"))
			if again.ID != "op1" || again.State != "pending" || again.Message != "" {
				t.Fatalf("%+v", again)
			}

			_ = s.ReportOp(ctx, op.ID, "a1", "rejected", 0, "no such store", base)
			if again, _ = s.PutOp(ctx, mk("op3", "backup", "a1")); again.State != "rejected" {
				t.Fatalf("%+v", again)
			}
		},
		"deleting a backup forgets its ops and no others": func(t *testing.T, s store.Store) {
			_, _ = s.PutOp(ctx, mk("op1", "backup", "a1"))
			_, _ = s.PutOp(ctx, mk("op2", "delete_backup", "a1"))
			r := mk("op3", "restore", "a1")
			r.DatabaseID, r.SourceDatabaseID = "db2", "db1"

			_, _ = s.PutOp(ctx, r)
			if err := s.DeleteBackupOps(ctx, "db1", "b1"); err != nil {
				t.Fatal(err)
			}
			_, err := s.GetOp(ctx, "backup", "db1", "b1")
			is(t, err, store.ErrNotFound)

			if _, err := s.GetOp(ctx, "restore", "db2", "b1"); err != nil {
				t.Fatalf("the restore was forgotten: %v", err)
			}
		},
	}
}

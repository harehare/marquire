package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func newOp(t *testing.T, s store.Store, org ids.OrgID, target string, created time.Time) store.Operation {
	t.Helper()

	op := store.Operation{ID: ids.New(), OrgID: org, Type: "create_database", Target: target, State: "pending", Step: "queued", CreatedAt: created, UpdatedAt: created, NextRunAt: created}
	if err := s.CreateOperation(ctx, op); err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}

	return op
}

const lease = time.Minute

func jobCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"claim takes the oldest due operation and nothing else": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			_, err := s.ClaimOperation(ctx, "w1", base, lease)
			is(t, err, store.ErrNotFound)
			a := newOp(t, s, o.ID, "databases/a", base)
			newOp(t, s, o.ID, "databases/b", base.Add(time.Second))

			got, err := s.ClaimOperation(ctx, "w1", base.Add(time.Hour), lease)
			if err != nil || got.ID != a.ID || got.State != "running" || got.LeaseOwner != "w1" || got.LeaseEpoch != 1 || got.Attempt != 1 {
				t.Fatalf("claim: %+v %v", got, err)
			}

			if got.LeaseExpiresAt == nil || !got.LeaseExpiresAt.Equal(base.Add(time.Hour).Add(lease)) {
				t.Fatalf("lease expiry = %v", got.LeaseExpiresAt)
			}

			if again, err := s.ClaimOperation(ctx, "w2", base.Add(time.Hour), lease); err != nil || again.Target != "databases/b" {
				t.Fatalf("second claim: %+v %v", again, err)
			}
			_, err = s.ClaimOperation(ctx, "w3", base.Add(time.Hour), lease)
			is(t, err, store.ErrNotFound) // both are running with live leases
		},
		"an operation waits for older unfinished operations on its target": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			first := newOp(t, s, o.ID, "databases/x", base)
			second := newOp(t, s, o.ID, "databases/x", base.Add(time.Second))
			other := newOp(t, s, o.ID, "databases/y", base.Add(2*time.Second))
			now := base.Add(time.Hour)
			c1, _ := s.ClaimOperation(ctx, "w", now, lease)

			c2, _ := s.ClaimOperation(ctx, "w", now, lease)
			if c1.ID != first.ID || c2.ID != other.ID {
				t.Fatalf("claimed %s then %s; want %s then %s (the younger op on x must wait)", c1.ID, c2.ID, first.ID, other.ID)
			}

			if _, err := s.ClaimOperation(ctx, "w", now, lease); err == nil {
				t.Fatal("claimed the younger operation while the older one runs")
			}

			if err := s.FinishOperation(ctx, other.ID, c2.LeaseEpoch, "succeeded", nil, now); err != nil {
				t.Fatal(err)
			}
			// A retry-pending older operation still holds its place in line.
			if err := s.RetryOperation(ctx, first.ID, c1.LeaseEpoch, now.Add(time.Hour), nil, now); err != nil {
				t.Fatal(err)
			}

			if _, err := s.ClaimOperation(ctx, "w", now.Add(time.Minute), lease); err == nil {
				t.Fatal("younger operation jumped a backing-off older one")
			}

			got, err := s.ClaimOperation(ctx, "w", now.Add(2*time.Hour), lease)
			if err != nil || got.ID != first.ID {
				t.Fatalf("after backoff: %+v %v", got, err)
			}

			if err := s.FinishOperation(ctx, first.ID, got.LeaseEpoch, "succeeded", nil, now.Add(2*time.Hour)); err != nil {
				t.Fatal(err)
			}

			got, err = s.ClaimOperation(ctx, "w", now.Add(2*time.Hour), lease)
			if err != nil || got.ID != second.ID {
				t.Fatalf("after the older one finished: %+v %v", got, err)
			}
		},
		"an expired lease can be taken over, and the old owner is fenced out": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			op := newOp(t, s, o.ID, "databases/x", base)

			a, _ := s.ClaimOperation(ctx, "a", base, lease)
			if _, err := s.ClaimOperation(ctx, "b", base.Add(lease/2), lease); err == nil {
				t.Fatal("took over a live lease")
			}

			if err := s.ExtendLease(ctx, op.ID, a.LeaseEpoch, base.Add(lease/2), lease); err != nil {
				t.Fatal(err)
			}
			late := base.Add(3 * lease)

			b, err := s.ClaimOperation(ctx, "b", late, lease)
			if err != nil || b.ID != op.ID || b.LeaseEpoch != a.LeaseEpoch+1 || b.Attempt != 2 || b.LeaseOwner != "b" {
				t.Fatalf("takeover: %+v %v", b, err)
			}
			// Every write by the old owner is rejected and changes nothing.
			cp := store.Checkpoint{Phase: "forward", StepIndex: 5, Step: "zombie", Progress: 0.9, At: late}
			is(t, s.CheckpointOperation(ctx, op.ID, a.LeaseEpoch, cp), store.ErrLeaseLost)
			is(t, s.ExtendLease(ctx, op.ID, a.LeaseEpoch, late, lease), store.ErrLeaseLost)
			is(t, s.RetryOperation(ctx, op.ID, a.LeaseEpoch, late, nil, late), store.ErrLeaseLost)
			is(t, s.FinishOperation(ctx, op.ID, a.LeaseEpoch, "succeeded", nil, late), store.ErrLeaseLost)

			got, _ := s.GetOperation(ctx, o.ID, op.ID)
			if got.Step == "zombie" || got.State != "running" || got.LeaseOwner != "b" {
				t.Fatalf("zombie write took effect: %+v", got)
			}
			// The new owner's writes work, and checkpoints are kept for the next claimant.
			cp = store.Checkpoint{Phase: "compensate", StepIndex: 1, Step: "undo:x", Progress: 0.5, At: late, Error: json.RawMessage(`{"detail":"boom"}`)}
			if err := s.CheckpointOperation(ctx, op.ID, b.LeaseEpoch, cp); err != nil {
				t.Fatal(err)
			}

			got, _ = s.GetOperation(ctx, o.ID, op.ID)
			if got.Phase != "compensate" || got.StepIndex != 1 || got.Step != "undo:x" || string(got.Error) != `{"detail":"boom"}` {
				t.Fatalf("checkpoint not saved: %+v", got)
			}

			if err := s.CheckpointOperation(ctx, op.ID, b.LeaseEpoch, store.Checkpoint{Phase: "compensate", StepIndex: 0, Step: "undo:y", At: late}); err != nil {
				t.Fatal(err)
			}

			if got, _ = s.GetOperation(ctx, o.ID, op.ID); string(got.Error) != `{"detail":"boom"}` {
				t.Fatalf("a checkpoint without an error erased the last error: %s", got.Error)
			}
		},
		"retry schedules a later attempt and finish ends the operation": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			op := newOp(t, s, o.ID, "databases/x", base)

			c, _ := s.ClaimOperation(ctx, "w", base, lease)
			if err := s.RetryOperation(ctx, op.ID, c.LeaseEpoch, base.Add(10*time.Second), json.RawMessage(`{"detail":"flaky"}`), base); err != nil {
				t.Fatal(err)
			}

			got, _ := s.GetOperation(ctx, o.ID, op.ID)
			if got.State != "pending" || got.LeaseOwner != "" || got.LeaseExpiresAt != nil || string(got.Error) != `{"detail":"flaky"}` || !got.NextRunAt.Equal(base.Add(10*time.Second)) {
				t.Fatalf("after retry: %+v", got)
			}

			if _, err := s.ClaimOperation(ctx, "w", base.Add(5*time.Second), lease); err == nil {
				t.Fatal("claimed before the backoff ended")
			}

			c, err := s.ClaimOperation(ctx, "w", base.Add(10*time.Second), lease)
			if err != nil || c.Attempt != 2 {
				t.Fatalf("second attempt: %+v %v", c, err)
			}

			if err := s.FinishOperation(ctx, op.ID, c.LeaseEpoch, "succeeded", nil, base.Add(11*time.Second)); err != nil {
				t.Fatal(err)
			}

			got, _ = s.GetOperation(ctx, o.ID, op.ID)
			if got.State != "succeeded" || got.Progress != 1 || got.FinishedAt == nil || got.LeaseOwner != "" || len(got.Error) != 0 {
				t.Fatalf("after finish: %+v", got)
			}

			if _, err := s.ClaimOperation(ctx, "w", base.Add(time.Hour), lease); err == nil {
				t.Fatal("claimed a finished operation")
			}
		},
		"only one operation per target can be running": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")

			run := func() error {
				return s.CreateOperation(ctx, store.Operation{ID: ids.New(), OrgID: o.ID, Type: "create_backup", Target: "databases/x", State: "running", CreatedAt: base, UpdatedAt: base})
			}
			if err := run(); err != nil {
				t.Fatal(err)
			}
			is(t, run(), store.ErrAlreadyExists)
		},
		"concurrent workers never claim the same operation twice": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")

			const n = 24
			for i := 0; i < n; i++ {
				newOp(t, s, o.ID, "databases/"+ids.New(), base.Add(time.Duration(i)*time.Millisecond))
			}
			var mu sync.Mutex
			claimed := map[string]int{}

			var wg sync.WaitGroup
			for w := 0; w < 6; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()

					for {
						c, err := s.ClaimOperation(ctx, ids.New(), base.Add(time.Hour), lease)
						if err != nil {
							return
						}
						mu.Lock()
						claimed[c.ID]++
						mu.Unlock()
					}
				}()
			}
			wg.Wait()

			if len(claimed) != n {
				t.Fatalf("claimed %d of %d operations", len(claimed), n)
			}

			for id, c := range claimed {
				if c != 1 {
					t.Fatalf("operation %s claimed %d times", id, c)
				}
			}
		},
		"branches: do not count as databases, and are listed once their time is up": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			mk := func(name string, from ids.DatabaseID, expires *time.Time, state store.DatabaseState) store.Database {
				d := store.Database{ID: ids.NewDatabaseID(), OrgID: o.ID, Name: name, MqdbVersion: "0.4.2", State: state, Version: 1, Generation: 1,
					BranchedFrom: from, ExpiresAt: expires, CreatedAt: base, UpdatedAt: base}
				if err := s.CreateDatabase(ctx, d); err != nil {
					t.Fatal(err)
				}

				return d
			}
			soon, later := base.Add(time.Hour), base.Add(48*time.Hour)
			src := mk("src", "", nil, "active")
			due := mk("due", src.ID, &soon, "active")
			mk("later", src.ID, &later, "active")
			mk("gone", src.ID, &soon, "deleting") // already being deleted

			if n, err := s.CountDatabases(ctx, o.ID); err != nil || n != 1 {
				t.Fatalf("databases = %d %v", n, err)
			}

			if n, err := s.CountBranches(ctx, o.ID); err != nil || n != 3 {
				t.Fatalf("branches = %d %v", n, err)
			}

			got, err := s.ListExpiredBranches(ctx, base.Add(2*time.Hour), 10)
			if err != nil || len(got) != 1 || got[0].ID != due.ID || got[0].BranchedFrom != src.ID || got[0].ExpiresAt == nil || !got[0].ExpiresAt.Equal(soon) {
				t.Fatalf("expired = %+v %v", got, err)
			}

			if got, _ := s.ListExpiredBranches(ctx, base, 10); len(got) != 0 {
				t.Fatalf("nothing is due yet: %+v", got)
			}
		},
		"drift: only databases with nothing running and no recent failure": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			mk := func(name string, state store.DatabaseState, gen, obs int64) store.Database {
				d := store.Database{ID: ids.NewDatabaseID(), OrgID: o.ID, Name: name, MqdbVersion: "0.4.2", State: state, Version: 1, Generation: gen, ObservedGeneration: obs, CreatedAt: base, UpdatedAt: base}
				if err := s.CreateDatabase(ctx, d); err != nil {
					t.Fatal(err)
				}

				return d
			}
			inSync := mk("insync", "active", 2, 2)
			drift := mk("drift", "active", 3, 2)
			busy := mk("busy", "active", 3, 2)
			failedRecently := mk("failedrecently", "active", 3, 2)
			deleting := mk("deleting", "deleting", 4, 4)
			mk("creating", "creating", 1, 0) // a create operation owns this; not drift
			mk("failed", "failed", 3, 0)     // needs a user's decision

			newOp(t, s, o.ID, busy.ID.Resource(), base)
			f := newOp(t, s, o.ID, failedRecently.ID.Resource(), base)

			c, _ := s.ClaimOperation(ctx, "w", base, lease)
			for c.ID != f.ID { // claim order is by age; finish whichever came first
				_ = s.FinishOperation(ctx, c.ID, c.LeaseEpoch, "succeeded", nil, base)
				c, _ = s.ClaimOperation(ctx, "w", base, lease)
			}

			if err := s.FinishOperation(ctx, f.ID, c.LeaseEpoch, "failed", nil, base.Add(30*time.Second)); err != nil {
				t.Fatal(err)
			}
			// busy's operation may have been consumed above; re-add one that stays pending.
			if ok, _ := s.HasActiveOperation(ctx, busy.ID.Resource()); !ok {
				newOp(t, s, o.ID, busy.ID.Resource(), base.Add(time.Minute))
			}

			got, err := s.ListDriftedDatabases(ctx, base.Add(time.Minute), time.Minute, 10)
			if err != nil {
				t.Fatal(err)
			}

			names := map[string]bool{}
			for _, d := range got {
				names[d.Name] = true
			}

			if !names[drift.Name] || !names[deleting.Name] || len(names) != 2 {
				t.Fatalf("drifted = %v (in sync %s)", names, inSync.Name)
			}
			// Once the cooldown has passed, the recently failed one is retried too.
			got, _ = s.ListDriftedDatabases(ctx, base.Add(5*time.Minute), time.Minute, 10)

			names = map[string]bool{}
			for _, d := range got {
				names[d.Name] = true
			}

			if !names["failedrecently"] {
				t.Fatalf("after cooldown: %v", names)
			}
		},
		"status changes do not touch the spec version": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			d := newDatabase(t, s, o.ID, "docs", base)

			g := int64(1)
			if err := s.SetDatabaseStatus(ctx, d.ID, "active", &g, nil, base.Add(time.Second)); err != nil {
				t.Fatal(err)
			}

			got, _ := s.GetDatabase(ctx, o.ID, d.ID)
			if got.State != "active" || got.ObservedGeneration != 1 || got.Version != d.Version {
				t.Fatalf("got %+v", got)
			}

			at := base.Add(time.Minute)
			if err := s.SetDatabaseStatus(ctx, d.ID, "deleting", nil, &at, at); err != nil {
				t.Fatal(err)
			}

			if _, err := s.GetDatabase(ctx, o.ID, d.ID); err == nil {
				t.Fatal("deleted database still visible")
			}

			any, err := s.GetDatabaseAny(ctx, d.ID)
			if err != nil || any.DeletedAt == nil || any.ObservedGeneration != 1 {
				t.Fatalf("any: %+v %v", any, err)
			}
			is(t, s.SetDatabaseStatus(ctx, ids.NewDatabaseID(), "active", nil, nil, at), store.ErrNotFound)
		},
	}
}

func instanceCases() map[string]func(*testing.T, store.Store) {
	mk := func(t *testing.T, s store.Store, org ids.OrgID, gen int64) store.Instance {
		in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: org, MqdbVersion: "0.4.2", Config: store.DatabaseConfig{}, Generation: gen, DataKey: "sealed", Run: "running", CreatedAt: base, UpdatedAt: base}
		if err := s.PutInstance(ctx, in); err != nil {
			t.Fatal(err)
		}

		return in
	}

	return map[string]func(*testing.T, store.Store){
		"instances: takeover": takeoverCase,
		"instance: put creates, then updates only the spec": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			in := mk(t, s, o.ID, 1)
			must := func(err error) {
				t.Helper()

				if err != nil {
					t.Fatal(err)
				}
			}
			must(s.SetInstanceRun(ctx, in.DatabaseID, "stopped", base))
			in2 := in
			in2.MqdbVersion, in2.Generation, in2.DataKey, in2.Run, in2.UpdatedAt = "0.5.0", 2, "other-key", "running", base.Add(time.Second)
			in2.Config = store.DatabaseConfig{}
			must(s.PutInstance(ctx, in2))
			got, err := s.GetInstance(ctx, in.DatabaseID)
			must(err)

			if got.MqdbVersion != "0.5.0" || got.Generation != 2 || got.DataKey != "sealed" || got.Run != "stopped" {
				t.Fatalf("got %+v: spec must change, key and run must not", got)
			}
			_, err = s.GetInstance(ctx, ids.NewDatabaseID())
			is(t, err, store.ErrNotFound)
		},
		"instance: size readings are kept as metrics, once a minute, and expire": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "met")
			in := mk(t, s, o.ID, 1)

			if err := s.ClaimInstance(ctx, in.DatabaseID, "a1"); err != nil {
				t.Fatal(err)
			}
			mem, cpu := int64(1000), int64(5000)
			report := func(at time.Time, bytes int64, withUse bool) {
				t.Helper()
				m := &store.Measure{StoreBytes: bytes, Documents: 2}

				if withUse {
					m.MemoryBytes, m.CPUMicros = &mem, &cpu
				}

				if err := s.ReportInstance(ctx, in.DatabaseID, "a1", store.InstanceReport{Phase: "running", Measure: m}, at); err != nil {
					t.Fatal(err)
				}
			}
			report(base.Add(10*time.Second), 10, true)
			report(base.Add(40*time.Second), 11, true) // the same minute: replaces the first
			report(base.Add(time.Minute), 12, false)   // no cgroup: size only
			report(base.Add(2*time.Hour), 13, true)

			got, err := s.ListMetrics(ctx, in.DatabaseID, base, base.Add(3*time.Hour))
			if err != nil || len(got) != 3 {
				t.Fatalf("readings = %+v, %v; want 3", got, err)
			}

			if got[0].StoreBytes != 11 || got[0].MemoryBytes == nil || *got[0].MemoryBytes != 1000 || *got[0].CPUMicros != 5000 {
				t.Fatalf("first = %+v", got[0])
			}

			if got[1].MemoryBytes != nil || got[1].CPUMicros != nil || got[1].StoreBytes != 12 {
				t.Fatalf("second = %+v", got[1])
			}

			if got, _ = s.ListMetrics(ctx, in.DatabaseID, base.Add(time.Minute), base.Add(2*time.Hour)); len(got) != 1 {
				t.Fatalf("range = %+v", got) // from is included, to is not
			}

			if n, err := s.DeleteMetricsBefore(ctx, base.Add(time.Hour)); err != nil || n != 2 {
				t.Fatalf("expired %d, %v; want 2", n, err)
			}

			if got, _ = s.ListMetrics(ctx, in.DatabaseID, base, base.Add(3*time.Hour)); len(got) != 1 {
				t.Fatalf("after expiry = %+v", got)
			}

			// Deleting the database takes its readings with it.
			if err := s.DeleteInstance(ctx, in.DatabaseID); err != nil {
				t.Fatal(err)
			}

			if got, _ = s.ListMetrics(ctx, in.DatabaseID, base, base.Add(3*time.Hour)); len(got) != 0 {
				t.Fatalf("after the instance was deleted = %+v", got)
			}
		},
		"instance: key rotation moves only when the agent has applied each step": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			in := mk(t, s, o.ID, 1)
			must := func(err error) {
				t.Helper()

				if err != nil {
					t.Fatal(err)
				}
			}
			must(s.ClaimInstance(ctx, in.DatabaseID, "a1"))
			is2 := func(got []ids.DatabaseID, err error, want int) {
				t.Helper()

				if err != nil || len(got) != want {
					t.Fatalf("got %v, %v; want %d instances", got, err, want)
				}
			}
			// Nothing staged: nothing to promote or expire.
			got1, err := s.PromoteStagedKeys(ctx, base)
			is2(got1, err, 0)
			got1, err = s.ExpirePreviousKeys(ctx, base.Add(time.Hour), base)
			is2(got1, err, 0)

			staged, err := s.BeginKeyRotation(ctx, in.DatabaseID, "next", false, base)
			must(err)

			if staged.NextDataKey != "next" || staged.DataKey != in.DataKey || staged.KeyEpoch != 1 {
				t.Fatalf("staged: %+v", staged)
			}
			_, err = s.BeginKeyRotation(ctx, in.DatabaseID, "again", false, base)
			is(t, err, store.ErrConflict) // one rotation at a time
			_, err = s.BeginKeyRotation(ctx, ids.NewDatabaseID(), "x", false, base)
			is(t, err, store.ErrNotFound)

			// Not promoted until the agent reports the staging epoch.
			got1, err = s.PromoteStagedKeys(ctx, base)
			is2(got1, err, 0)
			must(s.ReportInstance(ctx, in.DatabaseID, "a1", store.InstanceReport{ObservedGeneration: 1, ObservedKeyEpoch: 0, Phase: "running"}, base))
			got1, err = s.PromoteStagedKeys(ctx, base)
			is2(got1, err, 0)
			must(s.ReportInstance(ctx, in.DatabaseID, "a1", store.InstanceReport{ObservedGeneration: 1, ObservedKeyEpoch: 1, Phase: "running"}, base))
			got1, err = s.PromoteStagedKeys(ctx, base.Add(time.Minute))
			is2(got1, err, 1)

			got, _ := s.GetInstance(ctx, in.DatabaseID)
			if got.DataKey != "next" || got.PrevDataKey != in.DataKey || got.NextDataKey != "" || got.KeyEpoch != 2 || got.KeysRotatedAt == nil {
				t.Fatalf("promoted: %+v", got)
			}
			got1, err = s.PromoteStagedKeys(ctx, base.Add(time.Minute))
			is2(got1, err, 0) // promoting is not repeated

			// The previous key is dropped only after the grace period.
			got1, err = s.ExpirePreviousKeys(ctx, base, base.Add(time.Hour))
			is2(got1, err, 0)
			got1, err = s.ExpirePreviousKeys(ctx, base.Add(2*time.Minute), base.Add(time.Hour))
			is2(got1, err, 1)

			got, _ = s.GetInstance(ctx, in.DatabaseID)
			if got.PrevDataKey != "" || got.KeyEpoch != 3 || got.DataKey != "next" {
				t.Fatalf("expired: %+v", got)
			}

			// A revoking rotation keeps no previous key.
			_, err = s.BeginKeyRotation(ctx, in.DatabaseID, "third", true, base.Add(3*time.Minute))
			must(err)
			must(s.ReportInstance(ctx, in.DatabaseID, "a1", store.InstanceReport{ObservedGeneration: 1, ObservedKeyEpoch: 4, Phase: "running"}, base))
			got1, err = s.PromoteStagedKeys(ctx, base.Add(4*time.Minute))
			is2(got1, err, 1)

			got, _ = s.GetInstance(ctx, in.DatabaseID)
			if got.DataKey != "third" || got.PrevDataKey != "" || got.RevokeOld {
				t.Fatalf("revoked: %+v", got)
			}
			// A deleted instance is left alone.
			must(s.SetInstanceRun(ctx, in.DatabaseID, "absent", base))
			_, err = s.BeginKeyRotation(ctx, in.DatabaseID, "late", false, base)
			is(t, err, store.ErrConflict)
		},
		"instance: claim, report and ownership": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")

			in := mk(t, s, o.ID, 3)
			if err := s.ClaimInstance(ctx, in.DatabaseID, "a1"); err != nil {
				t.Fatal(err)
			}

			if err := s.ClaimInstance(ctx, in.DatabaseID, "a1"); err != nil {
				t.Fatalf("re-claim by the owner: %v", err)
			}
			is(t, s.ClaimInstance(ctx, in.DatabaseID, "a2"), store.ErrConflict)
			is(t, s.ClaimInstance(ctx, ids.NewDatabaseID(), "a1"), store.ErrNotFound)
			r := store.InstanceReport{ObservedGeneration: 3, Phase: "running", Addr: "127.0.0.1:9", Message: "ok"}
			is(t, s.ReportInstance(ctx, in.DatabaseID, "a2", r, base), store.ErrConflict)

			if err := s.ReportInstance(ctx, in.DatabaseID, "a1", r, base.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}

			got, _ := s.GetInstance(ctx, in.DatabaseID)
			if got.Phase != "running" || got.Addr != "127.0.0.1:9" || got.ObservedGeneration != 3 || got.ReportedAt == nil || got.AgentID != "a1" {
				t.Fatalf("got %+v", got)
			}
			// a1 sees its own; a2 sees nothing (taken); a fresh instance is visible to both.
			other := mk(t, s, o.ID, 1)
			l1, _ := s.ListInstances(ctx, "a1")

			l2, _ := s.ListInstances(ctx, "a2")
			if len(l1) != 2 || len(l2) != 1 || l2[0].DatabaseID != other.DatabaseID {
				t.Fatalf("a1 sees %d, a2 sees %v", len(l1), l2)
			}
		},
		"instance: absent is final": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")

			in := mk(t, s, o.ID, 1)
			if err := s.SetInstanceRun(ctx, in.DatabaseID, "absent", base); err != nil {
				t.Fatal(err)
			}

			if err := s.SetInstanceRun(ctx, in.DatabaseID, "absent", base); err != nil {
				t.Fatalf("absent twice: %v", err)
			}
			is(t, s.SetInstanceRun(ctx, in.DatabaseID, "running", base), store.ErrConflict)
			is(t, s.PutInstance(ctx, in), store.ErrConflict)

			if err := s.DeleteInstance(ctx, in.DatabaseID); err != nil {
				t.Fatal(err)
			}
			_, err := s.GetInstance(ctx, in.DatabaseID)
			is(t, err, store.ErrNotFound)
			is(t, s.SetInstanceRun(ctx, in.DatabaseID, "running", base), store.ErrNotFound)
		},
		"instance: idle means running, serving and quiet": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			serve := func(in store.Instance) {
				t.Helper()

				if err := s.ClaimInstance(ctx, in.DatabaseID, "a"); err != nil {
					t.Fatal(err)
				}

				if err := s.ReportInstance(ctx, in.DatabaseID, "a", store.InstanceReport{Phase: "running", Addr: "x:1"}, base); err != nil {
					t.Fatal(err)
				}
			}
			quiet, busy, starting := mk(t, s, o.ID, 1), mk(t, s, o.ID, 1), mk(t, s, o.ID, 1)
			serve(quiet)
			serve(busy)

			if err := s.TouchInstance(ctx, busy.DatabaseID, base.Add(9*time.Minute)); err != nil {
				t.Fatal(err)
			}
			_ = starting // never reported running

			got, err := s.ListIdleInstances(ctx, base.Add(10*time.Minute), 5*time.Minute, 10)
			if err != nil || len(got) != 1 || got[0].DatabaseID != quiet.DatabaseID {
				t.Fatalf("idle = %v %v", got, err)
			}

			_ = s.SetInstanceRun(ctx, quiet.DatabaseID, "stopped", base)
			if got, _ = s.ListIdleInstances(ctx, base.Add(time.Hour), 5*time.Minute, 10); len(got) != 1 || got[0].DatabaseID != busy.DatabaseID {
				t.Fatalf("a stopped instance is not idle: %v", got)
			}
			is(t, s.TouchInstance(ctx, ids.NewDatabaseID(), base), store.ErrNotFound)
		},
		"instance: each one has its own idle time, and always-on is never idle": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "bbb")
			serve := func(in store.Instance) {
				t.Helper()
				must := func(err error) {
					t.Helper()

					if err != nil {
						t.Fatal(err)
					}
				}
				must(s.ClaimInstance(ctx, in.DatabaseID, "a"))
				must(s.ReportInstance(ctx, in.DatabaseID, "a", store.InstanceReport{Phase: "running", Addr: "x:1"}, base))
			}
			mkIdle := func(idle *int) store.Instance {
				in := mk(t, s, o.ID, 1)
				in.Config.IdleAfterS = idle
				if err := s.PutInstance(ctx, in); err != nil {
					t.Fatal(err)
				}
				serve(in)

				return in
			}
			sec := func(n int) *int { return &n }
			dflt, quick, slow, always := mkIdle(nil), mkIdle(sec(60)), mkIdle(sec(3600)), mkIdle(sec(0))
			set := func(in []store.Instance) map[ids.DatabaseID]bool {
				m := map[ids.DatabaseID]bool{}
				for _, i := range in {
					m[i.DatabaseID] = true
				}

				return m
			}

			// Two minutes in: only the one that scales to zero after a minute is idle.
			got, err := s.ListIdleInstances(ctx, base.Add(2*time.Minute), 5*time.Minute, 10)
			if m := set(got); err != nil || len(m) != 1 || !m[quick.DatabaseID] {
				t.Fatalf("after 2m: %v %v", got, err)
			}
			// Ten minutes in: the default one too, not the slow one, never the always-on one.
			got, _ = s.ListIdleInstances(ctx, base.Add(10*time.Minute), 5*time.Minute, 10)
			if m := set(got); len(m) != 2 || !m[quick.DatabaseID] || !m[dflt.DatabaseID] {
				t.Fatalf("after 10m: %v", got)
			}

			got, _ = s.ListIdleInstances(ctx, base.Add(48*time.Hour), 5*time.Minute, 10)
			if m := set(got); len(m) != 3 || m[always.DatabaseID] || !m[slow.DatabaseID] {
				t.Fatalf("after 2 days: %v", got)
			}
			// An always-on instance that is stopped needs starting.
			_ = s.SetInstanceRun(ctx, always.DatabaseID, "stopped", base)
			if got, err := s.ListAlwaysOnStopped(ctx, 10); err != nil || len(got) != 1 || got[0].DatabaseID != always.DatabaseID {
				t.Fatalf("always-on stopped = %v %v", got, err)
			}
			// A change of config reaches the column.
			always.Config.IdleAfterS = nil
			always.Generation++
			always.UpdatedAt = base
			if err := s.PutInstance(ctx, always); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.ListAlwaysOnStopped(ctx, 10); len(got) != 0 {
				t.Fatalf("no longer always on, but listed: %v", got)
			}
		},
		"instance: what a trial vacuum reclaimed is kept, listed by age and size, and forgotten when a hold ends": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "mmm")
			stopped := func(size int64) store.Instance {
				in := mk(t, s, o.ID, 1)
				if err := s.PutInstance(ctx, in); err != nil {
					t.Fatal(err)
				}

				if err := s.ClaimInstance(ctx, in.DatabaseID, "a"); err != nil {
					t.Fatal(err)
				}

				if err := s.ReportInstance(ctx, in.DatabaseID, "a", store.InstanceReport{Phase: "stopped", Measure: &store.Measure{StoreBytes: size}}, base); err != nil {
					t.Fatal(err)
				}
				_ = s.SetInstanceRun(ctx, in.DatabaseID, "stopped", base)

				return in
			}
			small, large := stopped(10), stopped(1000)
			ids := func(in []store.Instance) map[string]bool {
				m := map[string]bool{}
				for _, i := range in {
					m[string(i.DatabaseID)] = true
				}

				return m
			}

			got, err := s.ListMeasurable(ctx, base, 100, 10)
			if m := ids(got); err != nil || len(m) != 1 || !m[string(small.DatabaseID)] {
				t.Fatalf("under 100 bytes: %v %v", got, err)
			}

			if got, _ := s.ListMeasurable(ctx, base, 10000, 10); len(got) != 2 {
				t.Fatalf("both: %v", got)
			}

			if err := s.SetInstanceDead(ctx, small.DatabaseID, 7, base.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}

			if in, _ := s.GetInstance(ctx, small.DatabaseID); in.DeadBytes == nil || *in.DeadBytes != 7 || in.DeadMeasuredAt == nil {
				t.Fatalf("not kept: %+v", in)
			}
			// Measured after the cutoff: not due again. The one never measured still is.
			if got, _ := s.ListMeasurable(ctx, base, 10000, 10); len(got) != 1 || got[0].DatabaseID != large.DatabaseID {
				t.Fatalf("due: %v", got)
			}
			// A running one is not measured: the copy of a file being written may not open.
			_ = s.SetInstanceRun(ctx, large.DatabaseID, "running", base)

			if got, _ := s.ListMeasurable(ctx, base, 10000, 10); len(got) != 0 {
				t.Fatalf("a running instance is listed: %v", got)
			}
			// A compaction makes the figure stale.
			if err := s.HoldInstance(ctx, small.DatabaseID, "compact", base); err != nil {
				t.Fatal(err)
			}

			if err := s.ReleaseInstance(ctx, small.DatabaseID, base); err != nil {
				t.Fatal(err)
			}

			if in, _ := s.GetInstance(ctx, small.DatabaseID); in.DeadBytes != nil || in.DeadMeasuredAt != nil {
				t.Fatalf("still there: %+v", in)
			}
		},
		"instance: copy-on-write branches are counted for their base until they are gone, and are not measured": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "nnn")
			put := func() store.Instance {
				in := mk(t, s, o.ID, 1)
				if err := s.PutInstance(ctx, in); err != nil {
					t.Fatal(err)
				}

				if err := s.ClaimInstance(ctx, in.DatabaseID, "a"); err != nil {
					t.Fatal(err)
				}

				if err := s.ReportInstance(ctx, in.DatabaseID, "a", store.InstanceReport{Phase: "stopped", Measure: &store.Measure{StoreBytes: 10}}, base); err != nil {
					t.Fatal(err)
				}
				_ = s.SetInstanceRun(ctx, in.DatabaseID, "stopped", base)

				return in
			}
			baseIn, branch := put(), put()

			if n, err := s.CountCowBranches(ctx, baseIn.DatabaseID); err != nil || n != 0 {
				t.Fatalf("none yet: %d %v", n, err)
			}

			if err := s.SetInstanceCow(ctx, branch.DatabaseID, baseIn.DatabaseID); err != nil {
				t.Fatal(err)
			}

			if n, _ := s.CountCowBranches(ctx, baseIn.DatabaseID); n != 1 {
				t.Fatalf("one branch: %d", n)
			}
			// Only a branch is made due: an instance whose database does not expire is left alone.
			if n, err := s.ExpireBranchesOf(ctx, baseIn.DatabaseID, base); err != nil || n != 0 {
				t.Fatalf("expired a database that does not expire: %d %v", n, err)
			}

			if got, _ := s.GetInstance(ctx, branch.DatabaseID); got.CowOf != baseIn.DatabaseID {
				t.Fatalf("not kept: %+v", got)
			}
			// What shares pages is not measured (a vacuum of a copy would not mean anything); its base is.
			got, _ := s.ListMeasurable(ctx, base, 1000, 10)
			if len(got) != 1 || got[0].DatabaseID != baseIn.DatabaseID {
				t.Fatalf("measurable: %+v", got)
			}

			if err := s.SetInstanceCow(ctx, ids.DatabaseID("none"), baseIn.DatabaseID); err != store.ErrNotFound {
				t.Fatalf("a missing instance: %v", err)
			}
		},
		"database: branches are listed by what they were branched from, in their organization": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "bbb")
			other, _ := newOrg(t, s, "ccc")
			src := newDatabase(t, s, o.ID, "src", base)
			br := store.Database{ID: ids.NewDatabaseID(), OrgID: o.ID, Name: "br", MqdbVersion: "0.4.2", State: store.DatabaseActive, Version: 1, Generation: 1, BranchedFrom: src.ID, CreatedAt: base, UpdatedAt: base}
			if err := s.CreateDatabase(ctx, br); err != nil {
				t.Fatal(err)
			}

			if got, err := s.ListBranchIDs(ctx, o.ID, []ids.DatabaseID{src.ID, br.ID}); err != nil || len(got) != 1 || got[0] != br.ID {
				t.Fatalf("branches: %v %v", got, err)
			}

			if got, err := s.ListBranchIDs(ctx, other.ID, []ids.DatabaseID{src.ID}); err != nil || len(got) != 0 {
				t.Fatalf("another organization's: %v %v", got, err)
			}

			if got, err := s.ListBranchIDs(ctx, o.ID, nil); err != nil || len(got) != 0 {
				t.Fatalf("of nothing: %v %v", got, err)
			}
		},
		"database: a branch is promoted to a database that does not expire, once": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "ppp")
			src := newDatabase(t, s, o.ID, "src", base)
			exp := base.Add(time.Hour)
			br := store.Database{ID: ids.NewDatabaseID(), OrgID: o.ID, Name: "br", MqdbVersion: "0.4.2", State: store.DatabaseActive, Version: 1, Generation: 1, BranchedFrom: src.ID, ExpiresAt: &exp, CreatedAt: base, UpdatedAt: base}
			if err := s.CreateDatabase(ctx, br); err != nil {
				t.Fatal(err)
			}

			if n, _ := s.CountBranches(ctx, o.ID); n != 1 {
				t.Fatalf("branches: %d", n)
			}

			if err := s.PromoteBranch(ctx, o.ID, br.ID, base); err != nil {
				t.Fatal(err)
			}

			got, _ := s.GetDatabase(ctx, o.ID, br.ID)
			if got.BranchedFrom != "" || got.ExpiresAt != nil || got.Version != 2 {
				t.Fatalf("not promoted: %+v", got)
			}

			if nb, _ := s.CountBranches(ctx, o.ID); nb != 0 {
				t.Fatalf("still a branch: %d", nb)
			}

			if nd, _ := s.CountDatabases(ctx, o.ID); nd != 2 {
				t.Fatalf("databases: %d", nd)
			}
			// Not a branch (any more): nothing to do.
			if err := s.PromoteBranch(ctx, o.ID, br.ID, base); err != store.ErrNotFound {
				t.Fatalf("again: %v", err)
			}

			if err := s.PromoteBranch(ctx, o.ID, src.ID, base); err != store.ErrNotFound {
				t.Fatalf("a database that never was: %v", err)
			}
		},
		"instance: a held instance is stopped and cannot be woken until it is released": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "hhh")
			in := mk(t, s, o.ID, 1)
			in.Config.IdleAfterS = new(int) // always on: the one that would be restarted at once
			if err := s.PutInstance(ctx, in); err != nil {
				t.Fatal(err)
			}

			if err := s.HoldInstance(ctx, in.DatabaseID, "compact", base); err != nil {
				t.Fatal(err)
			}

			got, _ := s.GetInstance(ctx, in.DatabaseID)
			if got.Hold != "compact" || got.Run != store.RunStopped {
				t.Fatalf("held = %+v", got)
			}
			// Holding again for the same reason is a retry; for another reason it is refused.
			if err := s.HoldInstance(ctx, in.DatabaseID, "compact", base); err != nil {
				t.Fatalf("same reason again: %v", err)
			}

			if err := s.HoldInstance(ctx, in.DatabaseID, "other", base); !errors.Is(err, store.ErrHeld) {
				t.Fatalf("another reason: %v", err)
			}

			if err := s.SetInstanceRun(ctx, in.DatabaseID, store.RunRunning, base); !errors.Is(err, store.ErrHeld) {
				t.Fatalf("waking a held instance: %v", err)
			}

			if got, _ := s.ListAlwaysOnStopped(ctx, 10); len(got) != 0 {
				t.Fatalf("a held instance is listed to be restarted: %v", got)
			}
			// Releasing lifts the hold and leaves it stopped.
			if err := s.ReleaseInstance(ctx, in.DatabaseID, base); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetInstance(ctx, in.DatabaseID); got.Hold != "" || got.Run != store.RunStopped {
				t.Fatalf("released = %+v", got)
			}

			if err := s.SetInstanceRun(ctx, in.DatabaseID, store.RunRunning, base); err != nil {
				t.Fatalf("waking after the release: %v", err)
			}

			if err := s.ReleaseInstance(ctx, in.DatabaseID, base); err != nil {
				t.Fatalf("releasing what is not held: %v", err)
			}

			if err := s.HoldInstance(ctx, ids.NewDatabaseID(), "compact", base); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("holding nothing: %v", err)
			}
		},
	}
}

func observabilityCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"agents: a poll is a heartbeat": func(t *testing.T, s store.Store) {
			if err := s.TouchAgent(ctx, "a1", base); err != nil {
				t.Fatal(err)
			}

			if err := s.TouchAgent(ctx, "a1", base.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}

			if err := s.TouchAgent(ctx, "a2", base.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}

			got, err := s.ListAgents(ctx)
			if err != nil || len(got) != 2 || got[0].ID != "a1" || !got[0].FirstSeen.Equal(base) || !got[0].LastSeen.Equal(base.Add(time.Minute)) {
				t.Fatalf("%+v %v", got, err)
			}

			// What it says of its host, and how many databases are its own.
			if got[0].FreeBytes != -1 || got[0].Databases != 0 {
				t.Fatalf("before it says: %+v", got[0])
			}
			o, _ := newOrg(t, s, "aaa")
			db := ids.New()
			if err := s.PutInstance(ctx, store.Instance{DatabaseID: ids.DatabaseID(db), OrgID: o.ID, MqdbVersion: "0.5.0", Generation: 1, DataKey: "k", Run: store.RunState("stopped"), CreatedAt: base, UpdatedAt: base}); err != nil {
				t.Fatal(err)
			}

			if err := s.ClaimInstance(ctx, ids.DatabaseID(db), "a1"); err != nil {
				t.Fatal(err)
			}

			if err := s.SetAgentCapacity(ctx, "a1", 5<<30, 10); err != nil {
				t.Fatal(err)
			}

			if got, err = s.ListAgents(ctx); err != nil || got[0].FreeBytes != 5<<30 || got[0].MaxDatabases != 10 || got[0].Databases != 1 || got[1].Databases != 0 {
				t.Fatalf("capacity: %+v %v", got, err)
			}
		},
		"stats: operations by state and the oldest unfinished": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")

			by, oldest, err := s.OperationStats(ctx)
			if err != nil || len(by) != 0 || oldest != nil {
				t.Fatalf("empty: %v %v %v", by, oldest, err)
			}
			a := newOp(t, s, o.ID, "databases/a", base)
			newOp(t, s, o.ID, "databases/b", base.Add(time.Hour))

			c, _ := s.ClaimOperation(ctx, "w", base.Add(2*time.Hour), lease)
			if c.ID != a.ID {
				t.Fatal("unexpected claim")
			}

			if err := s.FinishOperation(ctx, c.ID, c.LeaseEpoch, "succeeded", nil, base.Add(2*time.Hour)); err != nil {
				t.Fatal(err)
			}

			by, oldest, err = s.OperationStats(ctx)
			if err != nil || by["succeeded"] != 1 || by["pending"] != 1 || oldest == nil || !oldest.Equal(base.Add(time.Hour)) {
				t.Fatalf("%v %v %v", by, oldest, err)
			}
		},
		"stats: instances by phase": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			for _, ph := range []store.InstancePhase{"", store.PhaseRunning, store.PhaseRunning, store.PhaseStopped} {
				in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: o.ID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: "running", CreatedAt: base, UpdatedAt: base}
				if err := s.PutInstance(ctx, in); err != nil {
					t.Fatal(err)
				}

				if ph != "" {
					_ = s.ClaimInstance(ctx, in.DatabaseID, "a")
					_ = s.ReportInstance(ctx, in.DatabaseID, "a", store.InstanceReport{Phase: ph}, base)
				}
			}

			got, err := s.InstanceStats(ctx)
			if err != nil || got["unknown"] != 1 || got["running"] != 2 || got["stopped"] != 1 {
				t.Fatalf("%v %v", got, err)
			}
		},
		"trace context is stored with operations and instances": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "aaa")
			tp := "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"

			op := store.Operation{ID: ids.New(), OrgID: o.ID, Type: "create_database", Target: "databases/x", State: "pending", Traceparent: tp, CreatedAt: base, UpdatedAt: base}
			if err := s.CreateOperation(ctx, op); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetOperation(ctx, o.ID, op.ID); got.Traceparent != tp {
				t.Fatalf("operation: %q", got.Traceparent)
			}
			in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: o.ID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: "running", Traceparent: tp, CreatedAt: base, UpdatedAt: base}
			_ = s.PutInstance(ctx, in)
			in.Traceparent = "00-11111111111111111111111111111111-2222222222222222-01"
			in.UpdatedAt = base.Add(time.Second)

			_ = s.PutInstance(ctx, in)
			if got, _ := s.GetInstance(ctx, in.DatabaseID); got.Traceparent != in.Traceparent {
				t.Fatalf("instance: %q", got.Traceparent)
			}
		},
		"audit: entries chain, in order, even when appended concurrently": func(t *testing.T, s store.Store) {
			const n = 20

			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()

					_, err := s.AppendAudit(ctx, store.AuditEvent{At: base.Add(time.Duration(i) * time.Second), OrgID: "o", Actor: "u", Action: "x", Target: "t", Detail: "d"})
					if err != nil {
						t.Error(err)
					}
				}(i)
			}
			wg.Wait()

			got, err := s.ListAudit(ctx, 0, 100)
			if err != nil || len(got) != n {
				t.Fatalf("%d entries: %v", len(got), err)
			}

			last, err := store.VerifyAudit("", 0, got)
			if err != nil || last != got[n-1].Hash {
				t.Fatalf("verify: %v", err)
			}
			// Paging continues the chain.
			page, _ := s.ListAudit(ctx, 5, 3)
			if len(page) != 3 || page[0].Seq != 6 {
				t.Fatalf("page: %+v", page)
			}

			if _, err := store.VerifyAudit(got[4].Hash, 5, page); err != nil {
				t.Fatalf("verify page: %v", err)
			}
		},
		"old audit entries are pruned and the rest still continue the chain": func(t *testing.T, s store.Store) {
			for i := range 5 {
				if _, err := s.AppendAudit(ctx, store.AuditEvent{At: base.Add(time.Duration(i) * time.Hour), OrgID: "o", Actor: "u", Action: "x", Target: "t"}); err != nil {
					t.Fatal(err)
				}
			}

			if n, err := s.PruneAudit(ctx, base, base); err != nil || n != 0 {
				t.Fatalf("nothing is old enough: %d %v", n, err)
			}

			// Two processes at once remove them once, and record it once.
			var wg sync.WaitGroup
			var mu sync.Mutex
			var removed int64

			for range 2 {
				wg.Go(func() {
					n, err := s.PruneAudit(ctx, base.Add(3*time.Hour), base.Add(9*time.Hour))
					if err != nil {
						t.Error(err)
					}
					mu.Lock()
					removed += n
					mu.Unlock()
				})
			}
			wg.Wait()

			seq, hash, err := s.AuditStart(ctx)
			if err != nil || removed != 3 || seq != 3 {
				t.Fatalf("removed %d, starts after %d: %v", removed, seq, err)
			}

			left, err := s.ListAudit(ctx, seq, 100)
			if err != nil || len(left) != 3 || left[2].Action != store.AuditLogPrune || left[2].Detail != store.PruneNote(seq, hash) {
				t.Fatalf("%+v %v", left, err)
			}

			if _, err := store.VerifyAudit(hash, seq, left); err != nil {
				t.Fatal(err)
			}
		},
		"mailed codes and idempotency keys that no longer count are removed": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")

			for i, at := range []time.Time{base, base.Add(72 * time.Hour)} {
				name := strconv.Itoa(i)
				is(t, s.PutEmailToken(ctx, store.EmailToken{Hash: name, UserID: u.ID, Purpose: "verify", ExpiresAt: at, CreatedAt: base}), nil)
				is(t, s.PutIdempotency(ctx, store.Idempotency{OrgID: o.ID, Key: name, RequestHash: "h", Response: []byte("{}"), CreatedAt: at}), nil)
			}
			is(t, s.DeleteStale(ctx, base.Add(48*time.Hour)), nil)

			_, err := s.GetIdempotency(ctx, o.ID, "0", base)
			is(t, err, store.ErrNotFound)
			_, err = s.GetIdempotency(ctx, o.ID, "1", base)
			is(t, err, nil)
			_, err = s.ConsumeEmailToken(ctx, "0", "verify", base.Add(-time.Hour))
			is(t, err, store.ErrNotFound)
			_, err = s.ConsumeEmailToken(ctx, "1", "verify", base)
			is(t, err, nil)
		},
	}
}

// takeoverCase: a takeover moves an instance to another agent under a new epoch, and nothing from
// before it is accepted.
func takeoverCase(t *testing.T, s store.Store) {
	ctx := context.Background()
	id := ids.New()
	on := true

	if err := s.PutInstance(ctx, store.Instance{DatabaseID: ids.DatabaseID(id), OrgID: ids.NewOrgID(), MqdbVersion: "0.5.0", Generation: 1, DataKey: "k", Run: store.RunRunning,
		Config: store.DatabaseConfig{Replicated: &on}, CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}

	if err := s.ClaimInstance(ctx, ids.DatabaseID(id), "a1"); err != nil {
		t.Fatal(err)
	}
	copied := base.Add(time.Second)

	if err := s.ReportInstance(ctx, ids.DatabaseID(id), "a1", store.InstanceReport{Phase: store.PhaseRunning, Addr: "h:1", ReplicatedAt: &copied}, base); err != nil {
		t.Fatal(err)
	}

	if err := s.TakeOverInstance(ctx, ids.DatabaseID(id), "someone-else", "a2", base); err != store.ErrConflict {
		t.Fatalf("from an agent that does not hold it: %v", err)
	}

	if err := s.TakeOverInstance(ctx, ids.DatabaseID(id), "a1", "a2", base); err != nil {
		t.Fatal(err)
	}

	in, err := s.GetInstance(ctx, ids.DatabaseID(id))
	if err != nil || in.AgentID != "a2" || in.Epoch != 1 || in.ReplicaEpoch != 0 || in.Addr != "" || in.ReplicatedAt == nil {
		t.Fatalf("taken over: %+v %v", in, err)
	}

	for _, stale := range []struct {
		agent string
		epoch int64
	}{{"a1", 0}, {"a2", 0}} {
		if err := s.ReportInstance(ctx, ids.DatabaseID(id), stale.agent, store.InstanceReport{Epoch: stale.epoch, Phase: store.PhaseRunning}, base); err != store.ErrConflict {
			t.Fatalf("a report from before the takeover (%+v): %v", stale, err)
		}
	}

	if err := s.ReportInstance(ctx, ids.DatabaseID(id), "a2", store.InstanceReport{Epoch: 1, Phase: store.PhaseRunning, ReplicatedAt: &copied}, base); err != nil {
		t.Fatal(err)
	}

	if in, err = s.GetInstance(ctx, ids.DatabaseID(id)); err != nil || in.ReplicaEpoch != 1 {
		t.Fatalf("after the new host copied: %+v %v", in, err)
	}

	// A move changes hands only when the holder says so, and only if still asked to.
	if err := s.FinishMove(ctx, ids.DatabaseID(id), "a2", 1, base); err != store.ErrConflict {
		t.Fatalf("handed over without being asked: %v", err)
	}

	for _, to := range []string{"a1", ""} { // asked, then called off
		if err := s.SetInstanceMove(ctx, ids.DatabaseID(id), "a2", to, base); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.FinishMove(ctx, ids.DatabaseID(id), "a2", 1, base); err != store.ErrConflict {
		t.Fatalf("handed over a move called off: %v", err)
	}

	if err := s.SetInstanceMove(ctx, ids.DatabaseID(id), "a2", "a3", base); err != nil {
		t.Fatal(err)
	}

	if err := s.FinishMove(ctx, ids.DatabaseID(id), "a2", 0, base); err != store.ErrConflict {
		t.Fatalf("handed over from an old epoch: %v", err)
	}

	if err := s.FinishMove(ctx, ids.DatabaseID(id), "a2", 1, copied); err != nil {
		t.Fatal(err)
	}

	if in, err = s.GetInstance(ctx, ids.DatabaseID(id)); err != nil || in.AgentID != "a3" || in.Epoch != 2 || in.ReplicaEpoch != 1 || in.MoveTo != "" || in.Phase != "" {
		t.Fatalf("moved: %+v %v", in, err)
	}

	if err := s.TakeOverInstance(ctx, ids.DatabaseID(id), "a3", "a2", base); err != nil {
		t.Fatal(err)
	}

	// A backup taken on a lost agent is asked of the one that holds the database now.
	for agent, seen := range map[string]time.Time{"a1": base.Add(-time.Hour), "a2": base} {
		if err := s.TouchAgent(ctx, agent, seen); err != nil {
			t.Fatal(err)
		}
	}
	backup := store.InstanceOp{AgentID: "a1", DatabaseID: ids.DatabaseID(id)}

	if got, err := store.BackupHolder(ctx, s, backup, base); err != nil || got != "a2" {
		t.Fatalf("holder of a lost agent's backup: %q %v", got, err)
	}

	if got, err := store.BackupHolder(ctx, s, backup, base.Add(-time.Hour)); err != nil || got != "a1" {
		t.Fatalf("holder while the agent is in touch: %q %v", got, err)
	}

	// Turning replication off forgets the copy.
	off := false
	in.Config.Replicated = &off

	if err := s.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}

	if in, err = s.GetInstance(ctx, ids.DatabaseID(id)); err != nil || in.ReplicatedAt != nil {
		t.Fatalf("after turning it off: %+v %v", in, err)
	}
}

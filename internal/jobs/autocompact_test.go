package jobs_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/store"
)

const mib = 1 << 20

// asleep makes an active database whose instance is stopped, held by an agent and of a size.
func (e *env) asleep(name string, size int64) store.Database {
	e.t.Helper()
	d := e.activeAt(name, "0.5.0", store.RunStopped)
	must(e.t, e.st.ClaimInstance(ctx, d.ID, "a"))
	must(e.t, e.st.ReportInstance(ctx, d.ID, "a", store.InstanceReport{Phase: store.PhaseStopped, ObservedGeneration: 1, Measure: &store.Measure{StoreBytes: size}}, e.clk.Now()))

	return d
}

// openWindow lets the organization's maintenance window be open now (Thursday 00:00 UTC), with
// automatic compaction on or off.
func (e *env) openWindow(auto bool) {
	e.t.Helper()
	must(e.t, e.st.SetMaintenanceWindow(ctx, store.MaintenanceWindow{OrgID: e.org.ID, Days: 1 << time.Thursday, StartMinute: 0, DurationMinutes: 60, AutoCompact: auto, UpdatedAt: e.clk.Now()}))
}

// measured plays the agent answering the day's measurement of d with a number of reclaimed bytes.
func (e *env) measured(d store.Database, reclaimed int64) {
	e.t.Helper()
	key := "measure-" + e.clk.Now().UTC().Format("20060102")

	op, err := e.st.GetOp(ctx, store.InstanceMeasure, d.ID, key)
	if err != nil {
		e.t.Fatalf("no measurement was asked for: %v", err)
	}
	must(e.t, e.st.ReportOp(ctx, op.ID, "a", store.InstanceOpSucceeded, reclaimed, "", e.clk.Now()))
}

func TestAutoCompactMeasuresThenCompactsOnlyWhatIsWorthIt(t *testing.T) {
	e := newEnv(t)
	must(t, e.st.SetOrgPlan(ctx, e.org.ID, "pro")) // free's 100 MB of storage leaves no room for stores this big
	bloated := e.asleep("bloated", 400*mib/2)      // 200 MiB
	tidy := e.asleep("tidy", 200*mib)
	small := e.asleep("small", 100*mib)
	s := jobs.NewScheduler(e.st, e.log)
	s.Now = e.clk.Now

	// Nothing is asked of an organization that has not turned it on, nor outside its window.
	if n, err := s.AutoCompact(ctx); err != nil || n != 0 {
		t.Fatalf("no window: %d %v", n, err)
	}
	e.openWindow(false)

	s.AutoCompact(ctx)

	if _, err := e.st.GetOp(ctx, store.InstanceMeasure, bloated.ID, "measure-20260101"); err != store.ErrNotFound {
		t.Fatalf("measured without permission: %v", err)
	}
	e.openWindow(true)

	// First pass: it asks the agent to measure each; nothing is compacted yet.
	if n, err := s.AutoCompact(ctx); err != nil || n != 0 {
		t.Fatalf("first pass: %d %v", n, err)
	}

	for _, d := range []store.Database{bloated, tidy, small} {
		if _, err := e.st.GetOp(ctx, store.InstanceMeasure, d.ID, "measure-20260101"); err != nil {
			t.Fatalf("%s was not measured: %v", d.Name, err)
		}
	}
	// Asking again the same day does not ask twice.
	s.AutoCompact(ctx)

	// The agent answers: bloated would reclaim 120 of 200 MiB; tidy 10 of 200; small 40 of 100 (under 50 MiB).
	e.measured(bloated, 120*mib)
	e.measured(tidy, 10*mib)
	e.measured(small, 40*mib)

	if n, err := s.AutoCompact(ctx); err != nil || n != 1 {
		t.Fatalf("second pass: %d %v", n, err)
	}

	if ok, _ := e.st.HasActiveOperation(ctx, bloated.ID.Resource()); !ok {
		t.Fatal("the bloated database is not being compacted")
	}

	for _, d := range []store.Database{tidy, small} {
		if ok, _ := e.st.HasActiveOperation(ctx, d.ID.Resource()); ok {
			t.Fatalf("%s was compacted", d.Name)
		}
	}

	in, _ := e.st.GetInstance(ctx, tidy.ID)
	if in.DeadBytes == nil || *in.DeadBytes != 10*mib {
		t.Fatalf("what was measured is not kept: %+v", in.DeadBytes)
	}

	// The backup it will take is there, pending, of the right kind.
	backups, _, _ := e.st.ListBackups(ctx, e.org.ID, bloated.ID, store.Page{Size: 10})
	if len(backups) != 1 || backups[0].Kind != store.BackupCompact || backups[0].State != store.BackupPending {
		t.Fatalf("backups: %+v", backups)
	}

	// Measured now, so none of them is measured again for a week.
	e.clk.Add(24 * time.Hour)

	if n, _ := s.AutoCompact(ctx); n != 0 {
		t.Fatalf("a week has not passed: %d", n)
	}
}

func TestAutoCompactLeavesADatabaseThatWokeAndOneThatIsTooBig(t *testing.T) {
	e := newEnv(t)
	must(t, e.st.SetOrgPlan(ctx, e.org.ID, "pro"))
	e.openWindow(true)
	big := e.asleep("big", 300*mib)
	awake := e.asleep("awake", 200*mib)
	s := jobs.NewScheduler(e.st, e.log)
	s.Now = e.clk.Now

	s.AutoCompact(ctx)

	if _, err := e.st.GetOp(ctx, store.InstanceMeasure, big.ID, "measure-20260101"); err != store.ErrNotFound {
		t.Fatalf("a store too big to copy was measured: %v", err)
	}
	e.measured(awake, 150*mib)
	// A query woke it between the answer and the decision.
	must(t, e.st.SetInstanceRun(ctx, awake.ID, store.RunRunning, e.clk.Now()))

	if n, _ := s.AutoCompact(ctx); n != 0 {
		t.Fatalf("compacted a database that is running: %d", n)
	}
}

package jobs_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/store"
)

// activeAt makes an active database on an mq-db version, with an instance in a run state.
func (e *env) activeAt(name, version string, run store.RunState) store.Database {
	e.t.Helper()
	now := e.clk.Now()
	d := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: name, MqdbVersion: version, State: "active", Version: 1, Generation: 1, ObservedGeneration: 1, CreatedAt: now, UpdatedAt: now}
	must(e.t, e.st.CreateDatabase(ctx, d))
	must(e.t, e.st.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: e.org.ID, MqdbVersion: version, Generation: 1, DataKey: "k", Run: run, CreatedAt: now, UpdatedAt: now}))

	if run == store.RunRunning {
		must(e.t, e.st.ClaimInstance(ctx, d.ID, "a"))
		must(e.t, e.st.ReportInstance(ctx, d.ID, "a", store.InstanceReport{Phase: store.PhaseRunning, Addr: "x:1", ObservedGeneration: 1}, now))
	}

	return d
}

func (e *env) upgrader(to string) *jobs.Scheduler {
	s := jobs.NewScheduler(e.st, e.log)
	s.Now, s.UpgradeTo = e.clk.Now, to

	return s
}

func TestUpgradeMovesStoppedDatabasesAtOnceAndRunningOnesOnlyInTheWindow(t *testing.T) {
	e := newEnv(t) // 2026-01-01 is a Thursday, midnight UTC
	asleep := e.activeAt("asleep", "0.5.0", store.RunStopped)
	busy := e.activeAt("busy", "0.5.0", store.RunRunning)
	current := e.activeAt("current", "0.5.1", store.RunStopped)
	newer := e.activeAt("newer", "0.6.0", store.RunStopped)
	s := e.upgrader("0.5.1")

	// Without a window only the one that is scaled to zero moves.
	if n, err := s.Upgrade(ctx); err != nil || n != 1 {
		t.Fatalf("no window: %d %v", n, err)
	}

	if got := e.db(asleep); got.MqdbVersion != "0.5.1" || got.Generation != 2 || got.Version != 2 {
		t.Fatalf("asleep: %+v", got)
	}

	for name, d := range map[string]store.Database{"busy": busy, "current": current, "newer": newer} {
		if got := e.db(d); got.Generation != d.Generation {
			t.Fatalf("%s was changed: %+v", name, got)
		}
	}

	if ok, _ := e.st.HasActiveOperation(ctx, asleep.ID.Resource()); !ok {
		t.Fatal("no operation applies the change")
	}

	// A window that is shut: still nothing for the running one.
	must(t, e.st.SetMaintenanceWindow(ctx, store.MaintenanceWindow{OrgID: e.org.ID, Days: 1 << time.Monday, StartMinute: 120, DurationMinutes: 60, UpdatedAt: e.clk.Now()}))

	if n, _ := s.Upgrade(ctx); n != 0 || e.db(busy).MqdbVersion != "0.5.0" {
		t.Fatalf("outside the window: %d, %s", n, e.db(busy).MqdbVersion)
	}

	// Open it (Thursday 2026-01-01 00:00-01:00).
	must(t, e.st.SetMaintenanceWindow(ctx, store.MaintenanceWindow{OrgID: e.org.ID, Days: 1 << time.Thursday, StartMinute: 0, DurationMinutes: 60, UpdatedAt: e.clk.Now()}))

	if n, err := s.Upgrade(ctx); err != nil || n != 1 {
		t.Fatalf("in the window: %d %v", n, err)
	}

	if got := e.db(busy); got.MqdbVersion != "0.5.1" || got.Generation != 2 {
		t.Fatalf("busy: %+v", got)
	}
	// Done: nothing left to do, and nothing done twice.
	if n, _ := s.Upgrade(ctx); n != 0 {
		t.Fatalf("again: %d", n)
	}

	evs, _ := e.st.ListAudit(ctx, 0, 10)
	upgrades := 0

	for _, ev := range evs {
		if ev.Action == store.AuditDatabaseUpgrade {
			upgrades++
		}
	}

	if upgrades != 2 {
		t.Fatalf("audit = %+v", evs)
	}
}

func TestUpgradeRestartsFewRunningDatabasesAtATimeAndLeavesBranchesAlone(t *testing.T) {
	e := newEnv(t)
	must(t, e.st.SetMaintenanceWindow(ctx, store.MaintenanceWindow{OrgID: e.org.ID, Days: 1 << time.Thursday, StartMinute: 0, DurationMinutes: 60, UpdatedAt: e.clk.Now()}))

	for i := 0; i < 5; i++ {
		e.activeAt("db"+string(rune('a'+i)), "0.5.0", store.RunRunning)
	}
	src := e.activeAt("src", "0.5.1", store.RunStopped)
	br, _, _ := e.branch(src, "preview", time.Hour)
	br.MqdbVersion = "0.5.0"
	s := e.upgrader("0.5.1")

	if n, _ := s.Upgrade(ctx); n != 3 {
		t.Fatalf("first pass: %d", n)
	}

	if n, _ := s.Upgrade(ctx); n != 2 { // operations are still pending, but they are other databases'
		t.Fatalf("second pass: %d", n)
	}

	if n, _ := s.Upgrade(ctx); n != 0 {
		t.Fatalf("third pass: %d", n)
	}
}

func TestUpgradeDoesNothingWithoutATarget(t *testing.T) {
	e := newEnv(t)
	d := e.activeAt("asleep", "0.5.0", store.RunStopped)

	if n, err := e.upgrader("").Upgrade(ctx); n != 0 || err != nil || e.db(d).Generation != 1 {
		t.Fatalf("%d %v", n, err)
	}
}

// A new mq-db may migrate a store as it opens it, which would break a branch that shares its
// pages: a database with such branches, and the branches, stay on their version.
func TestUpgradeLeavesADatabaseWithCopyOnWriteBranchesAlone(t *testing.T) {
	e := newEnv(t)
	base := e.activeAt("base", "0.5.0", store.RunStopped)
	branch := e.activeAt("branch", "0.5.0", store.RunStopped)
	other := e.activeAt("other", "0.5.0", store.RunStopped)
	must(t, e.st.SetInstanceCow(ctx, branch.ID, base.ID))

	if n, err := e.upgrader("0.5.1").Upgrade(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}

	for name, d := range map[string]store.Database{"base": base, "branch": branch} {
		if got := e.db(d); got.MqdbVersion != "0.5.0" {
			t.Fatalf("%s was upgraded: %+v", name, got)
		}
	}

	if got := e.db(other); got.MqdbVersion != "0.5.1" {
		t.Fatalf("other: %+v", got)
	}
}

package agentprov_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/provision/agentprov"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore"
)

var ctx = context.Background()

func setup(t *testing.T) (*agentprov.Provisioner, store.Store) {
	t.Helper()

	st, err := store.Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := agentprov.New(provision.Deps{Store: st, Seal: func(s string) (string, error) { return "sealed:" + s, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	p.ReadyTimeout, p.Poll = 300*time.Millisecond, 10*time.Millisecond

	return p, st
}

func spec(gen int64) provision.Spec {
	return provision.Spec{ID: ids.NewDatabaseID(), OrgID: ids.NewOrgID(), MqdbVersion: "0.4.2", Generation: gen}
}

func report(t *testing.T, st store.Store, id, phase string, gen int64, msg string) {
	t.Helper()

	_ = st.ClaimInstance(ctx, ids.DatabaseID(id), "a1")
	if err := st.ReportInstance(ctx, ids.DatabaseID(id), "a1", store.InstanceReport{Phase: store.InstancePhase(phase), ObservedGeneration: gen, Addr: "127.0.0.1:1", Message: msg}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureCreatesOnceAndKeepsTheKey(t *testing.T) {
	p, st := setup(t)

	s := spec(1)
	if err := p.Ensure(ctx, s); err != nil {
		t.Fatal(err)
	}

	first, _ := st.GetInstance(ctx, ids.DatabaseID(s.ID))
	if !strings.HasPrefix(first.DataKey, "sealed:") || len(first.DataKey) < 40 || first.Run != "running" {
		t.Fatalf("%+v", first)
	}

	s.Generation = 2
	if err := p.Ensure(ctx, s); err != nil {
		t.Fatal(err)
	}

	second, _ := st.GetInstance(ctx, ids.DatabaseID(s.ID))
	if second.DataKey != first.DataKey || second.Generation != 2 {
		t.Fatalf("key rotated or generation not updated: %+v", second)
	}
}

func TestReadyWaitsForTheAgentAndExplainsWhyNot(t *testing.T) {
	p, st := setup(t)
	s := spec(2)
	_ = p.Ensure(ctx, s)

	if _, err := p.Ready(ctx, ids.DatabaseID(s.ID), 2); err == nil || !strings.Contains(err.Error(), "no agent has picked up") {
		t.Fatalf("no agent: %v", err)
	}
	report(t, st, string(s.ID), "running", 1, "")

	if _, err := p.Ready(ctx, ids.DatabaseID(s.ID), 2); err == nil || !strings.Contains(err.Error(), "has not applied generation 2") {
		t.Fatalf("stale generation: %v", err)
	}
	report(t, st, string(s.ID), "failed", 2, "port in use")

	if _, err := p.Ready(ctx, ids.DatabaseID(s.ID), 2); err == nil || !strings.Contains(err.Error(), "port in use") {
		t.Fatalf("failed: %v", err)
	}

	go func() { time.Sleep(60 * time.Millisecond); report(t, st, string(s.ID), "running", 2, "") }()

	if gen, err := p.Ready(ctx, ids.DatabaseID(s.ID), 2); err != nil || gen != 2 {
		t.Fatalf("running: %d %v", gen, err)
	}
}

func TestAScaledToZeroDatabaseIsReadyButOneThatShouldRunIsNot(t *testing.T) {
	p, st := setup(t)
	s := spec(1)
	_ = p.Ensure(ctx, s)
	report(t, st, string(s.ID), "stopped", 1, "")

	if _, err := p.Ready(ctx, ids.DatabaseID(s.ID), 1); err == nil {
		t.Fatal("stopped while it should be running counts as ready")
	}

	_ = st.SetInstanceRun(ctx, ids.DatabaseID(s.ID), "stopped", time.Now())
	if gen, err := p.Ready(ctx, ids.DatabaseID(s.ID), 1); err != nil || gen != 1 {
		t.Fatalf("idle: %d %v", gen, err)
	}
}

func TestDestroy(t *testing.T) {
	p, st := setup(t)
	if err := p.Destroy(ctx, ids.NewDatabaseID()); err != nil {
		t.Fatalf("destroying nothing: %v", err)
	}
	// Never picked up by an agent: nothing to clean on a host.
	a := spec(1)

	_ = p.Ensure(ctx, a)
	if err := p.Destroy(ctx, ids.DatabaseID(a.ID)); err != nil {
		t.Fatal(err)
	}

	if _, err := st.GetInstance(ctx, ids.DatabaseID(a.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("row left: %v", err)
	}
	// Running on an agent: wait for its confirmation, and say so if it does not come.
	b := spec(1)
	_ = p.Ensure(ctx, b)
	report(t, st, string(b.ID), "running", 1, "")

	if err := p.Destroy(ctx, ids.DatabaseID(b.ID)); err == nil || !strings.Contains(err.Error(), "has not removed") {
		t.Fatalf("no confirmation: %v", err)
	}

	if in, _ := st.GetInstance(ctx, ids.DatabaseID(b.ID)); in.Run != "absent" {
		t.Fatalf("not marked absent: %s", in.Run)
	}

	go func() { time.Sleep(60 * time.Millisecond); report(t, st, string(b.ID), "absent", 1, "") }()

	if err := p.Destroy(ctx, ids.DatabaseID(b.ID)); err != nil {
		t.Fatal(err)
	}

	if _, err := st.GetInstance(ctx, ids.DatabaseID(b.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("row left: %v", err)
	}
}

func TestADeletedInstanceCannotBeRecreated(t *testing.T) {
	p, st := setup(t)
	s := spec(1)
	_ = p.Ensure(ctx, s)
	report(t, st, string(s.ID), "running", 1, "")

	_ = st.SetInstanceRun(ctx, ids.DatabaseID(s.ID), "absent", time.Now())
	if err := p.Ensure(ctx, s); !errors.Is(err, provision.ErrPermanent) {
		t.Fatalf("recreate: %v", err)
	}
}

// agentAnswers plays the agent: when the op appears it reports the result.
func agentAnswers(t *testing.T, st store.Store, kind store.InstanceOpKind, db, backup string, state store.InstanceOpState, bytes int64, msg string) {
	t.Helper()

	go func() {
		for i := 0; i < 500; i++ {
			if op, err := st.GetOp(ctx, kind, ids.DatabaseID(db), backup); err == nil {
				if op.State == "pending" {
					_ = st.ReportOp(ctx, op.ID, op.AgentID, state, bytes, msg, time.Now())
					return
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

func running(t *testing.T, p *agentprov.Provisioner, st store.Store) provision.Spec {
	t.Helper()

	s := spec(1)
	if err := p.Ensure(ctx, s); err != nil {
		t.Fatal(err)
	}
	report(t, st, string(s.ID), "running", 1, "")

	return s
}

func TestABackupIsAskedOfTheAgentThatRunsTheDatabase(t *testing.T) {
	p, st := setup(t)
	s := running(t, p, st)
	b := ids.New()
	agentAnswers(t, st, "backup", string(s.ID), b, "succeeded", 4096, "")

	n, err := p.Backup(ctx, ids.DatabaseID(s.ID), b)
	if err != nil || n != 4096 {
		t.Fatalf("%d %v", n, err)
	}

	op, _ := st.GetOp(ctx, "backup", ids.DatabaseID(s.ID), b)
	if op.AgentID != "a1" || op.MqdbVersion != "0.4.2" {
		t.Fatalf("asked of the wrong agent or version: %+v", op)
	}
	// Doing it again (the job was retried) does not ask a second time.
	if n, err := p.Backup(ctx, ids.DatabaseID(s.ID), b); err != nil || n != 4096 {
		t.Fatalf("again: %d %v", n, err)
	}
}

func TestBackupErrorsSayWhetherRetryingCanHelp(t *testing.T) {
	p, st := setup(t)
	if _, err := p.Backup(ctx, ids.NewDatabaseID(), ids.New()); !errors.Is(err, provision.ErrPermanent) {
		t.Fatalf("no instance: %v", err)
	}
	unclaimed := spec(1)

	_ = p.Ensure(ctx, unclaimed)
	if _, err := p.Backup(ctx, ids.DatabaseID(unclaimed.ID), ids.New()); err == nil || errors.Is(err, provision.ErrPermanent) {
		t.Fatalf("not yet picked up by an agent is worth retrying: %v", err)
	}

	s := running(t, p, st)
	b := ids.New()
	agentAnswers(t, st, "backup", string(s.ID), b, "rejected", 0, "this host has no store for the database")

	if _, err := p.Backup(ctx, ids.DatabaseID(s.ID), b); !errors.Is(err, provision.ErrPermanent) || !strings.Contains(err.Error(), "no store") {
		t.Fatalf("rejected: %v", err)
	}

	b2 := ids.New()
	agentAnswers(t, st, "backup", string(s.ID), b2, "failed", 0, "disk full")

	if _, err := p.Backup(ctx, ids.DatabaseID(s.ID), b2); err == nil || errors.Is(err, provision.ErrPermanent) || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("failed: %v", err)
	}
	// The retry asks again, and this time it works.
	agentAnswers(t, st, "backup", string(s.ID), b2, "succeeded", 10, "")

	if n, err := p.Backup(ctx, ids.DatabaseID(s.ID), b2); err != nil || n != 10 {
		t.Fatalf("retry: %d %v", n, err)
	}

	// An agent that never answers is a timeout, not a verdict.
	p.OpTimeout = 50 * time.Millisecond
	if _, err := p.Backup(ctx, ids.DatabaseID(s.ID), ids.New()); err == nil || errors.Is(err, provision.ErrPermanent) || !strings.Contains(err.Error(), "has not finished") {
		t.Fatalf("timeout: %v", err)
	}
}

func TestARestoreRunsOnTheAgentThatHoldsTheBackupAndTheNewInstanceStaysThere(t *testing.T) {
	p, st := setup(t)
	src := running(t, p, st)
	b := ids.New()
	agentAnswers(t, st, "backup", string(src.ID), b, "succeeded", 1, "")

	if _, err := p.Backup(ctx, ids.DatabaseID(src.ID), b); err != nil {
		t.Fatal(err)
	}

	dst := spec(1)
	agentAnswers(t, st, "restore", string(dst.ID), b, "succeeded", 1, "")

	if err := p.Restore(ctx, dst, src.ID, b, ""); err != nil {
		t.Fatal(err)
	}
	op, _ := st.GetOp(ctx, "restore", ids.DatabaseID(dst.ID), b)

	in, err := st.GetInstance(ctx, ids.DatabaseID(dst.ID))
	if err != nil || op.AgentID != "a1" || op.SourceDatabaseID != ids.DatabaseID(src.ID) || in.AgentID != "a1" || in.Run != "running" {
		t.Fatalf("op %+v instance %+v %v", op, in, err)
	}

	// A point in time is passed to the agent as it was given.
	timed := spec(1)
	agentAnswers(t, st, "restore", string(timed.ID), b, "succeeded", 1, "")

	if err := p.Restore(ctx, timed, src.ID, b, "2026-12-06T09:05:03.250Z"); err != nil {
		t.Fatal(err)
	}

	if op, _ := st.GetOp(ctx, "restore", ids.DatabaseID(timed.ID), b); op.ToTime != "2026-12-06T09:05:03.250Z" {
		t.Fatalf("%+v", op)
	}

	// Nothing to restore from: never retried.
	for name, f := range map[string]func() error{
		"unknown backup": func() error { return p.Restore(ctx, spec(1), src.ID, ids.New(), "") },
		"unknown source": func() error { return p.Restore(ctx, spec(1), ids.NewDatabaseID(), b, "") },
	} {
		if err := f(); !errors.Is(err, provision.ErrPermanent) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A backup that did not finish is not one to restore from.
	bad := ids.New()
	agentAnswers(t, st, "backup", string(src.ID), bad, "failed", 0, "disk full")

	_, _ = p.Backup(ctx, ids.DatabaseID(src.ID), bad)
	if err := p.Restore(ctx, spec(1), src.ID, bad, ""); !errors.Is(err, provision.ErrPermanent) {
		t.Fatalf("unfinished backup: %v", err)
	}
	// An agent that cannot restore it (the files are gone) ends the restore for good, and no
	// instance is left behind.
	lost := spec(1)
	agentAnswers(t, st, "restore", string(lost.ID), b, "rejected", 0, "this host has no such backup")

	if err := p.Restore(ctx, lost, src.ID, b, ""); !errors.Is(err, provision.ErrPermanent) {
		t.Fatalf("lost: %v", err)
	}

	if _, err := st.GetInstance(ctx, ids.DatabaseID(lost.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an instance was created for a failed restore: %v", err)
	}
}

func TestDeletingABackupAsksTheHostAndForgetsIt(t *testing.T) {
	p, st := setup(t)
	if err := p.DeleteBackup(ctx, ids.NewDatabaseID(), ids.New()); err != nil {
		t.Fatalf("unknown backup: %v", err)
	}
	s := running(t, p, st)
	b := ids.New()
	agentAnswers(t, st, "backup", string(s.ID), b, "succeeded", 1, "")
	_, _ = p.Backup(ctx, ids.DatabaseID(s.ID), b)
	agentAnswers(t, st, "delete_backup", string(s.ID), b, "succeeded", 0, "")

	if err := p.DeleteBackup(ctx, ids.DatabaseID(s.ID), b); err != nil {
		t.Fatal(err)
	}

	if err := p.Restore(ctx, spec(1), s.ID, b, ""); !errors.Is(err, provision.ErrPermanent) {
		t.Fatalf("a deleted backup can still be restored: %v", err)
	}
}

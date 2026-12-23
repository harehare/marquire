// Package agentprov provisions databases by writing the desired state of an mq-db instance to
// the control plane's store, where agents pick it up (internal/agentapi), and by waiting for the
// agent's report. Nothing here reaches out to a host: agents pull.
package agentprov

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
)

func init() {
	provision.Register("agent", func(_ string, d provision.Deps) (provision.Provisioner, error) {
		if d.Store == nil || d.Seal == nil {
			return nil, errors.New("agent provisioner needs the control plane store")
		}

		return New(d), nil
	})
}

type Provisioner struct {
	Store store.Store
	Seal  func(string) (string, error)
	Log   *slog.Logger
	Now   func() time.Time
	// ReadyTimeout bounds how long Ready and Destroy wait for an agent. The job executor
	// retries after that, so it only needs to cover a normal start or stop.
	ReadyTimeout time.Duration
	// OpTimeout bounds how long Backup, Restore and DeleteBackup wait for an agent.
	OpTimeout time.Duration
	// Poll is the shortest time between two reads while waiting for an agent.
	Poll time.Duration
}

func New(d provision.Deps) *Provisioner {
	log := d.Log
	if log == nil {
		log = slog.Default()
	}

	return &Provisioner{Store: d.Store, Seal: d.Seal, Log: log, Now: time.Now, ReadyTimeout: 20 * time.Second, OpTimeout: 5 * time.Minute, Poll: 100 * time.Millisecond}
}

func newKey() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}

	return hex.EncodeToString(b)
}

// Ensure records the desired instance. The first call also creates the instance's API key; later
// calls change only the spec.
func (p *Provisioner) Ensure(ctx context.Context, s provision.Spec) error {
	sealed, err := p.Seal(newKey())
	if err != nil {
		return err
	}
	now := p.Now()

	err = p.Store.PutInstance(ctx, store.Instance{DatabaseID: s.ID, OrgID: s.OrgID, MqdbVersion: s.MqdbVersion, Config: s.Config,
		Generation: s.Generation, DataKey: sealed, Run: store.RunRunning, Traceparent: telemetry.Traceparent(ctx), CreatedAt: now, UpdatedAt: now})
	if errors.Is(err, store.ErrConflict) {
		return fmt.Errorf("instance %s was deleted and cannot be recreated: %w", s.ID, provision.ErrPermanent)
	}

	return err
}

// Ready waits for the agent to report the spec applied and the instance serving (or stopped on
// purpose, which is how an idle database looks).
func (p *Provisioner) Ready(ctx context.Context, id ids.DatabaseID, generation int64) (int64, error) {
	var last store.Instance

	err := p.wait(ctx, func() (bool, error) {
		in, err := p.Store.GetInstance(ctx, id)
		if err != nil {
			return false, err
		}
		last = in
		serving := in.Phase == store.PhaseRunning || (in.Phase == store.PhaseStopped && in.Run == store.RunStopped)

		return serving && in.ObservedGeneration >= generation, nil
	})
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errTimeout):
			return 0, p.notReady(last, generation)
		default:
			return 0, err
		}
	}

	return last.ObservedGeneration, nil
}

func (p *Provisioner) notReady(in store.Instance, generation int64) error {
	switch {
	case in.AgentID == "":
		return errors.New("no agent has picked up the instance yet")
	case in.Phase == store.PhaseFailed:
		return fmt.Errorf("agent %s reports a failure: %s", in.AgentID, in.Message)
	}

	return fmt.Errorf("agent %s has not applied generation %d (phase %q, generation %d)", in.AgentID, generation, in.Phase, in.ObservedGeneration)
}

// Destroy asks the agent to remove the instance and waits until it has.
func (p *Provisioner) Destroy(ctx context.Context, id ids.DatabaseID) error {
	err := p.Store.SetInstanceRun(ctx, id, store.RunAbsent, p.Now())
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}

	if err != nil {
		return err
	}
	var last store.Instance

	err = p.wait(ctx, func() (bool, error) {
		in, err := p.Store.GetInstance(ctx, id)
		if err != nil {
			return false, err
		}
		last = in
		// Nobody ever ran it, so there is nothing to clean up on a host.
		return in.Phase == store.PhaseAbsent || in.AgentID == "", nil
	})
	if errors.Is(err, errTimeout) {
		return fmt.Errorf("agent %s has not removed the instance yet (phase %q)", last.AgentID, last.Phase)
	}

	if err != nil {
		return err
	}

	return p.Store.DeleteInstance(ctx, id)
}

var errTimeout = errors.New("timed out")

// wait checks cond, again after each change, until it holds, ReadyTimeout passes or ctx ends.
func (p *Provisioner) wait(ctx context.Context, cond func() (bool, error)) error {
	return p.waitFor(ctx, p.ReadyTimeout, cond)
}

func (p *Provisioner) waitFor(ctx context.Context, timeout time.Duration, cond func() (bool, error)) error {
	waiting, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		changed := store.Changed(p.Store)
		if ok, err := cond(); err != nil || ok {
			return err
		}

		if store.WaitChange(waiting, changed, p.Poll, time.Second) != nil {
			if err := ctx.Err(); err != nil {
				return err
			}

			return errTimeout
		}
	}
}

// runOp asks the agent that holds the data to do op and waits for its answer. The op is keyed by
// (kind, database, backup), so a retry after a crash or a timeout finds the same op: still
// pending, or already finished.
func (p *Provisioner) runOp(ctx context.Context, op store.InstanceOp) (store.InstanceOp, error) {
	op.ID, op.CreatedAt = ids.New(), p.Now()

	got, err := p.Store.PutOp(ctx, op)
	if err != nil {
		return got, err
	}

	err = p.waitFor(ctx, p.OpTimeout, func() (bool, error) {
		got, err = p.Store.GetOp(ctx, op.Kind, op.DatabaseID, op.BackupID)
		return err == nil && got.State != store.InstanceOpPending, err
	})
	if errors.Is(err, errTimeout) {
		return got, fmt.Errorf("agent %s has not finished the %s yet", got.AgentID, op.Kind)
	}

	if err != nil {
		return got, err
	}

	switch got.State {
	case store.InstanceOpRejected:
		return got, fmt.Errorf("agent %s cannot do the %s: %s: %w", got.AgentID, op.Kind, got.Message, provision.ErrPermanent)
	case store.InstanceOpFailed:
		return got, fmt.Errorf("agent %s failed the %s: %s", got.AgentID, op.Kind, got.Message)
	}

	return got, nil
}

func (p *Provisioner) Backup(ctx context.Context, dbID ids.DatabaseID, backupID string) (int64, error) {
	in, err := p.Store.GetInstance(ctx, dbID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return 0, fmt.Errorf("database %s has no instance: %w", dbID, provision.ErrPermanent)
	case err != nil:
		return 0, err
	case in.AgentID == "":
		return 0, errors.New("no agent has picked up the instance yet") // may happen soon: retry
	}
	op, err := p.runOp(ctx, store.InstanceOp{Kind: store.InstanceBackup, AgentID: in.AgentID, DatabaseID: dbID, BackupID: backupID, MqdbVersion: in.MqdbVersion})

	return op.Bytes, err
}

// holdCompact is the Instance.Hold of a database being compacted.
const holdCompact = "compact"

// Compact holds the instance stopped, waits for the agent to say it has stopped, and asks it to
// compact the store, then takes the new base backup. A failure leaves the hold in place (a retry
// continues; Release lifts it).
func (p *Provisioner) Compact(ctx context.Context, dbID ids.DatabaseID, backupID string) (int64, string, error) {
	return p.rewrite(ctx, dbID, backupID, store.InstanceCompact)
}

// Detach makes a copy-on-write branch standalone the same way: held stopped, its store rewritten
// by the agent, then a base backup. Once the agent has done it the branch no longer reads its
// source's pages, so the control plane forgets that it does.
func (p *Provisioner) Detach(ctx context.Context, dbID ids.DatabaseID, backupID string) (int64, string, error) {
	return p.rewrite(ctx, dbID, backupID, store.InstanceDetach)
}

// rewrite is what Compact and Detach share: the store is rewritten while nothing runs, which
// starts a new log, so a base backup of the result follows.
func (p *Provisioner) rewrite(ctx context.Context, dbID ids.DatabaseID, backupID string, kind store.InstanceOpKind) (int64, string, error) {
	in, err := p.Store.GetInstance(ctx, dbID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return 0, "", fmt.Errorf("database %s has no instance: %w", dbID, provision.ErrPermanent)
	case err != nil:
		return 0, "", err
	case in.AgentID == "":
		return 0, "", errors.New("no agent has picked up the instance yet")
	}

	// Branches made since the request read this store's pages, which a compaction replaces. (Once
	// held, none are made: a branch is not shared from a held database.)
	if in.Hold == "" {
		if kind == store.InstanceCompact && in.CowOf != "" {
			return 0, "", fmt.Errorf("database %s is a copy-on-write branch; detach it instead: %w", dbID, provision.ErrPermanent)
		}

		if kind == store.InstanceDetach && in.CowOf == "" {
			return 0, "", fmt.Errorf("database %s is not a copy-on-write branch: %w", dbID, provision.ErrPermanent)
		}

		if n, err := p.Store.CountCowBranches(ctx, dbID); err != nil {
			return 0, "", err
		} else if n > 0 {
			return 0, "", fmt.Errorf("database %s has %d branches that read its pages: %w", dbID, n, provision.ErrPermanent)
		}
	}

	switch err := p.Store.HoldInstance(ctx, dbID, holdCompact, p.Now()); {
	case errors.Is(err, store.ErrHeld):
		return 0, "", fmt.Errorf("database %s is held for another reason: %w", dbID, provision.ErrPermanent)
	case errors.Is(err, store.ErrConflict):
		return 0, "", fmt.Errorf("database %s is being removed: %w", dbID, provision.ErrPermanent)
	case err != nil:
		return 0, "", err
	}

	if err := p.wait(ctx, func() (bool, error) {
		cur, err := p.Store.GetInstance(ctx, dbID)
		return err == nil && cur.Phase == store.PhaseStopped && cur.Run == store.RunStopped, err
	}); err != nil {
		return 0, "", fmt.Errorf("the database has not stopped: %w", err)
	}

	op, err := p.runOp(ctx, store.InstanceOp{Kind: kind, AgentID: in.AgentID, DatabaseID: dbID, BackupID: backupID, MqdbVersion: in.MqdbVersion})
	if err != nil {
		return 0, "", err
	}

	if kind == store.InstanceDetach {
		if err := p.Store.SetInstanceCow(ctx, dbID, ""); err != nil {
			return 0, "", err
		}
	}
	// The new base is an ordinary backup, so restoring from it works like any other.
	n, err := p.Backup(ctx, dbID, backupID)

	return n, op.Message, err
}

// holdMerge is the Instance.Hold of a branch and its source while one is published on the other,
// and of a branch being reset.
const holdMerge = "merge"

// holdStopped holds an instance stopped and waits for its agent to say it has stopped.
func (p *Provisioner) holdStopped(ctx context.Context, id ids.DatabaseID, why string) error {
	switch err := p.Store.HoldInstance(ctx, id, why, p.Now()); {
	case errors.Is(err, store.ErrHeld):
		return fmt.Errorf("database %s is held for another reason (a compaction, say): %w", id, provision.ErrPermanent)
	case errors.Is(err, store.ErrConflict):
		return fmt.Errorf("database %s is being removed: %w", id, provision.ErrPermanent)
	case err != nil:
		return err
	}

	if err := p.wait(ctx, func() (bool, error) {
		cur, err := p.Store.GetInstance(ctx, id)
		return err == nil && cur.Phase == store.PhaseStopped && cur.Run == store.RunStopped, err
	}); err != nil {
		return fmt.Errorf("database %s has not stopped: %w", id, err)
	}

	return nil
}

// cowBranch is the instance of a copy-on-write branch, which is on the host that holds its source.
func (p *Provisioner) cowBranch(ctx context.Context, id ids.DatabaseID) (store.Instance, error) {
	in, err := p.Store.GetInstance(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return in, fmt.Errorf("database %s has no instance: %w", id, provision.ErrPermanent)
	case err != nil:
		return in, err
	case in.AgentID == "":
		return in, errors.New("no agent has picked up the instance yet")
	case in.CowOf == "":
		return in, fmt.Errorf("database %s is not a branch that shares pages with its source, which is the only kind that can be merged or reset: %w", id, provision.ErrPermanent)
	}

	return in, nil
}

// MergeBranch holds the branch and its source stopped (mq-db takes the source's lock, and a
// served branch cannot be merged), has the agent publish the branch on it, and leaves both held:
// Release lifts the holds. A conflict is the agent rejecting the op, with the paths in its message.
func (p *Provisioner) MergeBranch(ctx context.Context, branchID ids.DatabaseID, key string) (string, error) {
	return p.onBase(ctx, store.InstanceMerge, branchID, key)
}

// onBase runs an op that writes the branch's source, with it and the branch held stopped.
func (p *Provisioner) onBase(ctx context.Context, kind store.InstanceOpKind, branchID ids.DatabaseID, key string) (string, error) {
	in, err := p.cowBranch(ctx, branchID)
	if err != nil {
		return "", err
	}

	for _, id := range []ids.DatabaseID{in.CowOf, branchID} {
		if err := p.holdStopped(ctx, id, holdMerge); err != nil {
			return "", err
		}
	}

	op, err := p.runOp(ctx, store.InstanceOp{Kind: kind, AgentID: in.AgentID, DatabaseID: branchID, SourceDatabaseID: in.CowOf, BackupID: key, MqdbVersion: in.MqdbVersion})

	return op.Message, err
}

// RevertMerge holds both as a merge does, and has the agent undo the newest one.
func (p *Provisioner) RevertMerge(ctx context.Context, branchID ids.DatabaseID, key string) (string, error) {
	return p.onBase(ctx, store.InstanceRevert, branchID, key)
}

// ResetBranch holds the branch stopped and has the agent discard its commits. Its source may
// keep running: mq-db reads it, and does not change it.
func (p *Provisioner) ResetBranch(ctx context.Context, branchID ids.DatabaseID, key string, toFork bool) error {
	in, err := p.cowBranch(ctx, branchID)
	if err != nil {
		return err
	}

	if err := p.holdStopped(ctx, branchID, holdMerge); err != nil {
		return err
	}
	kind := store.InstanceReset
	if toFork {
		kind = store.InstanceResetFork
	}

	_, err = p.runOp(ctx, store.InstanceOp{Kind: kind, AgentID: in.AgentID, DatabaseID: branchID, SourceDatabaseID: in.CowOf, BackupID: key, MqdbVersion: in.MqdbVersion})

	return err
}

func (p *Provisioner) Release(ctx context.Context, dbID ids.DatabaseID) error {
	return p.Store.ReleaseInstance(ctx, dbID, p.Now())
}

func (p *Provisioner) Restore(ctx context.Context, s provision.Spec, srcDB ids.DatabaseID, backupID, toTime string) error {
	src, err := p.Store.GetOp(ctx, store.InstanceBackup, srcDB, backupID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("no record of backup %s of database %s: %w", backupID, srcDB, provision.ErrPermanent)
	case err != nil:
		return err
	case src.State != store.InstanceOpSucceeded:
		return fmt.Errorf("backup %s was not completed: %w", backupID, provision.ErrPermanent)
	}

	holder, err := store.BackupHolder(ctx, p.Store, src, p.Now())
	if err != nil {
		return err
	}

	if _, err := p.runOp(ctx, store.InstanceOp{Kind: store.InstanceRestore, AgentID: holder, DatabaseID: s.ID, SourceDatabaseID: srcDB, BackupID: backupID, ToTime: toTime, MqdbVersion: s.MqdbVersion}); err != nil {
		return err
	}

	if err := p.Ensure(ctx, s); err != nil {
		return err
	}
	// Another agent must not create an empty store where the restored one is not.
	if err := p.Store.ClaimInstance(ctx, s.ID, holder); err != nil {
		return fmt.Errorf("the restored database must run on agent %s, which holds its data: %w", holder, err)
	}

	return nil
}

func (p *Provisioner) Branch(ctx context.Context, s provision.Spec, srcDB ids.DatabaseID) error {
	src, err := p.Store.GetInstance(ctx, srcDB)
	if err != nil {
		return err
	}

	if src.AgentID == "" {
		return fmt.Errorf("database %s has no data on any host to branch from: %w", srcDB, provision.ErrPermanent)
	}

	if src.MoveTo != "" {
		return fmt.Errorf("database %s is being moved to another host: %w", srcDB, provision.ErrPermanent)
	}

	if src.CowOf != "" {
		return fmt.Errorf("database %s is itself a branch that shares pages: %w", srcDB, provision.ErrPermanent)
	}
	// The key of the op is the branch's id, so a retry is the same op and is idempotent.
	if _, err := p.runOp(ctx, store.InstanceOp{Kind: store.InstanceBranch, AgentID: src.AgentID, DatabaseID: s.ID, SourceDatabaseID: srcDB, BackupID: "branch", MqdbVersion: s.MqdbVersion}); err != nil {
		return err
	}

	if err := p.Ensure(ctx, s); err != nil {
		return err
	}
	// The branch reads the pages of srcDB's file: it can only run where that file is.
	if err := p.Store.ClaimInstance(ctx, s.ID, src.AgentID); err != nil {
		return fmt.Errorf("the branch must run on agent %s, which holds its base: %w", src.AgentID, err)
	}

	return p.Store.SetInstanceCow(ctx, s.ID, srcDB)
}

func (p *Provisioner) DeleteBackup(ctx context.Context, dbID ids.DatabaseID, backupID string) error {
	b, err := p.Store.GetOp(ctx, store.InstanceBackup, dbID, backupID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	holder, err := store.BackupHolder(ctx, p.Store, b, p.Now())
	if err != nil {
		return err
	}

	if _, err := p.runOp(ctx, store.InstanceOp{Kind: store.InstanceDeleteBackup, AgentID: holder, DatabaseID: dbID, BackupID: backupID, MqdbVersion: b.MqdbVersion}); err != nil {
		return err
	}

	return p.Store.DeleteBackupOps(ctx, dbID, backupID)
}

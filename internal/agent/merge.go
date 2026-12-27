//go:build unix

package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/store"
)

func failed(format string, args ...any) agentapi.OpReport {
	return agentapi.OpReport{State: store.InstanceOpFailed, Message: fmt.Sprintf(format, args...)}
}

func rejected(format string, args ...any) agentapi.OpReport {
	return agentapi.OpReport{State: store.InstanceOpRejected, Message: fmt.Sprintf(format, args...)}
}

// failure reports an engine's error: a rejection is not asked for again.
func failure(err error) agentapi.OpReport {
	if r := rejection(""); errors.As(err, &r) {
		return rejected("%s", r)
	}

	return failed("%v", err)
}

// branchOp does what only an engine with branches can.
func (a *Agent) branchOp(ctx context.Context, e engine, op agentapi.Op) agentapi.OpReport {
	b, ok := e.(brancher)
	if !ok {
		return rejected("%s has no branches", e.name())
	}

	switch op.Kind {
	case store.InstanceBranch:
		return a.branch(ctx, e, b, op)
	case store.InstanceMerge:
		return a.withBranchAndBase(e, op, func(branch, base string) (string, error) { return b.merge(ctx, branch, base) })
	case store.InstanceRevert:
		return a.withBranchAndBase(e, op, func(branch, base string) (string, error) { return b.revert(ctx, branch, base, op.BackupID) })
	}

	return a.reset(ctx, e, b, op, op.Kind == store.InstanceResetFork)
}

// withBranchAndBase runs do on the stores of a branch and its base, which the control plane holds
// stopped. What do commits goes to the base's log as any write does, so the base's backups and
// replica stay valid and are caught up by archiving as usual; archiving is paused only meanwhile.
func (a *Agent) withBranchAndBase(e engine, op agentapi.Op, do func(branch, base string) (note string, err error)) agentapi.OpReport {
	branch, base := op.DatabaseID, op.SourceDatabaseID
	branchPath, basePath := a.storePath(e, branch), a.storePath(e, base)

	if !exists(branchPath) || !exists(basePath) {
		return rejected("this host has not got the stores of both the branch and its base")
	}

	if a.cowBase(branch) != base {
		return rejected("the database is not a branch of that base")
	}

	if a.holdsProcess(branch) || a.holdsProcess(base) {
		return failed("%s is still running for the branch or its base; both have to stop first", e.name())
	}

	a.dbs.setCompacting(base, true) // nothing archives the base's log while it is written
	defer a.dbs.setCompacting(base, false)

	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	note, err := do(branchPath, basePath)
	if err != nil {
		return failure(err)
	}
	a.Log.Info("changed a base from its branch", "op", op.Kind, "database", branch, "base", base, "note", note)

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: note}
}

// reset discards the branch's commits. The base is read for it, and may be running.
func (a *Agent) reset(ctx context.Context, e engine, b brancher, op agentapi.Op, toFork bool) agentapi.OpReport {
	branch := op.DatabaseID
	branchPath := a.storePath(e, branch)

	if !exists(branchPath) {
		return rejected("this host has no store for the branch")
	}

	base := a.basePath(e, branch)
	if base == "" {
		return rejected("the database is not a branch that shares pages")
	}

	if a.holdsProcess(branch) {
		return failed("%s is still running for the branch; it has to stop first", e.name())
	}

	if !exists(base) {
		base = ""
	}

	if err := b.reset(ctx, branchPath, base, toFork); err != nil {
		return failure(err)
	}

	to := "its base's newest commit"
	if toFork {
		to = "the commit it was cut from"
	}

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: "reset to " + to}
}

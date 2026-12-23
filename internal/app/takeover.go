package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"slices"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// Takeover describes a database handed to another agent.
type Takeover struct {
	From, To string
	// CopiedAt is up to when the data is known to be off the old host: later writes are lost.
	CopiedAt time.Time
	// Branches counts the branches of the database that a takeover expired: they read their pages
	// from the old host's file, which the new one does not have.
	Branches int
}

// TakeOver hands a replicated database to another agent, which rebuilds it from the copy.
// It is an operator's decision: a host that is only out of touch may still be
// serving. to is chosen if empty. force takes over from an agent that is still in touch.
func TakeOver(ctx context.Context, st store.Store, databaseID ids.DatabaseID, to string, force bool, now time.Time) (Takeover, error) {
	var out Takeover

	in, err := st.GetInstance(ctx, databaseID)
	if errors.Is(err, store.ErrNotFound) {
		return out, fmt.Errorf("no database with the id %s", databaseID)
	}

	if err != nil {
		return out, err
	}

	switch {
	case in.Run == store.RunAbsent:
		return out, errors.New("the database is being deleted")
	case in.AgentID == "":
		return out, errors.New("no agent holds the database yet")
	case in.ReplicatedAt == nil && (in.Config.Replicated == nil || !*in.Config.Replicated):
		return out, errors.New("the database is not replicated, so there is no copy to rebuild it from")
	case in.ReplicatedAt == nil:
		return out, errors.New("the database has not been copied off its host yet")
	}
	out.From, out.CopiedAt = in.AgentID, *in.ReplicatedAt

	agents, err := st.ListAgents(ctx)
	if err != nil {
		return out, err
	}

	if !force && !store.LostAgent(agents, in.AgentID, now) {
		return out, fmt.Errorf("agent %s is still in touch: move the database instead, or take over with --force, which loses what was written since %s", in.AgentID, out.CopiedAt.UTC().Format(time.RFC3339))
	}

	if out.To, err = pickAgent(agents, in.AgentID, to, now); err != nil {
		return out, err
	}

	if err := st.TakeOverInstance(ctx, databaseID, out.From, out.To, now); err != nil {
		return out, changedMeanwhile(err)
	}

	if out.Branches, err = st.ExpireBranchesOf(ctx, databaseID, now); err != nil {
		return out, fmt.Errorf("taken over, but its branches could not be expired: %w", err)
	}

	return out, auditOperator(ctx, st, in, store.AuditDatabaseTakeover, "from agent "+out.From+" to "+out.To, now)
}

// Move asks the agent holding a database to hand it to another: it stops, copies
// everything off, and the other rebuilds it. Nothing is lost; the database waits meanwhile. to is
// chosen if empty. Both agents need the same backup destination. The move happens after this
// returns.
func Move(ctx context.Context, st store.Store, databaseID ids.DatabaseID, to string, now time.Time) (Takeover, error) {
	var out Takeover

	in, err := st.GetInstance(ctx, databaseID)
	if errors.Is(err, store.ErrNotFound) {
		return out, fmt.Errorf("no database with the id %s", databaseID)
	}

	if err != nil {
		return out, err
	}

	switch {
	case in.Run == store.RunAbsent:
		return out, errors.New("the database is being deleted")
	case in.AgentID == "":
		return out, errors.New("no agent holds the database yet")
	case in.CowOf != "":
		return out, errors.New("the database is a branch, which must stay on its source's host")
	}
	out.From = in.AgentID

	if err := noBranches(ctx, st, databaseID); err != nil {
		return out, err
	}

	agents, err := st.ListAgents(ctx)
	if err != nil {
		return out, err
	}

	if store.LostAgent(agents, in.AgentID, now) {
		return out, fmt.Errorf("agent %s is out of touch, so it cannot hand the database over: use takeover", in.AgentID)
	}

	if out.To, err = pickAgent(agents, in.AgentID, to, now); err != nil {
		return out, err
	}

	// Asked again under the organization's lock, so no branch is asked for in between.
	err = st.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, in.OrgID); err != nil {
			return err
		}

		if err := noBranches(ctx, tx, databaseID); err != nil {
			return err
		}

		return tx.SetInstanceMove(ctx, databaseID, out.From, out.To, now)
	})
	if err != nil {
		return out, changedMeanwhile(err)
	}

	return out, auditOperator(ctx, st, in, store.AuditDatabaseMove, "from agent "+out.From+" to "+out.To, now)
}

// noBranches refuses a move of a database whose pages branches read, on the host that holds them.
func noBranches(ctx context.Context, st store.Store, databaseID ids.DatabaseID) error {
	n, err := st.CountCowBranches(ctx, databaseID)
	if err == nil && n > 0 {
		err = fmt.Errorf("the database has %d branches, which read its pages on this host: delete them or let them expire first", n)
	}

	return err
}

// CancelMove calls off a move that has not happened yet.
func CancelMove(ctx context.Context, st store.Store, databaseID ids.DatabaseID, now time.Time) error {
	in, err := st.GetInstance(ctx, databaseID)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no database with the id %s", databaseID)
	}

	if err != nil {
		return err
	}

	if in.MoveTo == "" {
		return errors.New("the database is not being moved")
	}

	if err := st.SetInstanceMove(ctx, databaseID, in.AgentID, "", now); err != nil {
		return changedMeanwhile(err)
	}

	return auditOperator(ctx, st, in, store.AuditDatabaseMove, "cancelled; stays on agent "+in.AgentID, now)
}

// pickAgent is who receives a database: the one asked for, or the one a new one would go to.
func pickAgent(agents []store.Agent, from, to string, now time.Time) (string, error) {
	if to == "" {
		if best := store.Place(agents, from, now); best != "" {
			return best, nil
		}

		return "", errors.New("no other agent is in touch and has room")
	}

	only := slices.DeleteFunc(slices.Clone(agents), func(a store.Agent) bool { return a.ID != to })
	if store.Place(only, from, now) == "" {
		return "", fmt.Errorf("agent %s cannot take it: it must be another one, in touch and with room", to)
	}

	return to, nil
}

func changedMeanwhile(err error) error {
	if errors.Is(err, store.ErrConflict) {
		return errors.New("the database changed meanwhile; try again")
	}

	return err
}

func auditOperator(ctx context.Context, st store.Store, in store.Instance, action store.AuditAction, detail string, now time.Time) error {
	_, err := st.AppendAudit(ctx, store.AuditEvent{At: now, OrgID: in.OrgID, Actor: "operator", Action: action, Target: in.DatabaseID.Resource(), Detail: detail})

	return err
}

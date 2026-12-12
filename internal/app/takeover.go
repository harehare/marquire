package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// Takeover describes a database handed to another agent.
type Takeover struct {
	From, To string
	// CopiedAt is up to when the data is known to be off the old host: later writes are lost.
	CopiedAt time.Time
}

// TakeOver hands a replicated database to another agent, which rebuilds it from the copy
// (ADR-0038). It is an operator's decision: a host that is only out of touch may still be
// serving. to is chosen if empty. force takes over from an agent that is still in touch.
func TakeOver(ctx context.Context, st store.Store, databaseID, to string, force bool, now time.Time) (Takeover, error) {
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

	return out, auditOperator(ctx, st, in, store.AuditDatabaseTakeover, "from agent "+out.From+" to "+out.To, now)
}

// Move asks the agent holding a database to hand it to another (ADR-0038): it stops, copies
// everything off, and the other rebuilds it. Nothing is lost; the database waits meanwhile. to is
// chosen if empty. Both agents need the same backup destination. The move happens after this
// returns.
func Move(ctx context.Context, st store.Store, databaseID, to string, now time.Time) (Takeover, error) {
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
	}
	out.From = in.AgentID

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

	if err := st.SetInstanceMove(ctx, databaseID, out.From, out.To, now); err != nil {
		return out, changedMeanwhile(err)
	}

	return out, auditOperator(ctx, st, in, store.AuditDatabaseMove, "from agent "+out.From+" to "+out.To, now)
}

// CancelMove calls off a move that has not happened yet.
func CancelMove(ctx context.Context, st store.Store, databaseID string, now time.Time) error {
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

// pickAgent chooses who receives a database: the one asked for, or the one with the most room.
func pickAgent(agents []store.Agent, from, to string, now time.Time) (string, error) {
	var best *store.Agent

	for i, a := range agents {
		usable := a.ID != from && !store.LostAgent(agents, a.ID, now) && (a.MaxDatabases == 0 || a.Databases < a.MaxDatabases)
		if usable && (to == "" || a.ID == to) && (best == nil || a.FreeBytes > best.FreeBytes) {
			best = &agents[i]
		}
	}

	switch {
	case best == nil && to == "":
		return "", errors.New("no other agent is in touch and has room")
	case best == nil:
		return "", fmt.Errorf("agent %s cannot take it: it must be another one, in touch and with room", to)
	}

	return best.ID, nil
}

func changedMeanwhile(err error) error {
	if errors.Is(err, store.ErrConflict) {
		return errors.New("the database changed meanwhile; try again")
	}

	return err
}

func auditOperator(ctx context.Context, st store.Store, in store.Instance, action store.AuditAction, detail string, now time.Time) error {
	_, err := st.AppendAudit(ctx, store.AuditEvent{At: now, OrgID: in.OrgID, Actor: "operator", Action: action, Target: "databases/" + in.DatabaseID, Detail: detail})

	return err
}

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
	case in.Config.Replicated == nil || !*in.Config.Replicated:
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
		return out, fmt.Errorf("agent %s is still in touch: taking over would lose what it wrote since %s (--force to do it anyway)", in.AgentID, out.CopiedAt.UTC().Format(time.RFC3339))
	}

	usable := func(a store.Agent) bool {
		return a.ID != in.AgentID && !store.LostAgent(agents, a.ID, now) && (a.MaxDatabases == 0 || a.Databases < a.MaxDatabases)
	}
	var best *store.Agent

	for i, a := range agents {
		if (to == "" || a.ID == to) && usable(a) && (best == nil || a.FreeBytes > best.FreeBytes) {
			best = &agents[i]
		}
	}

	switch {
	case best == nil && to == "":
		return out, errors.New("no other agent is in touch and has room")
	case best == nil:
		return out, fmt.Errorf("agent %s cannot take it: it must be another one, in touch and with room", to)
	}
	out.To = best.ID

	if err := st.TakeOverInstance(ctx, databaseID, out.From, out.To, now); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return out, errors.New("the database changed meanwhile; try again")
		}

		return out, err
	}

	_, err = st.AppendAudit(ctx, store.AuditEvent{At: now, OrgID: in.OrgID, Actor: "operator", Action: store.AuditDatabaseTakeover,
		Target: "databases/" + databaseID, Detail: "from agent " + out.From + " to " + out.To})

	return out, err
}

package agentapi

import (
	"context"
	"slices"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// placementGrace is how long a new database waits for the agent chosen for it before any agent
// may take it: the choice goes by what the control plane knows, and the host may know better.
const placementGrace = 30 * time.Second

// offered keeps, of the instances listed for agent, its own and the unclaimed ones it is to take.
func (s *Server) offered(ctx context.Context, agent string, rows []store.Instance) ([]store.Instance, error) {
	if !slices.ContainsFunc(rows, func(in store.Instance) bool { return in.AgentID == "" }) {
		return rows, nil
	}

	agents, err := s.Store.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	now := s.Now()

	// Every agent sees the unclaimed in the same order and places them one by one, so those
	// created together are spread, and all come to the same answer.
	return slices.DeleteFunc(rows, func(in store.Instance) bool {
		if in.AgentID != "" || now.Sub(in.CreatedAt) > placementGrace {
			return false
		}
		chosen := store.Place(agents, "", now)

		for i := range agents {
			if agents[i].ID == chosen {
				agents[i].Databases++
			}
		}

		return chosen != agent
	}), nil
}

package store

import (
	"context"
	"time"
)

// LostAgent says whether an agent has stopped polling.
func LostAgent(agents []Agent, id string, now time.Time) bool {
	for _, a := range agents {
		if a.ID == id {
			return now.Sub(a.LastSeen) > AgentLostAfter
		}
	}

	return true
}

// BackupHolder is the agent to ask about a backup: the one that took it, or, if that one is
// lost, the one that now holds the database, which can fetch the copy off the lost host.
func BackupHolder(ctx context.Context, st Store, backup InstanceOp, now time.Time) (string, error) {
	agents, err := st.ListAgents(ctx)
	if err != nil {
		return "", err
	}

	if !LostAgent(agents, backup.AgentID, now) {
		return backup.AgentID, nil
	}

	in, err := st.GetInstance(ctx, backup.DatabaseID)
	if err != nil || in.AgentID == "" || LostAgent(agents, in.AgentID, now) {
		return backup.AgentID, ignoreNotFound(err)
	}

	return in.AgentID, nil
}

func ignoreNotFound(err error) error {
	if err == ErrNotFound {
		return nil
	}

	return err
}

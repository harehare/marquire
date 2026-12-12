# Runbook: agent lost (AgentHeartbeatLost, NoAgents)

**Meaning**: an agent has not polled the control plane for 90 seconds or more. Its databases can still be queried while they run, but they cannot be started, stopped, created or deleted.

1. Check that the agent process is alive (`marquire agent`, or this process itself). If the log says `agent: cannot reach the control plane`, check the network path and `MARQUIRE_AGENT_TOKEN`.
2. Restarting is safe: at startup the agent stops any `mq-db` it left behind (it checks the pid file and that the program name matches) and then resumes its work.
3. If the host cannot be recovered, its instances cannot be moved (changing placement is not built). The data is at `<agent dir>/<database id>/store.mq-db`.

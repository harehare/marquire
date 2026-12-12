# ADR-0033: Background work is supervised

**Problem.** A panic in any goroutine ends the whole process: one bug in webhook sending would take down the gateway and every query with it.

**Decision.** Each long-running loop runs under `supervise.Supervisor`, one for one: after a panic it starts again, pausing 1 second and doubling to 30. There is no escalation limit inside the process.

- One piece of work (a job, a webhook delivery, an agent op) recovers by itself and counts the failure against that work, so a record that always panics is given up instead of being picked up for ever.
- Each mq-db instance has its own goroutine and mailbox. A restarted one converges again on the last state it was given.
- The in-process agent is also run again if it stops with an error. `Run` leaves nothing behind when it ends.
- Every panic is logged with its stack and counted (`marquire_supervisor_failures_total`, [runbook](../runbooks/panics.md)). Recovering hides crashes, so this alert is part of the decision.

**Above the process.** The supervisor cannot recover running out of memory or a fatal runtime error, and nothing inside watches it. Whatever runs the process restarts it: Compose (`restart: unless-stopped`) or systemd (`Restart=always`). Neither notices a process that hangs; monitor `/healthz` and agent heartbeats from outside.

**Trade-off.** A recovered panic can leave shared memory half changed. Locks released with `defer` are safe; a restart of the process remains the remedy if behaviour stays odd.

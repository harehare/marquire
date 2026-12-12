# Runbook: slow database creation (DatabaseCreateSlow)

**Meaning**: more than 10% of create operations took over 120 seconds or failed (the SLO is 95% within 120 seconds).

1. Failed or slow? Look at `result` in `marquire_operations_finished_total{type="create_database"}`.
2. If slow: look at the operation's `step` (`GET /v1/operations/{id}`). If it waits in `activate`, the agent has not reported the start: see [agent-lost](agent-lost.md).
3. If failed: the operation's `error` names the failed step and the reason. Check that compensation (rollback) finished. If there is `cleanup_failed`, clean up the leftover process and data on the agent's host (`<agent dir>/<database id>`). If there is `on_fail_failed`, the failure could not be recorded, so the database may still show its old state.
4. Retries are automatic (backoff with jitter, up to 5 times).

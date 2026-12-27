# Runbook: jobs stuck or failing (JobsStuck, OperationsFailing)

**Meaning**: an old operation is not finishing, or failures keep coming.

1. Look at `marquire_operations{state=...}` and the age of the oldest unfinished one.
2. Stuck in `pending`: an older operation remains on the same database and holds the queue (operations on one target run in creation order). Inspect the older one. If no worker is running, the process log has a `worker` error.
3. Stuck in `running`: the lease expires after 30 seconds and another worker takes over. If it still does not progress, it keeps dying on the same step. Filter the logs by `operation_id`.
4. Continuing failures: read `error.step` and `detail`. A permanent failure (`permanent failure`) is not retried.
5. The reconcile loop retries failed updates and deletes after 30 seconds. If a backup fails with `agent X has not finished the backup yet`, the agent is down or that host has no `mq-db` (check `state` and `message` in `instance_ops`). `rejected` means the host has no data, and retrying will not help.

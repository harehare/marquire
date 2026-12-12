# ADR-0012: Job execution (stage 3)

Decisions made while implementing ADR-0004 (the in-house queue).

## Flow
The API only writes the desired state and an operation in one transaction. Workers claim and run operations, and the reconcile loop catches anything missed.

- **Claim**: take one runnable operation. Runnable means `pending` with `next_run_at` passed, or `running` with an expired lease. PostgreSQL uses `FOR UPDATE SKIP LOCKED`; SQLite serializes with `BEGIN IMMEDIATE`.
- **One at a time per target, in creation order**: an operation cannot be claimed while an older unfinished (`pending` or `running`) operation exists on the same `target`, even one in backoff. A partial unique index also guards one `running` operation per target.
- **Leases and fencing**: every claim increments `lease_epoch`. Later writes (checkpoint, retry, completion) succeed only if `lease_epoch` still matches. If the lease lapses and another worker takes over, writes from the original worker are dropped with `ErrLeaseLost`. While running, a heartbeat (every third of the lease) extends it; if the lease is lost, the context of the step in progress is cancelled.
- **Checkpoints**: before each step the worker saves `phase`, `step_index`, `step` and `progress`. A worker that takes over reruns from that step. **Steps must be idempotent.**

## Failure handling
- Transient failures: exponential backoff with jitter (half to full, capped). When `attempt` reaches `MaxAttempts` (5), or the error wraps `ErrPermanent`, compensation starts.
- **Compensation**: from the failed step back to the first, run each step's `Undo` in reverse, record `OnFail` (for example, set the database to `failed`) and mark the operation `failed`. Compensation is retried too (up to `2 × MaxAttempts` in total). If something still cannot be removed, the error gets `cleanup_failed` and the operation is `failed`. `OnFail` is retried up to `3 × MaxAttempts` in total; after that the error gets `on_fail_failed` and the operation is `failed` anyway, so that it does not block later operations on the same target. The database or backup may then keep its old state. **An operator cleans up what is left.**
- A crash during compensation resumes from where it stopped, because `phase=compensate` and `step_index` are kept.
- A panic counts as a transient failure. An unknown operation kind fails at once (it is never looped).
- On a termination signal the running step stops, nothing is written, and the operation resumes after its lease expires.

## Reconcile loop
- Level-triggered: it looks at state, not events. For a database that is `deleting`, or `active` with `generation > observed_generation`, with no running or waiting operation and no recently failed one (cooldown), it creates `delete_database` or `update_database`.
- Failed updates and deletes are retried automatically after the cooldown. Even if an API request is lost halfway, state converges.
- `observed_generation` is **the generation actually applied**. If the user changes the spec during an apply, the new generation is not marked as applied (the gap remains and the next reconcile picks it up).

## Infrastructure layer
Hidden behind `provision.Provisioner` (Ensure, Ready, Destroy, Backup, DeleteBackup), chosen by URL (`MARQUIRE_PROVISIONER_URL`, default `fake:<data>/plane`). `Fake` represents a database as a directory and can inject failures per operation. The agent-backed implementation was added in stage 4.

## Not covered
- Cancelling a running operation (only `pending` ones can be cancelled).
- Fairness of concurrency between organizations (there are `Workers` slots overall).

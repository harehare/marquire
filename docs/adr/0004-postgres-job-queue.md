# ADR-0004: Jobs are PostgreSQL rows with SKIP LOCKED and leases (built in-house)

| Option | Pros | Cons |
| --- | --- | --- |
| In-house (PostgreSQL, `FOR UPDATE SKIP LOCKED`, leases) | Depends only on the store. Updates in the same transaction as the operation state. Small and easy to understand | Retries, timers and visibility are ours to write |
| Temporal | Resume, compensation (saga) and visibility come ready-made | Needs a separate cluster (server and database), against the "PostgreSQL only" policy. Heavy locally |
| A general queue (SQS and the like) | Scales | State splits across two places and is hard to keep consistent |

- Decision: in-house. An operation is a state machine (a `steps` array and a position) in one row.
- Leases: `lease_owner`, `lease_expires_at`. A worker extends the lease regularly. When it lapses, another worker takes over. Steps must be idempotent.
- Retries: exponential backoff with full jitter. `attempt`, `max_attempts`. Past the limit the operation is `failed` and compensation steps run.
- Serializing work on one target: one active operation per target.
- Failure isolation: claim only rows with `next_run_at <= now()`. A failed job goes to the back through backoff and does not block the queue.
- Revisit when: a workflow exceeds 10 steps or needs sub-workflows. Then reconsider Temporal.

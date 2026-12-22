# Runbook: overload (GatewayShedding)

**Meaning**: concurrent queries to one database exceeded 64 (`MaxInflightPerDB`), or across the gateway exceeded 512 (`MaxInflight`), and requests are refused with 429 `too-many-requests` (`Retry-After: 1`). An organization also has its own share (`max_concurrent_queries` and `max_requests_per_second` of its plan); the `result` label of `marquire_gateway_*` says which refused: `shed`, `org_shed` or `org_rate_limited`. The design refuses early rather than making callers wait and jam everything.

1. Which one? Look at `result=shed` and `instance_id` in the logs. If it is concentrated on one database, that user's queries are slow (in mq-db, one query reads the whole store).
2. If not concentrated (over the limit overall): there is no way to add gateways yet (it is a single process). Check CPU and memory before raising the limit.
3. Advise users to retry with exponential backoff on 429.

# Runbook: control plane store unreachable (GatewayServingFromMemory)

**Meaning**: the control plane's database (SQLite or PostgreSQL) cannot be reached. The API returns 503 `service-unavailable` (with `Retry-After`). It is **not 401**, so clients do not discard their tokens.

The gateway remembers the tokens, databases and instances it saw last, for up to 10 minutes (`StaleFor`), and keeps serving **queries to running databases only**. What does not work:
- Queries with a token or database it has not seen before (503).
- Starting a stopped (scaled-to-zero) database (a start is a write).
- Create, update, delete, backup, sign-up and login.
- Using a memory older than 10 minutes.

**Note**: a token revoked during the outage stays usable until the memory expires (at most 10 minutes). The same goes for a database deleted during the outage.

1. Fix the database side (connections, disk, failover). Restarting the control plane is not needed: it recovers by itself and jobs are retried.
2. If it will not be back within 10 minutes, tell users (a status page).
3. After recovery: confirm `marquire probe` succeeds and `marquire_operations_oldest_unfinished_age_seconds` falls.

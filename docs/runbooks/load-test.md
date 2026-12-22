# Runbook: load testing

`marquire loadtest` drives a running service with many concurrent users and reports throughput, latency percentiles and errors by status. It uses the public API only, so it measures what a client sees: the proxy, the API, the gateway and the database behind them. Run it before launch, after changing the gateway or the database host, and before a big customer arrives. Never run it against a service other people are using without telling them: it is meant to use all the capacity there is.

**Setup.** Use a staging copy with the same sizes as production, not your laptop. The test makes its own database (`loadtest-…`), seeds it, runs, and deletes it. It needs a token with `db:admin` and an organization whose plan allows the load: the free plan allows 10,000 queries a month, and the service refuses more with `403 quota-exceeded`. Move the test organization to `pro` first (`PATCH /v1/admin/orgs/{id}`, or the console's Administration page), and back afterwards. `pro` also allows 200 requests a second and 256 in flight for one organization; to find the ceiling of the service itself, raise `max_requests_per_second` and `max_concurrent_queries` for the test organization (0 removes the limit).

```sh
export MARQUIRE_LOADTEST_TOKEN=mqr_…
marquire loadtest -url https://staging.example.com -scenario query -c 32 -d 60s
```

It prints a table to stderr and one JSON line to stdout, and exits 1 when the share of failed requests is over `-max-errors` (default 1%) or the p99 is over `-max-p99`. That makes it usable as a gate in a pipeline.

| Scenario | What it does | Looks for |
| --- | --- | --- |
| `query` | Read-only SQL against one database | How many queries a second one database and the gateway give, and at what latency |
| `mixed` | Nine reads to one document write | What writes cost readers. mq-db has one writer, so reads wait behind writes |
| `login` | Sign in, then sign out | The control plane's CPU. Sign-in hashes a password on purpose (argon2id), so it is the most expensive call |

**Closed or open loop.** By default (`-rate 0`) every worker sends its next request as soon as the last is answered. That finds the most the service can do, but a slow server just lowers the rate and the latencies look fine. With `-rate N` requests are due N times a second whether or not earlier ones finished, and latency counts from when each was due: a server that cannot keep up shows it as latency. Use closed loop to find the ceiling, then open loop at 50% and 80% of it to see latency as a user would at that load.

**What an error is.** Transport failures, `5xx` and `429` count. A `429 too-many-requests` from the gateway means one database had more than 64 queries in flight (`MaxInflightPerDB`): that is the service protecting itself, and it is the sign that the offered load is past what one database should take. A `503` is not expected at any load: look at the logs (`gateway: upstream error`).

## What to expect

Measured on one Apple M4 (10 cores), everything on the same machine, mq-db 0.4.2 built in debug mode, SQLite for the control plane, 200 documents, a lookup by path. **These numbers are a baseline for noticing regressions, not a promise about any deployment.** A real deployment has a network between each part, Postgres, and TLS. Measure your own.

| Run | Result |
| --- | --- |
| `query`, 16 workers, closed loop | about 5,500 queries a second, p50 2.7 ms, p99 8 ms, no errors |
| `query`, open loop at 2,000 a second, 64 workers | held 2,000 a second, p50 0.9 ms, p99 28 ms |
| `query`, 128 workers | about 7,000 a second, p50 17 ms, p99 43 ms. About one in six is `429`: past 64 in flight on one database the gateway sheds load by design. No `503` |
| `mixed`, 16 workers | about 600 operations a second: queries p50 20 ms, p99 70 ms; writes p50 35 ms, p99 80 ms. Reads are slower than when alone because mq-db serializes writes |
| `login`, 8 workers | about 230 sign-ins a second, p50 33 ms, p99 46 ms |

Scale to zero is not covered by these: the test wakes the database before it starts the clock. To time a cold start, query a database after it has idled (`X-Marquire-Cold-Start: true` marks the answer) and note how long the first answer takes.

## Problems the first run found

- **503 under sustained load, and `can't assign requested address` in the logs.** The gateway kept only four idle connections to each database, so a burst of more than four requests opened and closed the rest, and a busy service ran out of local ports within seconds. Fixed: it now keeps as many as it allows in flight (64). Before: over three quarters of a `mixed` run failed right after a `query` run. After: no errors, and no port errors in the log.

## If a run fails

1. Read the table first. All `429`: expected past the per-database limit; lower `-c`, or spread over more databases. `503` or transport errors: read the service log for `gateway: upstream error`, and check `ulimit -n` and `net.ipv4.ip_local_port_range` on the host.
2. High latency with no errors: look at CPU, the database host's disk, and `marquire_gateway_*`. A `mixed` p99 that is much worse than `query` means writes are blocking reads: that is mq-db, not the gateway.
3. Compare with the last run. A change of more than 20% in throughput or p99 on the same hardware deserves an explanation before release.

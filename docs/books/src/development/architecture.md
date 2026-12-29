# Architecture

This is the current design of Marquire.

## 1. Layers

```
 user / CLI / SDK ── HTTPS (token) ──► control plane ─────────────────────┐
                                        │  API (OpenAPI), console          │ Store interface
                                        │  gateway (data path)             ▼
                                        │  job workers, reconcile loop   PostgreSQL | SQLite
                                        ▲
                                        │ pull (long poll), report   mTLS
                                      agent (one per host)
                                        │ starts and stops
                                        ▼
                                     mq-db serve + store file (data plane)
```

| Layer | Knows | Does not know |
| --- | --- | --- |
| Control plane | The desired state, the agents' last reports | Store contents, host processes |
| Gateway | Tokens, the routing from database to instance | How instances are run |
| Agent | The instances on its host, their real processes | Users, other hosts |
| Data plane (`mq-db serve`) | Its own store and its keys | The control plane, the agent |

All layers can live in one process (`marquire serve`) or the agent can run elsewhere (`marquire agent`). The gateway can run apart from the control plane too (`--role gateway` and `--role control`); they share the store and nothing else, and both answer agents, so either can go on without the other.

## 2. Resources

- **User** and **Organization**: the organization owns every resource and has a plan. A user belongs to it through a membership with a role (`owner`, `admin`, `member`). A **token** is bound to one (user, organization) pair, with scopes, an optional expiry and an optional list of databases. People join an organization by invitation, and passwords can be reset or changed.
- **Database**: `name`, `state` (`creating`, `active`, `deleting`, `failed`), `mqdb_version`, `config`, `generation` and `observed_generation`, size and document count. IDs are UUIDv7 and names are renamable labels.
- **Instance** (internal): the desired run state (`running`, `stopped`, `absent`) and the agent's reports for one database.
- **Operation**: a long-running action with steps, a position, attempts and a lease.
- **Backup**, **backup policy**, **maintenance window**.
- **Usage** per organization, database and UTC day.
- **Plan** (per organization): database count, backups per database, tokens, members and monthly queries.

## 3. API conventions

- Resource-oriented REST under `/v1`, specified in [api/openapi.yaml](https://github.com/harehare/marquire/blob/main/api/openapi.yaml). Handlers are generated from it.
- Long-running work returns `202` with an operation to poll at `GET /v1/operations/{id}`.
- `Idempotency-Key` is required on creating POSTs. The same key with a different request body gives 422.
- Optimistic locking with `ETag` and `If-Match`, where it applies. A mismatch gives 412.
- Paging with `page_size` and an opaque `page_token`.
- Errors are RFC 9457 `application/problem+json`, with a `trace_id`.
- Data path: `POST /v1/databases/{id}/sql`, and `PUT` or `DELETE .../documents`. They pass through the gateway to mq-db.
- MCP: `/mcp` (Streamable HTTP, no sessions) offers the data path as tools. Every tool goes through the public API with the caller's token.

## 4. Database lifecycle

- A database is `creating`, then `active`. A failed create is compensated and ends `failed`. A delete moves it to `deleting`, and when the delete job finishes the name is freed.
- Users see only that. Inside, the instance cycles `stopped`, `starting`, `ready`, `idle` and `stopping`. After `--idle-after` without queries the gateway asks for `stopped`. The next query asks for `running` and waits up to 30 seconds (a cold start, marked by `X-Marquire-Cold-Start: true`).
- `generation` is the desired spec, `observed_generation` the one actually applied. The gap is drift, and the reconcile loop closes it.
- Restore always creates a new database. It never changes the source.
- A branch is a copy-on-write database (mq-db `branch`) with `branched_from` and `expires_at`: it reads its source's pages, so it runs on the source's host, and the source is not compacted, deleted, moved or upgraded while it has one. The scheduler deletes expired branches through the ordinary delete operation. Branches do not count in `max_databases`; `max_branches` limits them.
- `config.idle_after_s` gives a database its own idle time (0: always on, limited by `max_always_on_databases`). The gateway's reaper stops what is idle by its own time and restarts always-on databases that are stopped. `POST /databases/{id}/wake` starts one ahead of a query.

## 5. Jobs

Operations are rows in the control plane's store. Workers claim them with `FOR UPDATE SKIP LOCKED` (PostgreSQL) or `BEGIN IMMEDIATE` (SQLite), hold a lease, checkpoint before each step and retry with backoff. A failure runs the compensation steps in reverse. A level-triggered reconcile loop creates operations for any database whose state has drifted.

## 6. Agents

Agents pull. They long-poll for a work list, claim instances (a new one is offered to the agent with the most free disk for each database it holds), start `mq-db serve` on a free port, and report their state, size and any requested one-off operations (backup, restore, delete). Mutual TLS plus a shared token protects the agent API; the certificate name is the agent's name, and an agent is sent the keys of the databases it has claimed, no others. An agent on another host serves mq-db over TLS, which the gateway verifies.

What is particular to mq-db (its arguments, output and files) is behind the `engine` interface in `internal/agent/engine.go`; the rest of the agent decides what to run and when. Branches are the optional `brancher`. The agent protocol, the API and the gateway still speak of mq-db only.

## 7. Security model

- Tokens are `mqr_<prefix>_<secret>`. Only a hash (HMAC-SHA-256 with the pepper) is stored, and the pepper can be rotated. Effective scopes are the token's scopes intersected with the role, checked on every request.
- What a member may do with a database is the row for them in `database_access`, or else `orgs.member_access`; it is read with the token, on every request. For a path under `/databases/{id}` the API middleware checks it before any handler runs, and narrows the caller to reading or answers `404`. The other routes check it themselves. The gateway does the same, and gives a reader mq-db's reader key, so mq-db itself refuses the writes in their SQL.
- People can sign in with GitHub or Google (authorization code flow with PKCE). The provider proves an address; MFA still applies, and an unconfirmed registration of that address is taken over, not trusted.
- Signing in makes a session: a token that records the client and address, is listed under `GET /sessions` and can be ended one by one or all at once. Log out ends it on the server.
- The console's session token is in an `HttpOnly`, `SameSite=Strict` cookie, one for each session, which ends with the browser. A tab keeps only the session's ID and sends it as `X-Marquire-Session`; `internal/browserauth` puts the matching cookie's token in `Authorization` at the edge. Without that header, or from another origin, the cookie does nothing. No answer to the console contains a session's token.
- A cookie session opens a way in that outlives it only within 10 minutes of a sign-in or `POST /sessions/confirm`, so a script that got into the page cannot come back later: API tokens, CI trusts, applications (OAuth), invitations, linked sign-in providers, setting up multi-factor authentication, and an organization's roles, single sign-on, required factors and allowed addresses.
- Passwords use argon2id. TOTP multi-factor authentication seals its secret with AES-256-GCM. Rate limits apply to logins, sign-ups and verification. Behind a reverse proxy, set `--trusted-proxies`.
- Each database has its own instance key, used only between the gateway and mq-db. The gateway picks the admin, writer or reader key from the caller's scope, so mq-db enforces permissions. Keys rotate without downtime.
- An organization can require multi-factor authentication of its members, and account owners are mailed about sign-ins from new addresses and applications they connect.
- An organization can limit its tokens to listed addresses.
- Every answer carries `nosniff` and, over https, HSTS; API answers are `no-store`. A request body has a time limit.
- Tenants are isolated by organization on every store call. Another tenant's database answers 404.
- The audit log is a hash chain that `marquire audit verify` checks.

## 8. Observability and SLOs

OpenTelemetry metrics (`/metrics`, behind a token) and traces (OTLP), redacted JSON logs, a synthetic probe, and [runbooks](../operations/runbooks/index.md) for every alert.

| SLI | Target |
| --- | --- |
| Control plane API availability (non-5xx) | 99.9% over 30 days |
| Data path availability (platform-caused failures only) | 99.5% |
| Create operation | 95% within 120 seconds |
| Cold start | p95 under 5 seconds (depends on store size) |
| Gateway overhead for a warm query | p99 under 20 ms |

## 9. Resilience

- A failing store gives 503 with `Retry-After`, never 401. The gateway keeps serving databases it saw running for up to 10 minutes.
- Per-database and global concurrency limits, and a circuit breaker per database.
- With the roles split, queries, document writes and cold starts go on while the control plane is away. Scaling to zero, key rotation, jobs, the API, the console and MCP wait for it.
- The agent retries with backoff, moves to the next address of `-cp`, and running databases keep running while the control plane is away.
- A panic ends one piece of background work, not the process: it is restarted, and a job or delivery that keeps panicking is given up.
- Backups and point-in-time restore run through the agent. Today they live on the agent host's disk.
- A database can be replicated: its host keeps a base copy and the log since at the backup destination, an operator can move it to another host with nothing lost (`marquire operator move`), and if the host is lost can rebuild it on another with `marquire operator takeover` ([runbook](../operations/runbooks/lost-host.md)).

## 10. Options we did not take

Temporal for jobs, push-based agents, Kubernetes, dedicated instances as the central model, putting the control plane in the authentication path of every query, and exposing users' PromQL directly (tenant isolation would be hard).

# Architecture

This is the current design of Marquire. The reasons behind each decision are in the [ADRs](adr/); where this page and an ADR differ, the later ADR wins.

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

All layers can live in one process (`marquire serve`) or the agent can run elsewhere (`marquire agent`). The gateway currently runs inside the control plane's process ([ADR-0014](adr/0014-gateway.md), [ADR-0017](adr/0017-resilience.md)).

## 2. Resources

- **User** and **Organization**: the organization owns every resource and has a plan. A user belongs to it through a membership with a role (`owner`, `admin`, `member`). A **token** is bound to one (user, organization) pair, with scopes, an optional expiry and an optional list of databases ([ADR-0007](adr/0007-accounts-and-tokens.md), [ADR-0010](adr/0010-identity-orgs-mfa.md), [ADR-0021](adr/0021-database-scoped-tokens.md)). People join an organization by invitation, and passwords can be reset or changed ([ADR-0023](adr/0023-password-recovery-and-invitations.md)).
- **Database**: `name`, `state` (`creating`, `active`, `deleting`, `failed`), `mqdb_version`, `config`, `generation` and `observed_generation`, size and document count. IDs are UUIDv7 and names are renamable labels ([ADR-0009](adr/0009-identifiers.md)).
- **Instance** (internal): the desired run state (`running`, `stopped`, `absent`) and the agent's reports for one database ([ADR-0013](adr/0013-agent-and-data-plane.md)).
- **Operation**: a long-running action with steps, a position, attempts and a lease ([ADR-0012](adr/0012-job-execution.md)).
- **Backup**, **backup policy**, **maintenance window** ([ADR-0016](adr/0016-backup-restore-maintenance.md)).
- **Usage** per organization, database and UTC day ([ADR-0018](adr/0018-usage-metering-and-quotas.md)).
- **Plan** (per organization): database count, backups per database, tokens, members and monthly queries.

## 3. API conventions

- Resource-oriented REST under `/v1`, specified in [api/openapi.yaml](../api/openapi.yaml). Handlers are generated from it ([ADR-0003](adr/0003-openapi-codegen.md)).
- Long-running work returns `202` with an operation to poll at `GET /v1/operations/{id}`.
- `Idempotency-Key` is required on creating POSTs. The same key with a different request body gives 422.
- Optimistic locking with `ETag` and `If-Match`, where it applies. A mismatch gives 412.
- Paging with `page_size` and an opaque `page_token`.
- Errors are RFC 9457 `application/problem+json`, with a `trace_id`.
- Data path: `POST /v1/databases/{id}/sql`, and `PUT` or `DELETE .../documents`. They pass through the gateway to mq-db.
- MCP: `/mcp` (Streamable HTTP, no sessions) offers the data path as tools. Every tool goes through the public API with the caller's token ([ADR-0026](adr/0026-mcp-server.md)).

## 4. Database lifecycle

- A database is `creating`, then `active`. A failed create is compensated and ends `failed`. A delete moves it to `deleting`, and when the delete job finishes the name is freed.
- Users see only that. Inside, the instance cycles `stopped`, `starting`, `ready`, `idle` and `stopping`. After `--idle-after` without queries the gateway asks for `stopped`. The next query asks for `running` and waits up to 30 seconds (a cold start, marked by `X-Marquire-Cold-Start: true`).
- `generation` is the desired spec, `observed_generation` the one actually applied. The gap is drift, and the reconcile loop closes it ([ADR-0012](adr/0012-job-execution.md)).
- Restore always creates a new database. It never changes the source ([ADR-0016](adr/0016-backup-restore-maintenance.md), [ADR-0019](adr/0019-agent-operations.md)).

## 5. Jobs

Operations are rows in the control plane's store. Workers claim them with `FOR UPDATE SKIP LOCKED` (PostgreSQL) or `BEGIN IMMEDIATE` (SQLite), hold a lease, checkpoint before each step and retry with backoff. A failure runs the compensation steps in reverse. A level-triggered reconcile loop creates operations for any database whose state has drifted ([ADR-0004](adr/0004-postgres-job-queue.md), [ADR-0012](adr/0012-job-execution.md)).

## 6. Agents

Agents pull. They long-poll for a work list, claim instances (a new one is offered to the agent with the most free disk for each database it holds), start `mq-db serve` on a free port, and report their state, size and any requested one-off operations (backup, restore, delete). Mutual TLS plus a shared token protects the agent API; the certificate name is the agent's name, and an agent is sent the keys of the databases it has claimed, no others. An agent on another host serves mq-db over TLS, which the gateway verifies ([ADR-0005](adr/0005-agent-pull.md), [ADR-0013](adr/0013-agent-and-data-plane.md), [ADR-0017](adr/0017-resilience.md), [ADR-0019](adr/0019-agent-operations.md)).

## 7. Security model

- Tokens are `mqr_<prefix>_<secret>`. Only a hash (HMAC-SHA-256 with the pepper) is stored, and the pepper can be rotated ([ADR-0028](adr/0028-pepper-rotation.md)). Effective scopes are the token's scopes intersected with the role, checked on every request.
- People can sign in with GitHub or Google (authorization code flow with PKCE). The provider proves an address; MFA still applies, and an unconfirmed registration of that address is taken over, not trusted ([ADR-0030](adr/0030-sign-in-with-a-provider.md)).
- Signing in makes a session: a token that records the client and address, is listed under `GET /sessions` and can be ended one by one or all at once. Log out ends it on the server ([ADR-0029](adr/0029-sessions.md)).
- Passwords use argon2id. TOTP multi-factor authentication seals its secret with AES-256-GCM. Rate limits apply to logins, sign-ups and verification ([ADR-0010](adr/0010-identity-orgs-mfa.md)). Behind a reverse proxy, set `--trusted-proxies`.
- Each database has its own instance key, used only between the gateway and mq-db. The gateway picks the admin, writer or reader key from the caller's scope, so mq-db enforces permissions. Keys rotate without downtime ([ADR-0014](adr/0014-gateway.md), [ADR-0020](adr/0020-key-rotation.md)).
- An organization can require multi-factor authentication of its members, and account owners are mailed about sign-ins from new addresses and applications they connect ([ADR-0036](adr/0036-org-mfa-and-notices.md)).
- An organization can limit its tokens to listed addresses ([ADR-0035](adr/0035-ip-allowlist.md)).
- Every answer carries `nosniff` and, over https, HSTS; API answers are `no-store`. A request body has a time limit.
- Tenants are isolated by organization on every store call. Another tenant's database answers 404.
- The audit log is a hash chain that `marquire audit verify` checks ([ADR-0015](adr/0015-observability.md)).

## 8. Observability and SLOs

OpenTelemetry metrics (`/metrics`, behind a token) and traces (OTLP), redacted JSON logs, a synthetic probe, alerts and a dashboard in [deploy/observability](../deploy/observability/), and [runbooks](runbooks/) for every alert ([ADR-0015](adr/0015-observability.md)).

| SLI | Target |
| --- | --- |
| Control plane API availability (non-5xx) | 99.9% over 30 days |
| Data path availability (platform-caused failures only) | 99.5% |
| Create operation | 95% within 120 seconds |
| Cold start | p95 under 5 seconds (depends on store size) |
| Gateway overhead for a warm query | p99 under 20 ms |

## 9. Resilience

- A failing store gives 503 with `Retry-After`, never 401. The gateway keeps serving databases it saw running for up to 10 minutes ([ADR-0017](adr/0017-resilience.md)).
- Per-database and global concurrency limits, and a circuit breaker per database.
- The agent retries with backoff and running databases keep running while the control plane is away.
- A panic ends one piece of background work, not the process: it is restarted, and a job or delivery that keeps panicking is given up ([ADR-0033](adr/0033-supervision.md)).
- Backups and point-in-time restore run through the agent. Today they live on the agent host's disk ([ADR-0019](adr/0019-agent-operations.md)).
- A database can be replicated: its host keeps a base copy and the log since at the backup destination, an operator can move it to another host with nothing lost (`marquire operator move`), and if the host is lost can rebuild it on another with `marquire operator takeover` ([ADR-0038](adr/0038-replicated-databases.md), [runbook](runbooks/lost-host.md)).

## 10. Options we did not take

Temporal for jobs ([ADR-0004](adr/0004-postgres-job-queue.md)), push-based agents ([ADR-0005](adr/0005-agent-pull.md)), Kubernetes ([ADR-0006](adr/0006-local-runtime-no-k8s.md)), dedicated instances as the central model ([ADR-0002](adr/0002-instance-model-vs-motherduck.md)), putting the control plane in the authentication path of every query, and exposing users' PromQL directly (tenant isolation would be hard).

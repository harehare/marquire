# ADR-0017: Resilience (stage 7)

- Status: accepted (stage 7)
- Date: 2026-12-06

## Decisions

**1. A failing dependency says "try again" (503), not "bad token" (401).** Before, any store failure during authentication became a 401. A client may discard its token on 401, so a database outage would log every user out. Failures of `GetTokenByPrefix`, `GetUser` and `GetMembership` now give 401 only when the row is missing (`ErrNotFound`); anything else gives 503 `service-unavailable` with `Retry-After`.

**2. The gateway keeps querying running databases when the store is down (static stability, the part ADR-0014 left open).** Instead of splitting it into a process that distributes a signed cache (the design in [architecture.md](../architecture.md)), the single process keeps a memory that is **used only when the store fails**: the token it last authenticated, the databases it saw, and the instances it saw running. It lasts 10 minutes (`StaleFor`).
- If the store answers, the memory is not used (deletes and revocations take effect at once).
- An expired or never-seen entry gives 503, not 404 or 401.
- What cannot be done: starting a stopped database (it needs a write), and create, update and delete.
- **Cost**: a token revoked, or a database deleted, during an outage stays usable until the memory expires (at most 10 minutes). Accepted.

**3. Shed load early (bulkheads).** At most 64 concurrent queries per database and 512 across the gateway. Beyond that: 429 with `Retry-After: 1`. Requests do not wait and jam everything. One database cannot drag others down.

**4. Circuit breaker.** After 5 consecutive connection failures to an instance (no answer, refused), the breaker opens for 10 seconds and returns 503 `circuit-open` at once (no dial wait each time). After 10 seconds it lets one request through; if it succeeds the breaker closes and forgets the failures. A 5xx that mq-db itself returned is an application result and is not counted. It is independent per database.

**5. The agent keeps running when the control plane is down.** It retries with exponential backoff (1 to 30 seconds, jittered in the later part) and recovers on success. It logs once while failures continue. Running mq-db processes keep working with the last instructions. Changes made during the outage (scale to zero and so on) catch up when it returns.

**6. Mutual TLS (mTLS).** `marquire pki init|issue` creates a small CA (ECDSA P-256, CA for 5 years, certificates for 1 year, TLS 1.3 or later). With `serve --tls-cert --tls-key --agent-client-ca`, the agent API (`/agent/v1/`) demands **both a client certificate and the token** (either alone gives 403 or 401). Everything else (`/v1/`, the console) works without a client certificate. The agent trusts only the server from the CA it is given with `-tls-ca`. This setup removes the problem of `data_key` crossing plain HTTP (ADR-0013). An agent using plain HTTP to anything but localhost logs a warning. The certificate's name must be the agent's name (turned off with `--agent-cert-any-name`), and a database nobody has claimed is listed without keys.

**7. The data path.** `mq-db` listens on the loopback address by default. An agent on another host gives `--data-host` and a server certificate (`--data-cert`, `--data-key`); it then reports an `https://` address, and the gateway verifies it with `--data-ca`. Off the loopback address TLS is required. There is no client certificate here: the database's key authenticates the gateway.

## Limits (honestly)
- The gateway is still in the control plane's process. If the process dies, the data path stops too.
- There is no revocation (of certificates or tokens) until the memory expires. No CRL or OCSP is planned.
- The 429 and breaker thresholds are fixed defaults. They are not tuned per plan and not shown to users.
- Store outages were tested by closing a SQLite store. Behavior on PostgreSQL connection loss and failover is unverified.
- Not built: several gateways (horizontal scaling), moving placements, and taking over an instance after an agent failure (the data lives on the host).
- Certificates expire after a year and are not renewed automatically.

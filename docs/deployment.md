# Deployment

This page describes how to run Marquire for real users on one host, with Docker Compose. The files are in [deploy/compose](../deploy/compose/).

> **Status.** The image and the stack have been written but **not yet built or run end to end**. Treat the first deployment as a staging run, and work through the [checklist](#checklist) before inviting users.

## What you run

| Part | What it is | State to keep |
| --- | --- | --- |
| `marquire` | The control plane, gateway, console and an in-process agent, in one container (with `mq-db` inside the image) | `/data` volume: the agent's database files and backups, and generated secrets |
| `postgres` | The control plane's store | `postgres-data` volume |
| `caddy` | TLS termination and automatic certificates | `caddy-data` volume |

One host runs one control plane and the agent. Database files and backups live on that host's disk ([ADR-0019](adr/0019-agent-operations.md)). Running several control planes is not supported, and neither is moving a database to another host.

**Keep the processes running.** Marquire restarts its own background work after a panic ([ADR-0033](adr/0033-supervision.md)), but the process itself needs something to start it again. Compose does (`restart: unless-stopped`). A `marquire agent` started by hand does not; run it under systemd, for example:
```ini
[Unit]
Description=Marquire agent
After=network-online.target
Wants=network-online.target

[Service]
User=marquire
EnvironmentFile=/etc/marquire/agent.env   # MARQUIRE_AGENT_TOKEN=...
ExecStart=/usr/local/bin/marquire agent -cp https://marquire.example.com -id db-host-1 -dir /var/lib/marquire-agent -tls-ca /etc/marquire/ca.crt -client-cert /etc/marquire/db-host-1.crt -client-key /etc/marquire/db-host-1.key
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
```

**More than one database host.** Start more agents on other hosts (`marquire agent -cp https://… -id host2 -max-databases 50`, with mutual TLS and a certificate for the data path: see the [runbook](runbooks/mtls.md)). A new database is offered to every agent and the first with room claims it; an agent that has reached `-max-databases` declines, so set it on every host to spread databases by capacity (the in-process agent has no limit). A database stays on the host that took it, with its backups; restores run there too. Lowering the limit never moves anything. Placement is first come, first served, not by free disk or load.

`marquire serve` and `marquire agent` refuse to start when `mq-db` is missing or older than 0.5.0, and say which one they found. The Docker image pins the version (`MQDB_VERSION` in the Dockerfile).

## Prerequisites

- A Linux host with Docker and the Compose plugin, ports 80 and 443 open, and enough disk for databases and backups.
- A DNS name pointing at the host (for example `marquire.example.com`).
- An SMTP account for verification mail. Without working mail nobody can verify an address, and changes return `403 email-not-verified`.

## Steps

1. **Get the code and configure.**
   ```sh
   git clone https://github.com/harehare/marquire && cd marquire/deploy/compose
   cp .env.example .env
   ```
   Fill in `.env`. Generate each secret with `openssl rand -hex 32`:
   - `MARQUIRE_DOMAIN`: your DNS name.
   - `POSTGRES_PASSWORD`, `MARQUIRE_TOKEN_PEPPER`, `MARQUIRE_AGENT_TOKEN`, `MARQUIRE_METRICS_TOKEN`.
   - `MARQUIRE_MAIL_URL`: `smtp://user:password@smtp.example.com:587?from=noreply@example.com` (URL-encode special characters in the password).

   **Back up `MARQUIRE_TOKEN_PEPPER`.** It keys every token hash and the sealed MFA secrets. Losing it invalidates all tokens and MFA enrollments. To change it on purpose without that, follow [rotating the pepper](runbooks/rotate-pepper.md).

2. **Start.**
   ```sh
   docker compose up -d --build
   docker compose ps          # marquire should become "healthy"
   docker compose logs -f marquire
   ```
   The first build compiles mq-db (Rust) and takes several minutes. Pin the mq-db version with `MQDB_VERSION` in `.env`.

3. **Check.** Open `https://<your domain>/`, sign up, and read the verification mail. Then run a synthetic check from the host:
   ```sh
   docker compose exec marquire marquire probe --url http://127.0.0.1:8080 --token-file /path/to/token
   ```
   `probe` creates, queries and deletes a database and prints each step's timing. Use a token from a test account.

4. **Wire up monitoring.** Prometheus scrapes `marquire:8080/metrics` with `Authorization: Bearer $MARQUIRE_METRICS_TOKEN` (Caddy hides `/metrics` from the internet). Load [deploy/observability](../deploy/observability/): alert rules, a Grafana dashboard and an OpenTelemetry Collector config. Each alert has a [runbook](runbooks/).

## Configuration reference

All settings are in the [README](../README.md#configuration). The ones that matter in production:

| Setting | Why |
| --- | --- |
| `MARQUIRE_DB_URL` | Use `postgres://`. SQLite is for trying it out |
| `MARQUIRE_MAIL_URL` | Use `smtp://`. The default writes mail to a file |
| `MARQUIRE_TOKEN_PEPPER`, `MARQUIRE_AGENT_TOKEN`, `MARQUIRE_METRICS_TOKEN` | Set explicitly and keep them in your secret store, instead of letting them be generated into `/data` |
| `MARQUIRE_TRUSTED_PROXIES` | CIDRs of the reverse proxy. Without it every client shares the proxy's IP for login rate limits. The compose file trusts the private ranges that Docker networks use |
| `MARQUIRE_WEBHOOK_ALLOW_PRIVATE` | `1` lets webhooks use http and private addresses. Development only: otherwise a webhook could reach your internal network |
| `MARQUIRE_IDLE_AFTER` | How soon idle databases scale to zero (default `5m`) |

## Sign in with GitHub or Google

Optional. People can always sign up with an email and a password; this adds buttons to the sign-in page. Register the service with each provider you want, using this **callback address** (it must match exactly):

| Provider | Where to register | Callback address | Scopes it asks for |
| --- | --- | --- | --- |
| GitHub | Settings → Developer settings → OAuth Apps → New OAuth App | `https://<your domain>/v1/oauth/github/callback` | `read:user`, `user:email` |
| Google | Google Cloud console → APIs & Services → Credentials → OAuth client ID (Web application) → Authorized redirect URIs | `https://<your domain>/v1/oauth/google/callback` | `openid`, `email`, `profile` |

Put the client id and secret in `.env` (`MARQUIRE_OAUTH_GITHUB_CLIENT_ID` and `_SECRET`, `MARQUIRE_OAUTH_GOOGLE_CLIENT_ID` and `_SECRET`) and `docker compose up -d`. Set both values of a provider or neither: the service refuses to start otherwise. `MARQUIRE_PUBLIC_URL` is filled in from `MARQUIRE_DOMAIN` by the compose file; outside it, set it to the address people type, with no path.

A person is recognized by the provider's own id, so changing their address there does not make a second account. A provider address that is verified and matches an existing user links to that user; otherwise an account and an organization are created. Anyone who signed up through a provider can set a password with "Forgot your password?". See [ADR-0030](adr/0030-sign-in-with-a-provider.md) for what is checked and why.

## Operating

- **Health**: `GET /healthz` returns `200 ok` with no credentials (the container health check uses `marquire healthcheck`).
- **Status page**: `/status` in the console (and `GET /v1/status`, no credentials) shows whether the control plane, job processing, database hosts and webhooks work, and goes `degraded` or `outage` when work backs up or agents go quiet ([ADR-0027](adr/0027-status-and-administration.md)). Point an external monitor at it.
- **Monitoring from outside**: `/status` is served by Marquire itself, so nobody can read it while the service is down. Watch `/healthz` and `/v1/status` from another host or a hosted monitor, publish its status page, and set `MARQUIRE_STATUS_URL` to that page: the console's "Status" links then go there. Running `marquire probe` from outside on a schedule also checks that a database can be created, queried and deleted.
- **Operators**: `marquire operator grant you@example.com` on the server makes a user a platform administrator (they must turn on MFA). They get an Administration page: counts, organizations (and plan changes), failed operations.
- **Upgrade**: `git pull && docker compose up -d --build`. Migrations run at startup and workers resume unfinished operations. Back up first.
- **Back up**: the `/data` volume (database files, backups, secrets) and PostgreSQL (`pg_dump` or volume snapshots). Marquire's own database backups sit in `/data` too, so copy that volume off the host: **losing the host otherwise loses databases and their backups.**
- **Copy backups off the host**: set `MARQUIRE_BACKUP_URL` and the agent copies each backup and its log there ([ADR-0032](adr/0032-backup-copies.md)).
  - S3 or compatible: `s3://my-bucket/marquire?region=ap-northeast-1`. For R2, MinIO and others add `&endpoint=https://...`. Credentials come from `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, the AWS credentials file, or the instance role.
  - A mounted disk or share: `file:/mnt/backups`.
  - Anything else rclone reaches: `rclone:remote:path`. The container image does not include rclone, so add it in an image of your own.

  Try a restore after setting it up, and watch the agent's log for `cannot copy a backup off this host`.
- **Audit log**: run `marquire audit anchor` and `audit verify` on a schedule, with the anchor file kept where a database administrator cannot write ([runbook](runbooks/audit-log-integrity.md)). Revoke UPDATE and DELETE on `audit_log` from the application role.
- **Separate agents**: run the control plane with `--no-agent` and `marquire agent` on other hosts, protected by mutual TLS ([runbook](runbooks/mtls.md)). A database stays on the agent that created it.

## Checklist

- [ ] `docker compose build` succeeds, and the container becomes healthy.
- [ ] Sign-up, email verification, database creation, document upload and a SQL query work through the public HTTPS address.
- [ ] If you turned on a provider: "Continue with GitHub/Google" returns to the console signed in, and `/v1/oauth/providers` lists only the providers you configured.
- [ ] `marquire loadtest` passes on staging at the load you expect ([runbook](runbooks/load-test.md)), for `query` and `mixed`.
- [ ] A second query after `MARQUIRE_IDLE_AFTER` returns `X-Marquire-Cold-Start: true`.
- [ ] Six wrong logins from one address return 429, and a second client's logins are not blocked (trusted proxies work).
- [ ] `/metrics` is not reachable from the internet and is reachable by Prometheus with its token.
- [ ] A backup is taken and restored into a new database, and the secrets and the `/data` volume are copied off the host.
- [ ] Alerts load in Prometheus (`go test ./deploy` checks names and runbooks, not the rules).

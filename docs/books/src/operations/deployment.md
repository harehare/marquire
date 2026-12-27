# Deployment

This page describes how to run Marquire for real users on one small server, without containers. The scripts are in [deploy/vps](https://github.com/harehare/marquire/tree/main/deploy/vps).

> **Status.** The scripts have been written but **not yet run on a server**. Treat the first deployment as a staging run, and work through the [checklist](#checklist) before inviting users.

## What you run

One `marquire` process under systemd. It is the control plane, gateway, console and an agent, serves HTTPS itself with a certificate from Let's Encrypt, and starts `mq-db` for each database. SQLite, the database files, backups and generated secrets are in `/var/lib/marquire`.

One control plane is supported, with any number of [gateways](#gateways-apart-from-the-control-plane) beside it. Database files live on the disk of the host that runs them, so **without a backup destination, losing the host loses them**.

## Prerequisites

- An Ubuntu server with ports 80 and 443 open, and enough disk for databases and backups. A replicated database takes two to three times its size.
- A DNS name pointing at the server (for example `marquire.example.com`).
- An SMTP account for verification mail. Without working mail nobody can verify an address, and changes return `403 email-not-verified`.
- A released `mq-db` 0.5.0 or later: `setup.sh` downloads it. `marquire` only warns about an older one in its log, and databases fail to start with an `mq-db` that lacks what it needs.

## Steps

1. **Prepare the server, once.** See [deploy/vps](https://github.com/harehare/marquire/blob/main/deploy/vps/README.md):
   ```sh
   scp -r deploy/vps root@SERVER:/root/marquire-setup
   ssh root@SERVER 'sh /root/marquire-setup/setup.sh 0.5.1'
   ```
2. **Configure** `/etc/marquire.env`: `MARQUIRE_TLS_DOMAIN`, `MARQUIRE_MAIL_URL` (URL-encode special characters in the password) and, to keep copies off the server, `MARQUIRE_BACKUP_URL`.
3. **Deploy**, from your own machine:
   ```sh
   deploy/vps/deploy.sh root@SERVER
   ```
4. **Keep the secrets.** `/var/lib/marquire/pepper` keys every token hash and the sealed MFA secrets: losing it invalidates all tokens and MFA enrollments. It is in the daily backup, which you have to copy off the server. To change it on purpose, follow [rotating the pepper](runbooks/rotate-pepper.md).
5. **Check.** Open `https://<your domain>/`, sign up, and read the verification mail. `marquire probe` creates, queries and deletes a database and prints each step's timing; run it with a token of a test account.

Server commands such as `marquire operator …` need the service's settings and user:

```sh
systemd-run --pipe --wait -p User=marquire -p EnvironmentFile=/etc/marquire.env \
  /usr/local/bin/marquire operator grant you@example.com --data /var/lib/marquire
```

## Configuration reference

All settings are in the [README](https://github.com/harehare/marquire/blob/main/README.md#configuration). The ones that matter in production:

| Setting | Why |
| --- | --- |
| `MARQUIRE_DB_URL` | SQLite in the data directory by default, which the daily backup copies. Use `postgres://` for PostgreSQL, and back that up yourself. PostgreSQL gets at most 20 connections from each process; `?pool_max_conns=N` in the URL changes that |
| `MARQUIRE_MAIL_URL` | Use `smtp://`. Where the host blocks SMTP, `https://<token>@host/path?from=a@b` posts `{"from", "to": [..], "subject", "text"}` as JSON with the token as a bearer token. The default writes mail to a file |
| `MARQUIRE_BACKUP_URL` | Where backups and replicas are copied, off the server |
| `MARQUIRE_TRUSTED_PROXIES` | CIDRs of a reverse proxy, if you put one in front. Without it every client shares the proxy's IP for login rate limits |
| `MARQUIRE_WEBHOOK_ALLOW_PRIVATE` | `1` lets webhooks use http and private addresses. Development only: otherwise a webhook could reach your internal network |
| `MARQUIRE_IDLE_AFTER` | How soon idle databases scale to zero (default `5m`) |

## Plans and limits

An organization's limits come from its plan, and an operator can change them for one organization.

- **Plans** are `free` and `pro` built in. `MARQUIRE_PLANS_FILE` (`--plans-file`) points to a JSON file that adds plans or changes those two; [deploy/vps/plans.example.json](https://github.com/harehare/marquire/blob/main/deploy/vps/plans.example.json) is an example. A field a plan leaves out is the built-in plan's of that name, or else the free plan's. Sizes are numbers of bytes or text such as `"512MiB"` and `"10GB"`. The file is read at startup. An organization whose plan is no longer in it gets the free limits.
- **One organization**: the **Administration** page has a **Limits** button for each. An empty field keeps the plan's value. Each change is in the organization's activity log (`org.limits_change`).
- The limits are: databases, backups per database, API tokens, members, queries a month, storage, how long a request may run (`query_timeout_s`), how many requests may be in flight and arrive each second (`max_concurrent_queries`, `max_requests_per_second`), and what each database may use of memory and CPU (below). A plan of your own that leaves a field out takes the free plan's, so set these three in one meant for heavy use.

## Limits on each database

Each `mq-db` runs in a cgroup of its own, limited to the memory and CPU of its organization's plan (`db_memory_bytes` and `db_cpus`: 256 MiB and half a core on `free`, 2 GiB and two cores on `pro`), so that one database cannot starve the others. A new value reaches a running database within a minute, without restarting it. Where the plan has none, `--db-memory` and `--db-cpus` apply (1 GiB and one core). Each database may also have at most 2048 processes and threads (`pids.max`, where the `pids` controller is delegated, which `Delegate=yes` does), and at most 4096 open files, so a runaway one cannot fill the host's process or descriptor tables. A database over its memory limit is killed, logged as `mq-db was killed for using more memory than its limit`, and restarted; its queries fail meanwhile. A database of a few thousand documents needs about 100 MB.

The agent also starts `mq-db` with the plan's query timeout, with a number of queries it runs at once (eight for each CPU core, at least four) and with a bound on the rows a join may build (one for each 256 bytes of its memory limit). Where the database is sandboxed, no file it writes may pass twice the plan's storage limit (at least 256 MiB). These four take effect when a database next starts, not on a running one.

The gateway takes no writes for the databases of a host with less than `MARQUIRE_MIN_FREE_DISK` (1 GiB) free.

This needs Linux with cgroup v2 and a cgroup the service may write to. The unit in [deploy/vps](https://github.com/harehare/marquire/tree/main/deploy/vps) has `Delegate=yes` (and no `ProtectControlGroups=`, which makes cgroups read-only); do the same in the unit of a `marquire agent`. Where the host cannot, the service starts and logs a warning, unless you set `--db-memory` or `--db-cpus` yourself, which then makes it an error. `MARQUIRE_CGROUP=off` turns the limits off.

## Sign in with GitHub or Google

Optional. People can always sign up with an email and a password; this adds buttons to the sign-in page. Register the service with each provider you want, using this **callback address** (it must match exactly):

| Provider | Where to register | Callback address | Scopes it asks for |
| --- | --- | --- | --- |
| GitHub | Settings → Developer settings → OAuth Apps → New OAuth App | `https://<your domain>/v1/oauth/github/callback` | `read:user`, `user:email` |
| Google | Google Cloud console → APIs & Services → Credentials → OAuth client ID (Web application) → Authorized redirect URIs | `https://<your domain>/v1/oauth/google/callback` | `openid`, `email`, `profile` |

Put the client id and secret in `/etc/marquire.env` (`MARQUIRE_OAUTH_GITHUB_CLIENT_ID` and `_SECRET`, `MARQUIRE_OAUTH_GOOGLE_CLIENT_ID` and `_SECRET`) and `systemctl restart marquire`. Set both values of a provider or neither: the service refuses to start otherwise. Set `MARQUIRE_PUBLIC_URL` too, to the address people type, with no path.

A person is recognized by the provider's own id, so changing their address there does not make a second account. A provider address that is verified and matches an existing user links to that user; otherwise an account and an organization are created. Anyone who signed up through a provider can set a password with "Forgot your password?".

## Operating

- **Health**: `GET /healthz` returns `200 ok` with no credentials.
- **Status page**: `/status` in the console (and `GET /v1/status`, no credentials) shows whether the control plane, job processing, database hosts and webhooks work, and goes `degraded` or `outage` when work backs up or agents go quiet.
- **Monitoring from outside**: `/status` is served by Marquire itself, so nobody can read it while the service is down. Watch `/healthz` and `/v1/status` from another host or a hosted monitor, publish its status page, and set `MARQUIRE_STATUS_URL` to that page: the console's "Status" links then go there. systemd restarts a process that exits, not one that hangs.
- **Metrics**: `/metrics` answers with the token in `/var/lib/marquire/metrics-token`. It is served on the public port too, so keep that token secret.
- **Operators**: `marquire operator grant you@example.com` makes a user a platform administrator (they must turn on MFA). They get an Administration page: counts, organizations (their storage use, plan changes, and suspending one), users (found by email address, and suspended), database hosts, failed operations.
- **Upgrade**: `deploy/vps/deploy.sh root@SERVER`. It backs up first and puts the previous version back if the new one does not come up. Migrations run at startup and workers resume unfinished operations.
- **Back up**: a daily job keeps the control plane's database, secrets and settings in `/var/backups/marquire`, on the same disk: copy it elsewhere regularly.
- **Copy backups off the server**: set `MARQUIRE_BACKUP_URL` and the agent copies each backup and its log there. Then turn on replication for the databases that matter.
  - S3 or compatible: `s3://my-bucket/marquire?region=ap-northeast-1`. For R2, MinIO and others add `&endpoint=https://...`. Credentials come from `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, the AWS credentials file, or the instance role.
  - A mounted disk or share: `file:/mnt/backups`. The service may only write under its data directory until you add the path to `ReadWritePaths=` in the unit.
  - Anything else rclone reaches: `rclone:remote:path`, with rclone installed on the server.

  Try a restore after setting it up, and watch the log (`journalctl -u marquire`) for `cannot copy a backup off this host`.
- **Audit log**: run `marquire audit anchor` and `audit verify` on a schedule, with the anchor file kept where a database administrator cannot write ([runbook](runbooks/audit-log-integrity.md)).

## More than one database host

Start the control plane with `--no-agent` or keep its own agent, and run `marquire agent` on other hosts under systemd, protected by mutual TLS with a certificate for the data path ([runbook](runbooks/mtls.md)):

```ini
[Service]
User=marquire
Delegate=yes
EnvironmentFile=/etc/marquire/agent.env   # MARQUIRE_AGENT_TOKEN=..., MARQUIRE_BACKUP_URL=...
ExecStart=/usr/local/bin/marquire agent -cp https://marquire.example.com -id db-host-1 -dir /var/lib/marquire-agent -tls-ca /etc/marquire/ca.crt -client-cert /etc/marquire/db-host-1.crt -client-key /etc/marquire/db-host-1.key
Restart=always
RestartSec=2
```

A new database goes to the agent with the most free disk for each database it holds; `-max-databases` limits one. A database can be [moved, or rebuilt after a host is lost](runbooks/lost-host.md).

## Gateways apart from the control plane

With one process, nothing can be queried while it is down or restarting. To upgrade or lose the control plane without that, run its parts separately:

```sh
marquire serve --role control --addr 10.0.0.1:7000 --db postgres://...
marquire serve --role gateway --addr 10.0.0.2:7000 --db postgres://...   # one or more
marquire agent -cp https://gateway-1.internal,https://gateway-2.internal,https://control.internal ...
```

- **Same store.** PostgreSQL, unless they are on one host: there SQLite in a shared `--data` directory works too.
- **Same secrets.** `MARQUIRE_TOKEN_PEPPER` (and `_PREVIOUS`) and `MARQUIRE_AGENT_TOKEN`, or the shared data directory. A gateway without them does not start. Also give gateways the same `MARQUIRE_TRUSTED_PROXIES`, `MARQUIRE_PLANS_FILE`, `MARQUIRE_DATA_CA` and `MARQUIRE_MIN_FREE_DISK`. `MARQUIRE_IDLE_AFTER` counts on the control plane.
- **Agents run on their own.** Neither part runs one, because its databases would stop with it. List every gateway **and** the control plane in `-cp`: an agent uses one until it cannot reach it, and exports of backups go to the control plane. With mutual TLS every one of them needs a server certificate from the CA.
- **Route by path** in the proxy in front, so that clients keep one address. Each part answers `421` to what is the other's. With nginx:

  ```nginx
  location ~ ^/v1/databases/[^/]+/(sql|sql/batch|sql/transaction|search|documents|documents/(content|history|deleted|restore)|import)$ { proxy_pass http://gateways; }
  location = /v1/search { proxy_pass http://gateways; }
  location / { proxy_pass http://control; }
  ```

  `/v1/search` was added after the others: a proxy set up before then sends it to the control plane, and searching every database answers `421`.

- Upgrade the control plane first, then the gateways, then the agents.

| Down | Goes on | Stops |
| --- | --- | --- |
| Control plane | Queries, document writes, imports, starting a stopped database | The API and console, sign-in, MCP, jobs (create, merge, backup), webhooks, scaling to zero |
| Every gateway | The API, console, jobs and sign-in | Queries and writes |
| The store | For 10 minutes, queries to running databases a gateway has seen ([runbook](runbooks/store-outage.md)) | The rest. Make PostgreSQL itself highly available |

### Splitting a service that runs as one process

The database files belong to the agent, not to the store. The agent inside `marquire serve` is called `local` and keeps them in `<data>/agent`, so the one that takes over must have that name and that directory, on the same host:

```sh
# take a backup, then stop `marquire serve`
marquire serve --role control --data /var/lib/marquire --addr 127.0.0.1:7001
marquire serve --role gateway --data /var/lib/marquire --addr 127.0.0.1:7002
marquire agent -id local -dir /var/lib/marquire/agent -token-file /var/lib/marquire/agent-token \
  -cp http://127.0.0.1:7002,http://127.0.0.1:7001
```

- Under another `-id` (the default is the host name) it is another agent, and the databases stay without one.
- Stop the old process first: two agents must not run the same directory.
- Settings of the agent go with it: `MARQUIRE_BACKUP_URL`, `MARQUIRE_DB_MEMORY`, `MARQUIRE_DB_CPUS`, and `Delegate=yes` in its systemd unit.
- To go back, stop all three and start `marquire serve` as before.
- `--tls-domain` serves one process on 443. With two, put a proxy in front that holds the certificate and routes by path.

Limits that are counted in memory (requests a second and in flight, for an organization and a database) are for each gateway: two gateways admit up to twice as many. The monthly query allowance is shared through the store, and can be passed by what the gateways admit in the few minutes between two looks at it.

## Checklist

- [ ] Sign-up, email verification, database creation, document upload and a SQL query work through the public HTTPS address.
- [ ] If you turned on a provider: "Continue with GitHub/Google" returns to the console signed in, and `/v1/oauth/providers` lists only the providers you configured.
- [ ] `marquire loadtest` passes on staging at the load you expect ([runbook](runbooks/load-test.md)), for `query` and `mixed`.
- [ ] A second query after `MARQUIRE_IDLE_AFTER` returns `X-Marquire-Cold-Start: true`.
- [ ] Six wrong logins from one address return 429, and a second client's logins are not blocked.
- [ ] A backup is taken and restored into a new database, and `/var/backups/marquire` is copied off the server.
- [ ] The service comes back after `reboot`.
- [ ] `systemd-cgls` shows each database in its own `mq-db-serve-…` cgroup, and `memory.max` in it is the limit.

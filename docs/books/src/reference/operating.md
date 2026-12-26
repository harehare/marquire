# Operating

[`deploy/vps`](https://github.com/harehare/marquire/tree/main/deploy/vps) runs Marquire on one small Ubuntu server under systemd, serving HTTPS itself.

```sh
scp -r deploy/vps root@SERVER:/root/marquire-setup
ssh root@SERVER 'sh /root/marquire-setup/setup.sh 0.5.1'   # once
# edit /etc/marquire.env on the server, then:
deploy/vps/deploy.sh root@SERVER
```

Read these before inviting users:

- [Deployment](https://github.com/harehare/marquire/blob/main/docs/deployment.md): every step, backups and the launch checklist
- [Architecture](https://github.com/harehare/marquire/blob/main/docs/architecture.md)
- [Runbooks](https://github.com/harehare/marquire/tree/main/docs/runbooks)

## Upgrading mq-db

A database runs the mq-db version it was created with (`mqdb_version`). To move them all to a newer one, install it on the agents, set `MARQUIRE_MQDB_VERSION` to it and start the service with `--auto-upgrade`. Then, a few at a time:

- a database that is **scaled to zero** is changed at once. It starts on the new version the next time something queries it, so nobody notices;
- a database that is **running** is restarted (queries in that moment fail and can be retried) only inside its organization's maintenance window (`PUT /v1/orgs/{id}/maintenance-window`, or the organization's settings in the console), at most three per pass, and only if it has a window. An organization without one is never restarted for this: its databases move when they next scale to zero. An always-on database in such an organization stays where it is until someone changes its `mqdb_version`;
- it only moves forward, skips databases that are being changed, branches, and databases with copy-on-write branches (a new mq-db may rewrite a store as it opens it, which would break them), and records `database.upgrade` in the activity log.

Without the flag nothing moves by itself: change a database's `mqdb_version` with `PATCH /v1/databases/{id}`.

## Dead space

A database file does not shrink when documents are deleted, and the storage limit counts the file. `POST /v1/databases/{id}/compact` (`marquire db compact <db>`, needs `db:admin`) reclaims the space.

What it does, in order:

1. Holds the database stopped. Queries get `503` with `Retry-After` until it is done; nothing wakes it. A query that is running when the compaction starts is cut off, as when a database scales to zero.
2. Brings every backup's log and the replica up to date, so the old log holds everything written so far. If the replica cannot be brought up to date it stops here, so nothing is lost.
3. Runs `mq-db vacuum` and takes a new base backup (kind `compact`, which counts against the backups of the database) of the result.
4. If the database is replicated, makes its replica anew.
5. Lifts the hold. The database stays stopped; the next query starts it.

`mq-db vacuum` starts a new write-ahead log timeline. A backup taken before it still restores, up to the moment the compaction started. A point after it can be restored only from the new `compact` backup or one taken later. That is why the compaction takes one.

Things to know:

- It needs free disk space about the size of the store while it runs.
- It refuses a database that is not active, that is being moved or compacted, or that already has as many backups as the plan allows (delete one first).
- If it fails after the vacuum but before the new backup is taken, the hold is lifted anyway (the database serves again) and the operation reports the failure, and **a new backup is queued at once** so the new log is covered (kind `compact`, in the activity log as `database.compact` by `system`). If the backup was in fact taken and only its record was lost, that backup is recorded instead. The same is done when making a branch standalone fails.
- When a compaction or a detach ends, the organization's owners and admins are mailed how it went (and webhooks get the usual `operation.succeeded` or `operation.failed`).

### Automatic compaction

Off by default. Turn on `auto_compact` in the organization's [maintenance window](../guides/api.md) (console: Settings, Organization) and the service compacts databases for you, only:

- inside the window;
- when the database is scaled to zero (it is never stopped for this while it is in use);
- when its store is at most 256 MiB, because it is measured first.

mq-db has no figure for dead space, so the measurement is the real thing: the agent copies the store, runs `mq-db vacuum` on the copy and reports how much it reclaimed. That needs free disk the size of the store, and is done at most once a week for a database. A database is compacted when that is at least 30% of the store and at least 50 MiB; at most two compactions start per pass, and one that would not fit in the plan's backups or storage is left alone. Each automatic compaction is in the audit log (`database.compact`, actor `system`).

## MCP

`/mcp` is on whenever the service is, with no setting, and takes API tokens. Set `MARQUIRE_PUBLIC_URL` to let clients sign in with OAuth too. A reverse proxy in front has to pass the `Authorization` header, and `/.well-known/` and `/oauth/` to the service. See [MCP Server](../guides/mcp.md).

## Agents on other hosts

Run the control plane with `--no-agent` and `marquire agent` on each database host:

- Use mutual TLS. An agent's certificate name must be its `-id`.
- Give each agent a certificate for the data path (`--data-host`, `--data-cert`, `--data-key`), and give the control plane its CA (`--data-ca`). Without it a database listens only on its own host, and the gateway cannot query it.
- When upgrading, upgrade the control plane first, then the agents.

The [mTLS runbook](https://github.com/harehare/marquire/blob/main/docs/runbooks/mtls.md) has the commands.

## Queries while the control plane is down

`marquire serve` is one process, so while it restarts nothing can be queried. Run `--role gateway` and `--role control` as separate processes, with agents of their own, and queries, document writes and the start of a stopped database go on without the control plane. The [deployment guide](https://github.com/harehare/marquire/blob/main/docs/deployment.md#gateways-apart-from-the-control-plane) has the commands and what each part needs.

## When something fails

Marquire restarts its own background work after a panic, and counts each one in `marquire_supervisor_failures_total` ([runbook](https://github.com/harehare/marquire/blob/main/docs/runbooks/panics.md)). The process itself needs systemd to start it again; the [deployment guide](https://github.com/harehare/marquire/blob/main/docs/deployment.md) has a unit file for an agent. It does not notice a process that hangs, so monitor `/healthz` from outside.

## Allowed addresses

An owner or admin can limit where an organization's tokens work (**Organization → Allowed addresses**): the API, queries and `/mcp` then answer only from the listed addresses and CIDR ranges, and `403` elsewhere. A list that would lock out the person saving it is refused. If an organization's addresses change, clear its list on the server:

```sh
marquire operator clear-ip-allowlist <organization-id> --data /var/lib/marquire
```

Behind a reverse proxy, set `--trusted-proxies` first, or every request seems to come from the proxy. Applications that run on a server, such as claude.ai, connect from their own addresses, so they need to be listed too.

## Requiring multi-factor authentication

An owner or admin who has multi-factor authentication can require it of every member (**Organization → Require multi-factor authentication**). A member without it can then do nothing in that organization except set it up: their sessions, API tokens and connected applications answer `403`. Before turning this on, set it up for any account whose token a script or CI server uses.

People are mailed when their account is signed in to from an address it has not been used from, and when they connect an application.

## Mail about problems

An organization's owners and admins are mailed once when one of these begins, and once when it is over:

- a backup failed, or a scheduled one was skipped because the database has as many as the plan allows
- a database cannot start
- storage passed 80% (only when it begins) or reached the limit

They are also mailed when the month's queries reach 80% and 100%, and when a compaction or a detach ends. Each person chooses under **Account → Email notifications** whether to get mail about usage, backups and databases. The console shows the problems of databases at the top of the page until they are over.

## Single sign-on for an organization

An owner or admin can connect the organization's own OpenID Connect provider (**Organization → Single sign-on**): give its issuer address, a client ID and a client secret, and register the redirect address shown there. The issuer must answer `/.well-known/openid-configuration`, and it is checked when you save. The service needs `--public-url` set, or nobody can be sent back to it.

Nobody is added to the organization by signing in, and an email address from the provider is never used to match accounts. A member links the provider once from **Account → Sign-in providers**, while signed in the usual way; from then on the provider's own account identifier decides who they are. Members then reach it from `/login?sso_org=<organization id>`.

**Require it of members** refuses the password sessions of members and admins in that organization (`403 org-sso-required`, naming the sign-in address). It needs a provider, and the person turning it on must have linked it themselves. Owners are not held to it, so a provider that is down or wrong cannot lock everyone out. API tokens are not sign-ins and keep working. A session made through the provider counts as the second factor when the organization requires multi-factor authentication. Removing the provider unlinks everyone and ends the requirement.


The same can be done from the command line (`marquire sso show | set <issuer> -client-id <id> | require | unrequire | unlink | rm`; the client secret comes from `MARQUIRE_SSO_CLIENT_SECRET`, a prompt or stdin), the Go client (`SetOrgSSO`, `RequireSSO`), `@marquire/client` (`setOrgSso`, `requireSso`) and the Python SDK (`set_org_sso`, `require_sso`). Linking an account to the provider needs a browser, so it is done on the Account page.

## Audit log retention

The audit log is kept for good unless `MARQUIRE_AUDIT_DAYS` says for how many days. With it, older entries are removed once a day, for good: export them first if you must keep them.

- The log is a hash chain. A prune leaves the number and hash of the last entry it removed, and an `audit.prune` entry that says the same, so `marquire audit verify` checks what is left, and tells a prune from entries that someone cut off. It reports `pruned_through`.
- Anchors from before that point are passed over. Keep taking new ones: only an anchor shows that the end was not cut off or the whole chain not rewritten.
- The service needs the right to `DELETE` from `audit_log`. If you revoked it, as the [runbook](https://github.com/harehare/marquire/blob/main/docs/runbooks/audit-log-integrity.md) advises, leave retention off or grant it back.

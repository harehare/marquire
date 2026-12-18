# Operating

[`deploy/vps`](https://github.com/harehare/marquire/tree/main/deploy/vps) runs Marquire on one small Ubuntu server under systemd, serving HTTPS itself.

```sh
scp -r deploy/vps root@SERVER:/root/marquire-setup
ssh root@SERVER 'sh /root/marquire-setup/setup.sh 0.5.0'   # once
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
- it only moves forward, skips databases that are being changed and branches, and records `database.upgrade` in the activity log.

Without the flag nothing moves by itself: change a database's `mqdb_version` with `PATCH /v1/databases/{id}`.

## Dead space

A database file does not shrink when documents are deleted, and the storage limit counts the file. mq-db can compact a file (`mq-db vacuum`, offline), but a database with a write-ahead log, which every Marquire database has so that it can be restored to a point in time, starts a new log timeline when it is compacted, and its earlier backups can then be restored only up to that point. Marquire does not do it for you; a safe compaction would stop the database, vacuum it, and take a new base backup before it serves again.

## MCP

`/mcp` is on whenever the service is, with no setting, and takes API tokens. Set `MARQUIRE_PUBLIC_URL` to let clients sign in with OAuth too. A reverse proxy in front has to pass the `Authorization` header, and `/.well-known/` and `/oauth/` to the service. See [MCP Server](../guides/mcp.md).

## Agents on other hosts

Run the control plane with `--no-agent` and `marquire agent` on each database host:

- Use mutual TLS. An agent's certificate name must be its `-id`.
- Give each agent a certificate for the data path (`--data-host`, `--data-cert`, `--data-key`), and give the control plane its CA (`--data-ca`). Without it a database listens only on its own host, and the gateway cannot query it.
- When upgrading, upgrade the control plane first, then the agents.

The [mTLS runbook](https://github.com/harehare/marquire/blob/main/docs/runbooks/mtls.md) has the commands.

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

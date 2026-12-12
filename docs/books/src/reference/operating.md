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
- [Decision records](https://github.com/harehare/marquire/tree/main/docs/adr)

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

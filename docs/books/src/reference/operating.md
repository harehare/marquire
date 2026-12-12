# Operating

[`deploy/compose`](https://github.com/harehare/marquire/tree/main/deploy/compose) runs Marquire with PostgreSQL and automatic HTTPS.

```sh
git clone https://github.com/harehare/marquire && cd marquire/deploy/compose
cp .env.example .env     # fill in the domain, secrets and SMTP
docker compose up -d --build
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

Marquire restarts its own background work after a panic, and counts each one in `marquire_supervisor_failures_total` ([runbook](https://github.com/harehare/marquire/blob/main/docs/runbooks/panics.md)). The process itself needs Docker or systemd to start it again; the [deployment guide](https://github.com/harehare/marquire/blob/main/docs/deployment.md) has a unit file for an agent. Neither notices a process that hangs, so monitor `/healthz` from outside.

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

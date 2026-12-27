<div align="center">
  <img src="internal/console/ui/public/logo.svg" width="96" height="96" alt="Marquire logo" />

  <h1>Marquire</h1>

**Serverless [mq-db](https://github.com/harehare/mq-db), managed.**

</div>

Sign up, create a token, create a database, upload Markdown, and query it with SQL. No servers to run.
Marquire takes its name from *quire*, a bundle of sheets: it keeps your bundles of Markdown for you.

> [!WARNING]
> Marquire is under active development and its API may change. The control plane, agent, gateway and web console work today.

<p align="center">
  <img src="docs/assets/demo.gif" width="960" alt="The web console: find the runbooks that lack a rollback with SQL, read one, follow its link and open a search match" />
</p>

## What it is for

Make a database for each project and share it with your team as that project's knowledge base.

- **For your AI assistants**: Claude Code and other MCP clients search and read it. Commit a `.mcp.json` and everyone on the project uses the same database, each with their own token.
- **For people**: search it in the web console or with `marquire search`.
- **For CI and scripts**: publish the docs on merge, then query them through the API, for example to fail a build when a runbook lacks a rollback.

Your Markdown stays in git; Marquire is where it is searched and queried. [Set it up](docs/books/src/guides/knowledge-base.md).

## Features

- **SQL over Markdown**: headings, paragraphs, lists, code and links are rows you can filter, join and count, with full-text search and optional search by meaning
- **Databases as a service**: create them by API, console or command line; an idle one stops and wakes on the next query
- **Team access**: organizations, roles, MFA, GitHub or Google sign-in, API tokens limited by scope and database
- **For AI assistants**: a built-in MCP server, read-only unless you ask for writing
- **Branches**: try a change on a copy, review it, merge it or undo the merge
- **Ways in**: web console, `marquire` CLI, TypeScript and Go clients, HTTP API, GitHub Actions without stored secrets
- **Operations**: backups, webhooks, query insights, Prometheus metrics, tamper-evident audit log

[All features](docs/books/src/reference/features.md)

## Quick start

Marquire is a single Go binary with no required configuration. You need Go, Node and, for real databases, [mq-db](https://github.com/harehare/mq-db) 0.5.0 or later.

```sh
cargo install mq-db
git clone https://github.com/harehare/marquire.git && cd marquire
make build               # bin/marquire
./bin/marquire serve --addr 127.0.0.1:8080
```

Then, in a second terminal in the same directory:

```sh
./bin/marquire signup -url http://127.0.0.1:8080 -email me@example.com
./bin/marquire mailbox          # the verification token is in the newest mail
./bin/marquire verify <token>
./bin/marquire db create docs
./bin/marquire upload docs ./notes      # every .md file below ./notes
./bin/marquire query docs "SELECT path FROM documents ORDER BY path"
```

The web console is at the same address. Without mq-db, a local run uses a fake provisioner: you can explore the API, but the databases are not real. State goes in `./marquire-data`.

More: [command line](docs/books/src/start/cli.md), [`curl`](docs/books/src/start/quick-start.md#the-same-with-curl), [every feature, tried locally](docs/books/src/development/try-locally.md).

## Clients

- Go: `import "github.com/harehare/marquire/client"`
- TypeScript (Node 20+, Deno, Bun, Workers, browsers; no dependencies): [`sdk/typescript`](sdk/typescript), published as `@marquire/client`

```ts
import { Marquire } from "@marquire/client";
const c = new Marquire({ baseUrl: "https://marquire.example.com", token });
const db = await c.createDatabase("notes");
await c.putDocument(db.id, "hello.md", "# Hello");
console.log(await c.sql(db.id, "SELECT path FROM documents"));
```

## Deploy

[deploy/vps](deploy/vps/) runs Marquire on one small server under systemd, serving HTTPS itself. The steps and a launch checklist are in [Deployment](docs/books/src/operations/deployment.md). `Dockerfile` builds an image with `marquire` and `mq-db`; keep `/data` on a volume. Every setting is in [configuration](docs/books/src/reference/configuration.md).

## Documentation

- [Landing page](docs/index.html) and [user guide](docs/books/src/SUMMARY.md) (build with `mdbook build -d ../book docs/books`)
- [Deployment](docs/books/src/operations/deployment.md): running Marquire for real users
- [Architecture](docs/books/src/development/architecture.md)
- [Console design system](docs/books/src/development/design-system.md)
- [HTTP API](api/openapi.yaml) (OpenAPI 3)
- [Runbooks](docs/books/src/operations/runbooks/index.md)

## Development

```sh
make generate                  # regenerate internal/api/gen from api/openapi.yaml
make test                      # all tests, with -race
make pg-up && make test-pg     # store contract tests on PostgreSQL (needs Docker)
make dev                       # a fixed address; MQDB=path picks another mq-db
make site                      # rebuild the landing page's stylesheet
make lint-js                   # oxlint for the console and the TypeScript SDK
make build && node scripts/demo/record.cjs   # record the README GIF again (see the script for what it needs)
```

- `internal/api/gen/` is generated. Write handlers in `internal/api/handler/`.
- `internal/store/` is the storage interface. `sqlstore` implements it for PostgreSQL and SQLite, and `storetest` holds the shared contract tests.
- Every API test response is validated against `api/openapi.yaml`.
- The web console is a React + TypeScript app in `internal/console/ui/`. `make console` builds it into `internal/console/web/`, which the binary embeds, so `make build` ends with one self-contained binary. `make console-dev` runs it with hot reload against `make dev`.

## Contributing

Issues and pull requests are welcome.

If Marquire is useful to you, you can [sponsor its development](https://github.com/sponsors/harehare).

## License

[MIT](LICENSE)

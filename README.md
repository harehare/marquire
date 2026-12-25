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
  <img src="docs/assets/demo.gif" width="960" alt="The web console: create a database, add documents, query them with SQL, save the query, follow a link between documents and open a search match" />
</p>

## What it is for

Make a database for each project and share it with your team as that project's knowledge base.

- **For your AI assistants**: Claude Code and other MCP clients search and read it. Commit a `.mcp.json` and everyone on the project uses the same database, each with their own token.
- **For people**: search it in the web console or with `marquire search`.
- **For CI and scripts**: publish the docs on merge, then query them through the API, for example to fail a build when a runbook lacks a rollback.

Your Markdown stays in git; Marquire is where it is searched and queried. [Set it up](docs/books/src/guides/knowledge-base.md).

## Features

- **Accounts and organizations**: sign-up with email verification, password reset, invitations by email, roles, TOTP multi-factor authentication, login rate limits, sign-in with GitHub or Google, an OpenID Connect provider of your own per organization (optionally required of members), a list of signed-in devices that you can sign out one by one
- **Scoped API tokens**: Reader, Writer, Admin and Monitor scopes, optionally limited to chosen databases
- **Databases as a service**: create, list and delete through an asynchronous, idempotent API (`202` plus an operation you can poll)
- **Scale to zero**: an idle database stops after `--idle-after` and wakes on the next query (marked by an `X-Marquire-Cold-Start: true` header)
- **Query gateway**: `POST /v1/databases/{id}/sql` is relayed to the database with per-organization isolation, concurrency limits and a circuit breaker
- **Web console**: a dashboard of databases, usage and recent activity; per-database overview, SQL editor with completion and highlighting, document list with tag filter and preview, connection snippets and backups; tokens, MFA (QR code) and organization settings
- **Usage and quotas**: monthly query counts, data returned, database size, per-plan limits; owners and admins get an email at 80% and 100% of the monthly query limit
- **GitHub Actions without stored secrets**: trust a repository for some databases and its workflows sign in with the identity GitHub vouches for: `marquire ci add owner/repo -db myproject` ([guide](docs/books/src/guides/tokens.md#github-actions-without-a-stored-secret))
- **Review before merging**: a database can require that another member approves a branch before it is merged, and take no direct write ([guide](docs/books/src/guides/branches.md#review-before-merging))
- **Merge and reset a branch**: publish a branch's documents on the database it was made from, by document path (a conflict merges nothing and names the paths), undo that merge, and take the branch back to the source: `marquire db merge`, `db revert`, `db reset`, the API, the SDKs and the console ([guide](docs/books/src/guides/branches.md#merge-a-branch-and-reset-it))
- **Protected databases**: refuse every direct write and deletion, so a database only changes by merging a branch that was looked at first ([guide](docs/books/src/guides/branches.md#protect-a-database))
- **Query insights**: what each database was asked, grouped by the shape of the statement (values removed): runs, errors, total and slowest time, in the console, `marquire db insights`, the API and the SDKs; also exported to OpenTelemetry ([guide](docs/books/src/guides/insights.md))
- **Search by meaning**: optional, per database, with an embeddings API you choose, such as a local Ollama ([guide](docs/books/src/guides/knowledge-base.md#search))
- **Search log**: see what people and assistants search for and what finds nothing, for the databases where you turn it on ([guide](docs/books/src/guides/insights.md#what-people-search-for))
- **Load testing**: `marquire loadtest` reports throughput and latency percentiles, closed or open loop ([runbook](docs/runbooks/load-test.md))
- **Account deletion**: from the console's account page, `POST /v1/me/delete`, or the SDKs
- **API reference**: served by the service itself at `/api` (and the OpenAPI document at `/v1/openapi.yaml`), with no sign-in
- **Operations**: Prometheus metrics, a tamper-evident audit log, a synthetic probe, runbooks, and mTLS between the control plane and agents
- **Status and administration**: a public status page (`/status`) and an operator console (organizations, plan changes, failed operations) for people who run the service
- **Webhooks**: signed, retried event deliveries (operation finished or failed, member joined) with SSRF protection; `marquire webhook`, `@marquire/client` and the Go client manage them
- **MCP server**: the service's own `/mcp` endpoint (sign in with OAuth, or use an API token) lets Claude Code and other MCP clients search and read your databases (read-only unless you ask for writing)

## Quick start

Marquire is a single Go binary and runs with no configuration. State (SQLite, a file mailbox, generated secrets) goes in `./marquire-data`, and it listens on a free port.

```sh
make build               # bin/marquire (about 18 MB, no cgo)
./bin/marquire serve     # {"addr":"127.0.0.1:62735","event":"listening"}
```

Open the printed address in a browser. The console covers sign-up, email verification, databases, tokens, organizations and MFA. Verification emails are written to the file mailbox: read them with `./bin/marquire mailbox`.

If `mq-db` (0.5.0, or a source build with the same features) is on your `PATH`, Marquire runs real databases with it. If not, a local run (loopback address, SQLite, no public URL, in-process agent) falls back to a fake provisioner, so you can still explore the API; any other setup stops with an error.

The same flow with `curl`:

```sh
ADDR=127.0.0.1:62735

# 1. Sign up. This creates the user and a first organization.
#    Keep token.secret from the response as TOKEN.
curl -s -X POST $ADDR/v1/signup -H 'content-type: application/json' \
  -d '{"email":"me@example.com","password":"a long enough pass"}'

# 2. Verify the email. Changes return 403 until you do.
./bin/marquire mailbox            # note the 26-character token in the newest mail
curl -s -X POST $ADDR/v1/verify-email -H 'content-type: application/json' -d '{"token":"..."}'

# 3. Create a database (202 plus an operation). It goes from creating to active within seconds.
curl -s -X POST $ADDR/v1/databases -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -H 'Idempotency-Key: first-0001' -d '{"name":"docs"}'

# 4. Add a document, then query it. An idle database is woken for the query, so the first one is slower.
curl -s -X PUT $ADDR/v1/databases/$DB_ID/documents -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -d '{"path":"hello.md","content":"# Hello\n\nWorld"}'
curl -s -X POST $ADDR/v1/databases/$DB_ID/sql -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -d '{"query":"SELECT path FROM documents"}'
```

## Command line and Go client

The same binary is a client for a running service. It saves the URL and a token in your user config directory (override with `MARQUIRE_URL` and `MARQUIRE_TOKEN`).

```sh
marquire signup -url http://127.0.0.1:62735 -email me@example.com   # or: login
marquire db create docs
marquire upload docs ./notes                  # every .md file below ./notes; -n lists without uploading
marquire upload -prune docs ./notes           # and delete the documents ./notes no longer holds
marquire query docs "SELECT path FROM documents LIMIT 10"
marquire token create -name ci -scope db:read -db docs -days 30
marquire session ls                           # where you are signed in; rm <id> | rm-others to sign out
marquire backup create docs
marquire db branch docs pr-142 -ttl 72h     # a copy that deletes itself; db detach <branch> keeps it
marquire db merge pr-142                     # publish a branch on its source; db reset takes it back
marquire db diff docs pr-142                 # which documents the branch changed
marquire db metrics docs -range 24h          # CPU, memory and store size over time
marquire db compact docs                     # reclaim dead space (stops the database while it runs)
marquire backup download docs <backup-id>   # a gzipped copy that mq-db restore reads
marquire invite create teammate@example.com -role member   # they accept with: marquire invite accept <token>
marquire password reset -url http://127.0.0.1:62735 -email me@example.com
marquire help                                 # all commands
```

The password is read from a prompt, from `MARQUIRE_PASSWORD`, or from stdin. To call the API from code:

- Go: `import "github.com/harehare/marquire/client"`
- TypeScript (Node 20+, Deno, Bun, Workers, browsers; no dependencies): [`sdk/typescript`](sdk/typescript), published as `@marquire/client`

```ts
import { Marquire } from "@marquire/client";
const c = new Marquire({ baseUrl: "https://marquire.example.com", token });
const db = await c.createDatabase("notes");
await c.putDocument(db.id, "hello.md", "# Hello");
console.log(await c.sql(db.id, "SELECT path FROM documents"));
```

## Configuration

Every setting is a flag or an environment variable.

| Flag / environment variable | Default | Meaning |
| --- | --- | --- |
| `--data` / `MARQUIRE_DATA_DIR` | `./marquire-data` | Data, mailbox and the `pepper` secret |
| `--addr` / `MARQUIRE_ADDR` | `127.0.0.1:0` | Listen address. `:0` picks a free port |
| `--db` / `MARQUIRE_DB_URL` | `sqlite:<data>/marquire.db` | `sqlite:<path>` or `postgres://...` |
| `--mail` / `MARQUIRE_MAIL_URL` | `file:<data>/mailbox` | `file:<dir>`, `smtp://user:pass@host:587?from=a@b`, `https://<token>@host/path?from=a@b` or `discard:` |
| `--provisioner` / `MARQUIRE_PROVISIONER_URL` | `agent:`; `fake:<data>/plane` for a local run without mq-db | The layer that actually creates databases |
| `--mqdb-bin` / `MARQUIRE_MQDB_BIN` | `mq-db` on `PATH` | The mq-db the agent runs. Its version is the default for new databases |
| `--idle-after` / `MARQUIRE_IDLE_AFTER` | `5m` | Scale a database to zero after this long without queries |
| `--no-agent` / `MARQUIRE_NO_AGENT=1` | agent runs in-process | Leave the work to a `marquire agent` on another host |
| `--agent-cert-any-name` / `MARQUIRE_AGENT_CERT_ANY_NAME=1` | off | With mutual TLS, accept an agent certificate whose name is not the agent's `-id`. Any agent can then speak for another |
| `--data-ca` / `MARQUIRE_DATA_CA` | system CAs | CA that issued the certificates of databases on other hosts ([runbook](docs/runbooks/mtls.md)) |
| `MARQUIRE_AGENT_TOKEN` | generated in `<data>/agent-token` | Agent authentication. Give the same value to a remote agent |
| `--plans-file` / `MARQUIRE_PLANS_FILE` | none | JSON file that adds plans, or changes `free` and `pro` ([deployment](docs/deployment.md#plans-and-limits)) |
| `--db-memory` / `MARQUIRE_DB_MEMORY` | `1GiB` | Most memory a database may use where its plan sets none, such as `512MiB`. Above it the process is killed and restarted. Needs Linux with cgroup v2 and `Delegate=yes` (see [deployment](docs/deployment.md#limits-on-each-database)) |
| `--db-cpus` / `MARQUIRE_DB_CPUS` | `1` | Most CPU cores a database may use where its plan sets none |
| `--min-free-disk` / `MARQUIRE_MIN_FREE_DISK` | `1GiB` | Take no writes for the databases of a host with less free space than this; reading and deleting go on. `0` turns it off |
| `--workers` / `MARQUIRE_WORKERS` | `2` | Concurrent operations. A negative value turns job execution off |
| `--trusted-proxies` / `MARQUIRE_TRUSTED_PROXIES` | none | CIDRs of reverse proxies whose `X-Forwarded-For` is trusted for rate limits |
| `--webhook-allow-private` / `MARQUIRE_WEBHOOK_ALLOW_PRIVATE` | off | development only: let webhooks use http and private addresses |
| `--public-url` / `MARQUIRE_PUBLIC_URL` | none | The address browsers use, such as `https://marquire.example.com`. Needed to sign in with GitHub or Google |
| `--status-url` / `MARQUIRE_STATUS_URL` | none | A status page hosted elsewhere. The console links to it instead of its own `/status`, which is down when the service is |
| `--backup-url` / `MARQUIRE_BACKUP_URL` | none | Also copy backups here: `file:<dir>`, `s3://bucket/prefix` or `rclone:remote:path`. Set it on the host that runs the agent. Needed to replicate databases: a database with `config.replicated` has a base copy and its log sent there every `MARQUIRE_ARCHIVE_EVERY` (1 minute) |
| `--embed-url` / `MARQUIRE_EMBED_URL` | none | An OpenAI-compatible API (`/embeddings` is added), such as `http://localhost:11434/v1` for Ollama. Lets databases turn on search by meaning, which sends their documents there |
| `--embed-model` / `MARQUIRE_EMBED_MODEL` | none | The model to use. Needed with `--embed-url` |
| `MARQUIRE_EMBED_API_KEY`, `MARQUIRE_EMBED_DIMENSIONS` | none | The API's key, and a vector size for models that can shorten theirs |
| `MARQUIRE_OAUTH_GITHUB_CLIENT_ID`, `MARQUIRE_OAUTH_GITHUB_CLIENT_SECRET` | off | Enable "Continue with GitHub". Set both, or neither. See [deployment](docs/deployment.md#sign-in-with-github-or-google) |
| `MARQUIRE_OAUTH_GOOGLE_CLIENT_ID`, `MARQUIRE_OAUTH_GOOGLE_CLIENT_SECRET` | off | Enable "Continue with Google" |
| `MARQUIRE_TOKEN_PEPPER` | generated in `<data>/pepper` | Key for token hashes and the seal around stored secrets |
| `MARQUIRE_TOKEN_PEPPER_PREVIOUS` | none | Peppers being retired, comma-separated; see [rotating the pepper](docs/runbooks/rotate-pepper.md) |

The database and the mailer are chosen by URL scheme. A new implementation is a package that calls `Register`.

## Deploy

[deploy/vps](deploy/vps/) runs Marquire on one small server under systemd, serving HTTPS itself. The steps and a launch checklist are in [docs/deployment.md](docs/deployment.md). `Dockerfile` builds an image with `marquire` and `mq-db`; keep `/data` on a volume.

## Try it locally

| Feature | How to see it |
| --- | --- |
| Sign-up and email verification | The steps above. Read mail with `./bin/marquire mailbox` |
| Login rate limit | Send 6 wrong passwords to `POST /v1/login`: `429` with `Retry-After` |
| Organizations, members, roles | `POST /v1/orgs` and `POST /v1/orgs/{id}/members` (the member must have signed up) |
| Plan limits (free: 3 databases, 5 backups per database, 20 tokens, 3 members) | Create a 4th database: `403 quota-exceeded`. `GET /v1/me` shows usage |
| MFA (TOTP) | `POST /v1/mfa/totp/setup`, add the `otpauth_uri` to an authenticator, `confirm`, keep the recovery codes. Logins then need `mfa_code` |
| Database lifecycle | Create a database, then poll `GET /v1/operations/{id}` (`step`, `progress`). Deleting frees the name. Files live in `marquire-data/agent/<id>/` |
| Scale to zero and cold start | Start with `--idle-after 10s`, query, wait 10 s (the `mq-db` process disappears), query again: it succeeds with `X-Marquire-Cold-Start: true` |
| Console queries | Sign in at `/`, open a database, run SQL under **Query** (`mq()` is available inside SQL) |
| Tenant isolation | Query a database ID with another organization's token: `404` |
| Usage and quotas | `GET /v1/usage` or the console. Free allows 10,000 queries a month, then `403 quota-exceeded` |
| Metrics | `curl -H "Authorization: Bearer $(cat marquire-data/metrics-token)" <addr>/metrics` |
| Audit log integrity | `./bin/marquire audit verify`. `audit anchor --anchors FILE` records the head, and `verify --anchors FILE` also detects truncation |
| Synthetic monitoring | `./bin/marquire probe --url http://<addr> --token-file <file>` prints create, query and delete timings as JSON |
| Agent mTLS | `marquire pki init/issue`, then `serve --tls-cert --tls-key --agent-client-ca` and `agent -tls-ca -client-cert -client-key` ([runbook](docs/runbooks/mtls.md)) |
| Store outage, overload, failures | `go test ./internal/gateway ./internal/jobs`: failure injection, clock control, workers dying mid-job |
| Runbooks | `docs/runbooks/` |

## Documentation

- [Landing page](docs/index.html) and [user guide](docs/books/src/SUMMARY.md) (build with `mdbook build -d ../book docs/books`)
- [Deployment](docs/deployment.md): running Marquire for real users
- [Architecture](docs/architecture.md)
- [Console design system](docs/design-system.md)
- [HTTP API](api/openapi.yaml) (OpenAPI 3)
- [Runbooks](docs/runbooks/)

## Development

```sh
make generate                  # regenerate internal/api/gen from api/openapi.yaml
make test                      # all tests, with -race
make pg-up && make test-pg     # store contract tests on PostgreSQL (needs Docker)
make dev                       # a fixed address; MQDB=path picks another mq-db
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

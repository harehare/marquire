# Configuration

Every setting is a flag or an environment variable.

| Flag / environment variable | Default | Meaning |
| --- | --- | --- |
| `--data` / `MARQUIRE_DATA_DIR` | `./marquire-data` | Data, mailbox and the `pepper` secret |
| `--addr` / `MARQUIRE_ADDR` | `127.0.0.1:0` | Listen address. `:0` picks a free port |
| `--db` / `MARQUIRE_DB_URL` | `sqlite:<data>/marquire.db` | `sqlite:<path>` or `postgres://...`. PostgreSQL gets at most 20 connections from each process; `?pool_max_conns=N` in the URL changes that |
| `--mail` / `MARQUIRE_MAIL_URL` | `file:<data>/mailbox` | `file:<dir>`, `smtp://user:pass@host:587?from=a@b`, `https://<token>@host/path?from=a@b` or `discard:` |
| `--provisioner` / `MARQUIRE_PROVISIONER_URL` | `agent:`; `fake:<data>/plane` for a local run without mq-db | The layer that actually creates databases |
| `--mqdb-bin` / `MARQUIRE_MQDB_BIN` | `mq-db` on `PATH` | The mq-db the agent runs. Its version is the default for new databases |
| `--idle-after` / `MARQUIRE_IDLE_AFTER` | `5m` | Scale a database to zero after this long without queries |
| `--audit-days` / `MARQUIRE_AUDIT_DAYS` | `0` (keep all) | Remove audit log entries older than this many days, once a day. `marquire audit verify` still checks the rest ([operating](operating.md#audit-log-retention)) |
| `--auto-upgrade` / `MARQUIRE_AUTO_UPGRADE=1` | off | Move databases to the mq-db version new ones get (`MARQUIRE_MQDB_VERSION`, or the agent's), without anyone having to change them. See [upgrading mq-db](operating.md#upgrading-mq-db) |
| `--role` / `MARQUIRE_ROLE` | `all` | Which part of the service to be: `all`, `gateway` (queries and documents) or `control` (the rest). See [deployment](https://github.com/harehare/marquire/blob/main/docs/deployment.md#gateways-apart-from-the-control-plane) |
| `--no-agent` / `MARQUIRE_NO_AGENT=1` | agent runs in-process | Leave the work to a `marquire agent` on another host |
| `--agent-cert-any-name` / `MARQUIRE_AGENT_CERT_ANY_NAME=1` | off | With mutual TLS, accept an agent certificate whose name is not the agent's `-id`. Any agent can then speak for another |
| `--data-ca` / `MARQUIRE_DATA_CA` | system CAs | CA that issued the certificates of databases on other hosts |
| `MARQUIRE_AGENT_TOKEN` | generated in `<data>/agent-token` | Agent authentication. Give the same value to a remote agent |
| `--plans-file` / `MARQUIRE_PLANS_FILE` | none | JSON file that adds plans, or changes `free` and `pro` ([deployment](https://github.com/harehare/marquire/blob/main/docs/deployment.md#plans-and-limits)) |
| `--db-memory` / `MARQUIRE_DB_MEMORY` | `1GiB` | Most memory a database may use where its plan sets none, such as `512MiB`. Above it the process is killed and restarted. Needs Linux with cgroup v2 and `Delegate=yes` (see [deployment](https://github.com/harehare/marquire/blob/main/docs/deployment.md#limits-on-each-database)) |
| `--db-cpus` / `MARQUIRE_DB_CPUS` | `1` | Most CPU cores a database may use where its plan sets none |
| `--min-free-disk` / `MARQUIRE_MIN_FREE_DISK` | `1GiB` | Take no writes for the databases of a host with less free space than this; reading and deleting go on. `0` turns it off |
| `--workers` / `MARQUIRE_WORKERS` | `2` | Concurrent operations. A negative value turns job execution off |
| `--trusted-proxies` / `MARQUIRE_TRUSTED_PROXIES` | none | CIDRs of reverse proxies whose `X-Forwarded-For` is trusted for rate limits and IP allowlists |
| `--webhook-allow-private` / `MARQUIRE_WEBHOOK_ALLOW_PRIVATE` | off | development only: let webhooks use http and private addresses |
| `--public-url` / `MARQUIRE_PUBLIC_URL` | none | The address browsers use, such as `https://marquire.example.com`. Needed to sign in with GitHub or Google, for MCP clients to sign in with OAuth, and for [CI trusts](../guides/tokens.md#github-actions-without-a-stored-secret) |
| `--status-url` / `MARQUIRE_STATUS_URL` | none | A status page hosted elsewhere. The console links to it instead of its own `/status`, which is down when the service is |
| `--embed-url` / `MARQUIRE_EMBED_URL` | none | An OpenAI-compatible API (`/embeddings` is added), such as `http://localhost:11434/v1` for Ollama. Lets databases turn on search by meaning, which sends their documents there |
| `--embed-model` / `MARQUIRE_EMBED_MODEL` | none | The model to use. Needed with `--embed-url` |
| `MARQUIRE_EMBED_API_KEY`, `MARQUIRE_EMBED_DIMENSIONS` | none | The API's key, and a vector size for models that can shorten theirs |
| `--tls-domain` / `MARQUIRE_TLS_DOMAIN` | none | Also serve this name on 443 and 80, with a certificate from Let's Encrypt. For one server without a proxy (`deploy/vps`) |
| `--backup-url` / `MARQUIRE_BACKUP_URL` | none | Also copy backups here: `file:<dir>`, `s3://bucket/prefix` or `rclone:remote:path`. Set it on the host that runs the agent. Needed to replicate databases: a database with `config.replicated` has a base copy and its log sent there every `MARQUIRE_ARCHIVE_EVERY` (1 minute). A service with a public address that has none logs a warning at every start: backups on the same disk as the databases are lost with it |
| `MARQUIRE_OAUTH_GITHUB_CLIENT_ID`, `MARQUIRE_OAUTH_GITHUB_CLIENT_SECRET` | off | Enable "Continue with GitHub". Set both, or neither. See [deployment](https://github.com/harehare/marquire/blob/main/docs/deployment.md#sign-in-with-github-or-google) |
| `MARQUIRE_OAUTH_GOOGLE_CLIENT_ID`, `MARQUIRE_OAUTH_GOOGLE_CLIENT_SECRET` | off | Enable "Continue with Google" |
| `MARQUIRE_TOKEN_PEPPER` | generated in `<data>/pepper` | Key for token hashes and the seal around stored secrets |
| `MARQUIRE_TOKEN_PEPPER_PREVIOUS` | none | Peppers being retired, comma-separated; see [rotating the pepper](https://github.com/harehare/marquire/blob/main/docs/runbooks/rotate-pepper.md) |

The database and the mailer are chosen by URL scheme. A new implementation is a package that calls `Register`.

## Search by meaning

With Ollama on the same host, no document leaves it:

```sh
ollama pull nomic-embed-text
marquire serve --embed-url http://localhost:11434/v1 --embed-model nomic-embed-text
```

Each database turns it on for itself (`marquire db semantic-search <db> on`). When the control plane and the gateways are separate processes, give all of them the same settings. After a change of model or size, each database makes its vectors again at its next search. An API that charges by use is paid by the operator: no plan limits it.

# ADR-0011: One Go binary, with infrastructure chosen by URL

- Decision: the whole service is one binary, `marquire`. Subcommands include `serve`, `agent`, `pki`, `audit`, `probe`, `mailbox`, `healthcheck` and `version`. The worker, agent and gateway run inside `serve` (all in one), and the agent can run separately (`marquire agent`).
- It starts with zero configuration: `marquire serve` alone uses SQLite, a file mailbox and a secret generated into the data directory (`pepper`, mode 0600), and listens on a free port (the real address is printed to stdout as JSON).
- One executable holds the API, the OpenAPI document and the migrations. It builds with `CGO_ENABLED=0` (SQLite is `modernc.org/sqlite`), at about 18 MB.
- **Infrastructure sits behind interfaces and is selected by URL scheme:**

  | Part | Interface | Setting | Implementations today |
  | --- | --- | --- | --- |
  | Records | `store.Store` | `MARQUIRE_DB_URL` | `sqlite:`, `postgres://` |
  | Mail | `mail.Mailer` | `MARQUIRE_MAIL_URL` | `file:`, `smtp://`, `discard:` |
  | Rate limiting | `handler.RateLimiter` | `Config.NewLimiter` | memory |
  | Clock | `handler.Config.Now` | (tests) | real time |

  A new implementation is a package that calls `store.Register` or `mail.Register` from `init` and is blank-imported. Handlers know no concrete types. `internal/app` is the only place that picks concrete implementations.
- Dependency direction: `handler` depends on the store and mail interfaces, and `app` depends on the concrete implementations. Handler tests plug in a failing mailer and an always-refusing limiter.
- Limit: mq-db is a separate Rust executable and cannot be embedded in the Go binary. The agent starts `mq-db` from `PATH` or a configured path. The container image ships both ([deployment](../deployment.md)).

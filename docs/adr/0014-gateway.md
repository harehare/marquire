# ADR-0014: The gateway (stage 4)

## Decisions
- The data-plane entry points are `POST /v1/databases/{id}/sql`. The body goes to mq-db's `/sql` unchanged (up to 1 MiB). Authentication uses the same tokens as the API (the `Authenticator` is shared). The required scope is `db:read` (`db:write` for document writes).
- **A database of another tenant gives the same 404 as a missing one.** If the database is not `active`, 409.
- **Key swap**: the caller's `Authorization`, `Api-Key`, `Cookie` and `X-Forwarded-*` headers are not passed upstream. The gateway attaches the instance key. Users never see it.
- **Scale to zero**: a database with no requests for `IdleAfter` (default 5 minutes, `--idle-after`) gets `run=stopped` from the gateway. A database with a request in flight is not stopped. The agent does the stopping.
- **Cold start**: if `run` is not `running` or `phase` is not `running`, the gateway sets `run=running` and waits up to `ColdStartTimeout` (30 seconds). A successful response carries `X-Marquire-Cold-Start: true`. If time runs out: `503` with `Retry-After` (problem type `cold-start-timeout`). If the upstream cannot be reached: `503 upstream-unavailable`.
- The time of the last request is written to the store at most once every 2 seconds per database.

## Writes and key tiers (added later)
- Instances run with `--writable`. **The gateway picks the key by the caller's scope**: `db:admin` uses the instance key (all scopes), `db:write` uses a **writer** key (`read`, `write`, `documents`), and anything else (`db:read`) uses a **reader** key (`read`). The writer and reader keys are derived from the instance key with HMAC-SHA256 (`datakey.Derive`). The agent and the gateway compute them separately, so no extra secret is stored.
- The agent writes only the **hashes** of the instance key and the derived keys to `<instance>/keys.json` and starts mq-db with `--keys-file` (the file sits outside `files/`, mode 0600, and `MQ_DB_API_KEY` is not passed). A `monitor` key (`metrics` only) is derived too ([ADR-0020](0020-key-rotation.md)). Because mq-db rejects what a key may not do, the gateway does not parse SQL. DDL (`CREATE`, `DROP`, `ALTER`, and any statement it cannot recognize) needs the `schema` scope, which means `db:admin` only.
- **Behavior change**: `db:write` used to allow `CREATE TABLE` and `DROP TABLE`; now `db:admin` is required. Row and document writes still need `db:write`.
- History, honestly: when instances first became `--writable`, the gateway used one key for everyone, so **a token with only `db:read` could run `INSERT`, `DELETE` and `DROP TABLE`** (reproduced against a real mq-db and fixed by separating keys). The test `TestRealMqdbReadOnlyTokenCannotWrite` guards against a regression (three tiers: reader, writer, admin).
- Document writes: `PUT /v1/databases/{id}/documents` (`{"path","content"}`) and `DELETE /v1/databases/{id}/documents?path=`. They need `db:write`. Only this path goes upstream, and DELETE drops every query parameter except `path`.
- **`/mq` is not exposed** (it was until 2026-12-10). mq-db removed it after 0.4.2 because it read files at document paths instead of stored blocks. Released 0.4.2 instances still have the route, so the agent keeps starting mq-db in an **empty directory** (`<instance>/files`). The SQL `mq()` function runs mq programs over stored content.

## Not covered
- **Static stability was partly built in stage 7 ([ADR-0017](0017-resilience.md)): if the store fails, queries to databases seen running in the last 10 minutes continue. Running the gateway as a separate process is not built.** The gateway reads the control plane's store directly in the same process, so the design's "signed routing table cache" is for when the gateway is split out.
- Write limits (a document is limited to 1 MiB per request, and there is no API to write several documents atomically). Document writes count as queries (against the monthly limit).
- Rate and concurrency limits of the gateway's own beyond those in ADR-0017 (`--rate-limit` can be passed to mq-db).
- The gateway endpoints are not in the OpenAPI document (the body passes through in mq-db's shape). This ADR and the README are the specification.

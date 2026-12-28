# HTTP API and Clients

Every running service serves its API reference at `/api` and the OpenAPI document at `/v1/openapi.yaml`, with no sign-in. Each operation has an example for curl, JavaScript and Python. Press `/` to search. If you are signed in to the console in the same tab, **Try it** sends the operations that only read, as you.

```sh
curl -s -X POST $URL/v1/databases -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -H 'Idempotency-Key: first-0001' -d '{"name":"docs"}'

curl -s -X PUT $URL/v1/databases/$DB_ID/documents -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -d '{"path":"hello.md","content":"# Hello\n\nWorld"}'

curl -s -X POST $URL/v1/databases/$DB_ID/sql -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -d '{"query":"SELECT path FROM documents"}'
```

- `GET /v1/databases/{id}/documents` lists documents by path (`prefix`, `limit`, and `after` with the `next_after` of the page before), and `GET /v1/databases/{id}/documents/content?path=hello.md` reads one as Markdown. The text is rebuilt from blocks, so it is not the file byte for byte. Emphasis and links are kept by an mq-db newer than 0.5.1.
- `POST /v1/databases/{id}/search` finds blocks by the words in them, best match first: `{"query": "rollback", "limit": 20}`.
- `POST /v1/search` does that in every database the token can use, five matches from each. Branches are left out, and databases that are not running are named in `skipped`, unless you send `"wake": true`; `database_ids` picks some. Each database searched counts as a query.
- `POST /v1/databases/{id}/sql/batch` runs up to 50 statements in one request (see below).
- `X-Marquire-Read-Only: true` on `/sql`, `/sql/batch` or `/sql/transaction` makes the database refuse any statement that would change something, even if the token could. Use it for SQL you did not write. The clients take it as `readOnly` (TypeScript), `read_only` (Python) and `SQLReadOnly` (Go).
- Long-running work returns `202` with an operation to poll at `GET /v1/operations/{id}`.
- Creating requests need an `Idempotency-Key`.
- Errors are `application/problem+json`; `detail` says what went wrong. When the database refuses a statement (bad SQL, an unknown table), `detail` is its message, also given as `error`.

- SQL answers carry `Server-Timing: db;dur=1.5`: the milliseconds the database took, without the way to and from you.
- An answer over 32 MiB is refused with `413`. Read a large result in pages, in a fixed order: `SELECT path FROM documents ORDER BY path LIMIT 1000 OFFSET 2000`. Each page counts as a query, and documents changed between pages can shift what they hold.

## TypeScript

`@marquire/client` (in `sdk/typescript`) has no dependencies and runs on Node 20+, Deno, Bun, Workers and browsers.

```ts
import { Marquire } from "@marquire/client";

const c = new Marquire({ baseUrl: "https://marquire.example.com", token });
const db = await c.createDatabase("notes");
await c.putDocument(db.id, "hello.md", "# Hello");
console.log(await c.sql(db.id, "SELECT path FROM documents"));
```

## Go

```go
import "github.com/harehare/marquire/client"

c := client.New("https://marquire.example.com", token)
db, err := c.CreateDatabase(ctx, "notes")
// handle err
err = c.PutDocument(ctx, db.ID, "hello.md", "# Hello")
rows, err := c.SQL(ctx, db.ID, "SELECT path FROM documents")
```

## Python

`sdk/python` is a client with no dependencies (the standard library only), for scripts and notebooks.

```python
from marquire import Marquire

c = Marquire("https://marquire.example.com", token)
db = c.create_database("notes")                       # waits until it is ready
c.put_document(db["id"], "hello.md", "# Hello")
print(c.sql(db["id"], "SELECT path FROM documents"))

pr = c.branch(db["id"], "pr-142", ttl_seconds=3 * 86400)   # a copy that deletes itself
c.wake(db["id"])                                            # start it before a burst of queries
c.wake_and_wait(db["id"], print)                           # or wait until it serves queries, showing the phase
c.insights(db["id"], sort="count", limit=10)                # what it was asked, by statement shape
c.detach(pr["id"])                                          # keep a branch: it becomes a database of its own
```

## Several statements in one request

Each request to the data path goes through the gateway, so a run of small statements spends its time on round trips. `POST /v1/databases/{id}/sql/batch` runs up to 50 in order:

```sh
curl -s -X POST $URL/v1/databases/$DB_ID/sql/batch -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' \
  -d '{"queries": ["SELECT count(*) FROM documents", "SELECT path FROM documents LIMIT 5"]}'
# {"results":[{"status":200,"body":{...}},{"status":200,"body":{...}}],"completed":2}
```

- It is **not a transaction**: mq-db has none, so statements that worked before a failure stay done.
- A statement that fails (the database answered 4xx) ends the batch (`"stopped": "error"`) unless the request has `"continue_on_error": true`. Its answer is the last in `results`.
- Every statement is a query for the monthly allowance and the usage report. If the allowance runs out partway, the batch ends with `"stopped": "quota"`.
- Statements run with the key the token's scopes allow: a `db:read` token cannot write, in a batch or out of it. All answers together may be 8 MiB; a larger one is refused with `413`.
- A database that is starting answers `503` with `Retry-After`, as for `/sql`.

# HTTP API and Clients

Every running service serves its API reference at `/api` and the OpenAPI document at `/v1/openapi.yaml`, with no sign-in.

```sh
curl -s -X POST $URL/v1/databases -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -H 'Idempotency-Key: first-0001' -d '{"name":"docs"}'

curl -s -X PUT $URL/v1/databases/$DB_ID/documents -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -d '{"path":"hello.md","content":"# Hello\n\nWorld"}'

curl -s -X POST $URL/v1/databases/$DB_ID/sql -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' -d '{"query":"SELECT path FROM documents"}'
```

- Long-running work returns `202` with an operation to poll at `GET /v1/operations/{id}`.
- Creating requests need an `Idempotency-Key`.
- Errors are `application/problem+json` with a `trace_id`.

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

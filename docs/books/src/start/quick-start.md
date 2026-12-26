# Quick Start

## Start the service

```sh
./bin/marquire serve --addr 127.0.0.1:8080
```

State (SQLite, a file mailbox, generated secrets) goes in `./marquire-data`. Without `--addr` it picks a free port and prints it. The web console is at the same address.

## Sign up and verify

The commands below write `marquire` for `./bin/marquire`.

Run these in a second terminal, in the same directory.

```sh
marquire signup -url http://127.0.0.1:8080 -email me@example.com
marquire mailbox    # the verification token is in the newest mail
marquire verify <token>
```

Changes return `403` until the address is verified.

## Create, upload, query

```sh
marquire db create docs
marquire upload docs ./notes
marquire query docs "SELECT path FROM documents ORDER BY path"
marquire search docs rollback
```

An idle database stops after `--idle-after` (5 minutes by default). The next query wakes it, and the response carries `X-Marquire-Cold-Start: true`.

## The same with `curl`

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

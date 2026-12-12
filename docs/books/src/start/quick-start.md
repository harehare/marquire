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
curl -s -X POST http://127.0.0.1:8080/v1/verify-email \
  -H 'content-type: application/json' -d '{"token":"..."}'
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

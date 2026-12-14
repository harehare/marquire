# Install

## From source

You need Go (see `go.mod` for the version).

```sh
git clone https://github.com/harehare/marquire.git
cd marquire
make build          # bin/marquire, no cgo
```

## mq-db

Marquire runs each database with [mq-db](https://github.com/harehare/mq-db) 0.5.0 or later (or a source build with the same features):

```sh
cargo install mq-db
```

If `mq-db` is not on your `PATH`, `marquire serve` falls back to a local fake provisioner. You can explore the API, but databases are not real.

## Docker

`Dockerfile` builds an image with `marquire` and `mq-db`. See [Operating](../reference/operating.md) to run it on a server.

# ADR-0013: The agent and the data plane (stage 4)

## Decisions
- **The agent pulls.** The control plane never connects out. The agent long-polls `GET /agent/v1/instances` (ETag, up to 30 seconds) for its work list and POSTs `claim` and `report`. Agents can sit behind a firewall, and the control plane does not need to know their addresses.
- **The desired state is the `instances` table.** Jobs (the `agent:` provisioner) write it with `PutInstance`. The agent's reports (`phase`, `observed_generation`, `addr`, `message`) go into the same row. A job watches the report and moves `creating` to `active`. A job's `Ready(id, generation)` returns **the generation the agent reported as applied**, which becomes `observed_generation`.
- **`run` is the desired run state**: `running`, `stopped` (scale to zero) or `absent` (delete). There is no way back from `absent`.
- **An instance has one owning agent**: the first to `claim` it. Other agents cannot touch it (`409`).
- **What the agent does**: one goroutine per instance drives it to the desired state. It starts `mq-db serve` (on a free port, waiting for `/health/ready`) and matches the desired `run` and spec (version, config, keys). If only the generation moved (a rename, for example) it does not restart. When the process dies it reports the reason (the tail of its output) and restarts with backoff. It stops with SIGTERM and kills after a deadline. When the agent itself stops, its children stop. At startup it stops any `mq-db` a previous agent left behind (using the pid file and checking the program name).
- **Instance keys**: a random API key per database, passed to `mq-db` in the **environment variable `MQ_DB_API_KEY`** (command lines are visible to other users). The child's environment is minimal (`PATH`, `HOME`, the key), so the agent's token is never passed. The key is stored sealed (AES-GCM derived from the pepper). Keys in error messages become `[redacted]`. Later work replaced this with a keys file ([ADR-0020](0020-key-rotation.md)).
- **Versions**: an agent can run only the `mq-db` versions it has (`--version`). Asked for a version it lacks, it reports `failed`.
- **Together or apart**: `marquire serve` runs an agent in the same process (connecting to its own HTTP). `--no-agent` plus `marquire agent --cp URL` moves it to another host. The token comes from an environment variable or a file (a flag would show in `ps`).

## Status of what this ADR originally listed as missing
- **mTLS** now exists ([ADR-0017](0017-resilience.md)). Without it, the agent's shared bearer token and the keys travel over plain HTTP, so use it only on one host or inside a TLS-terminating path. The gateway reaches `mq-db` over TLS when the agent is on another host ([ADR-0017](0017-resilience.md)).
- **Agent liveness detection** exists ([ADR-0015](0015-observability.md)).
- **Resource limits** (memory, disk, concurrent queries) are still missing, because mq-db has none (G12).
- **Backups**: the agent runs `mq-db backup` and `restore` ([ADR-0019](0019-agent-operations.md)).
- **Writes**: instances start with `--writable`. Document writes are exposed through the gateway's `PUT` and `DELETE .../documents` ([ADR-0014](0014-gateway.md)). New databases start with an empty store.
- **Startup**: `--port 0` lets mq-db pick a free port and print the real address as JSON on the first line of stdout. Readiness is the unauthenticated `/health/ready`. Stop is SIGTERM with `--shutdown-timeout`.
- Several agents: a new database goes to the first agent that claims it. `marquire agent -max-databases N` makes a full agent decline, so databases spread by count (tested with two agents). There is no placement by free disk or load, and no moving a database to another host.

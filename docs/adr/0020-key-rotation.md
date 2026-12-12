# ADR-0020: Rotating instance keys, and the metrics key

- Status: accepted
- Date: 2026-12-06

## Decisions

**1. mq-db keys are passed in a keys file (hashes only), not the environment.** The agent writes `<instance>/keys.json` and starts mq-db with `--keys-file`. It lists the instance key itself (`admin`, all scopes) and the keys derived from it (`reader`, `writer`, `monitor`). `MQ_DB_API_KEY` is not passed. Neither the environment nor argv contains a secret.

**2. Four tiers.** `admin` (the instance key), `writer` (`read`, `write`, `documents`), `reader` (`read`) and `monitor` (`metrics` only). Today only the agent uses `monitor`: it checks through `/version` that a reload took effect (a key that cannot read data is enough).

**3. Zero-downtime rotation (`POST /v1/databases/{id}/rotate-key`, `db:admin`).** It has stages, and each stage advances only after the previous one is confirmed to be accepted.
1. **Stage**: put the new key in `next_data_key`. The set of keys the instance accepts changes, so `key_epoch` increases. The gateway still uses the old key.
2. **Apply**: the agent rewrites the keys file, sends `SIGHUP` and **verifies**: the added key must pass at `/version` and the removed key must get 401. If it cannot verify (5 seconds), it restarts the process. When done it reports `observed_key_epoch`.
3. **Promote**: the gateway's sweep (every second) takes only instances with `observed_key_epoch >= key_epoch`, makes `next` the current key and moves the old key to `prev_data_key`. From this moment the gateway uses the new key.
4. **Retire**: `prev` is removed after a grace period (default 15 minutes). With `revoke_previous: true` it is removed at promotion (for a leaked key).
A stopped instance writes the keys file at its next start, so it only reports having seen `key_epoch`.

**4. Why a 15-minute grace**: it is longer than the time the gateway runs from memory during a store outage (`StaleFor`, 10 minutes). The old key must not be removed while the memory may still present it.

## Verification
- Against a real mq-db, queries ran through the gateway every 10 ms during rotation with **zero failures** (no 401 and no 5xx). The process pid did not change (no restart). Afterwards the old key and keys derived from it got 401 directly, the new key got 200, and the monitor key passed only `/version` and got 403 on `/sql`.
- A mutation that does not send `SIGHUP` fails both the agent tests and the real-mq-db test.

## Limits (honestly)
- **An old mq-db without the new `--keys-file` (a build before this change) cannot start.** An instance pinned to a version does not run until mq-db is updated.
- There is no API that returns progress (only 202). It completes in seconds to tens of seconds. Check the audit log and the instance state.
- One rotation at a time. A rerun in progress gets 409.
- With several gateways, the promotion is one store UPDATE so it happens once, but each gateway's memory keeps the old key for up to `StaleFor` (absorbed by the grace period).
- While the agent is down, the rotation stays staged and continues when the agent returns.
- There is no API that shows the key to users, and no way for users to choose their own key.

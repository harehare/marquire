# ADR-0019: Asking the agent to act (backup, restore, delete)

## Background
`mq-db backup` and `restore` must run on the host that holds the data. Until then, communication with the agent was only "fetch the desired state and report observations", with no path to request a one-off operation. So `agentprov`'s `Backup`, `Restore` and `DeleteBackup` returned permanent errors.

## Decisions

**An operations table, `instance_ops`.** One row is one request. `kind` is `backup`, `restore` or `delete_backup`. States: `pending`, `succeeded`, `failed` (asking again reruns it) and `rejected` (retrying will not succeed, for example the host has no such backup). `(kind, database_id, backup_id)` is unique, so a rerun of the job finds the same request. A `failed` request goes back to `pending` when asked again.

**It rides on the existing long poll.** The work list gains `ops`. A new request changes the ETag, so the agent wakes at once. It reports with `POST /agent/v1/ops/{id}/report`. Another agent's request is invisible and cannot be reported on (409).

**The agent runs them idempotently.** If it dies midway, the next poll brings the same request again.
- Backup: created with `mq-db backup` under `<dir>/backups/<db>/<backup_id>/`. Completion is marked by a neighboring `<backup_id>.done` file (holding the size). A directory without the mark is not a backup and is removed before a retry. A failure leaves no half-made directory.
- Restore: created in the new database's directory with `mq-db restore --from .. --output store.mq-db`, followed by `wal enable`. The origin is written to `restored-from`, and a rerun with the same origin counts as success. If the backup is missing it is `rejected` and no directory is made.
- Delete: remove the mark first, then the directory.
- A new store gets `wal enable` at creation (in preparation for point-in-time restore). A failure only warns.
- At most 2 requests run at once. One may take up to 30 minutes (`OpTimeout`). If reporting the result fails, it retries until delivered.

**`agentprov`.**
- `Backup`: asks the agent that owns the database and returns the resulting size. A permanent error if there is no instance; an ordinary retryable error if the agent has not picked it up yet.
- `Restore`: asks the agent that holds the backup (known from the backup request's row) and, on success, creates the instance and **assigns it to the same agent**. The data exists only on that host, so another agent must not create an empty store. A missing or unfinished backup record, or one absent from the host, is a permanent error. A failed restore leaves no instance.
- `DeleteBackup`: an unknown backup succeeds. The row is removed after the request completes, so a deleted backup cannot be restored.

## Restoring to a point in time (PITR)
- `POST /v1/databases/{id}/restore` gained `to_time` (RFC 3339). Omitted, it means the latest time the backup's log reaches. It is kept in the new database's `restored_from.to_time`.
- Validation: a future time (beyond a one-minute allowance) and a time before the backup's record give 422. If it is before the base's actual capture time, the agent sees the `mq-db restore` error and marks it `rejected`, and the job compensates without retrying (no instance is left).
- For every running instance, the agent runs `mq-db wal archive` into each of its backup directories every `-archive-every` (environment `MARQUIRE_ARCHIVE_EVERY`, default 1 minute). It is exclusive with backup deletion and restore. It fails on old stores that have no WAL, so the same warning is logged once.
- The restorable range is **from the time the backup was taken to the time the log was last copied**. Times follow the host clock of the commit records.

## Limits (honestly)
- **Backups exist only on the agent host's local disk.** Losing the host loses its backups. Copying them elsewhere came later ([ADR-0032](0032-backup-copies.md)).
- **A restore runs on the host that holds the backup.** With several agents, host capacity decides. Moving to another host is not available.
- **Log copying happens only while the instance with backups is running**, every minute by default. If the agent or host dies, commits since the last copy are lost (restore reaches only the last copy). The log is copied into each backup's directory, so copies grow with the number of backups (the retention limit bounds this).
- An existing store (created before WAL was enabled) has no WAL and only the base copy can be taken (`to_time` is unavailable; the latest point is the base's time).
- Backing up a running instance relies on mq-db's own feature (a consistent copy without taking the lock). The effect on queries during a long backup has not been measured.
- If a request stays `pending` because the agent does not return, the job fails with `has not finished` and retries later. The request stays, so it runs when the agent returns.
- Retention deletion is done by the existing scheduler through `delete_backup`. There is no monitoring of the host's free space.

## Verification
- Storage layer (shared SQLite tests): uniqueness, invisible to and unreportable by other agents, re-request after failure, scope of delete.
- `agentapi`: a request wakes the long poll, report validation, refusal of non-owners.
- `agent`, with a fake `mq-db`: backup, rerun after failure, restore, an instance does not replace the restored store, a missing backup is refused, delete, and requests made while the agent is down. Mutation tests confirmed that removing WAL enabling, cleanup of half-made directories, the backup-exists check, deletion, or the store-exists check makes tests fail.
- `agentprov`: a stand-in agent answers, and the tests check the split between permanent and retryable errors, timeouts, and that a restore is assigned to the same agent.
- Point in time: API (validation, storage, display), storage layer, `agentprov` (the time is passed), agent (`--to-time` is passed, before-base is `rejected`, copying runs periodically, a deleted backup is not revived by copying). Mutation tests confirmed that stopping the copy, dropping the time, or removing the conversion to `rejected` fails tests (the check for a log's existence is a race and tests cannot detect it).
- `app` (real mq-db): back up with row 1, add row 2, note time T, add row 3, wait for a copy, restore at T gives rows 1 and 2 only, and without a time gives all three. It passed five times in a row.
- `app`, **real `mq-db`**: put 2 rows in a table and back up, add a third row, the restored copy has 2 rows, writing to the copy does not affect the source, and deleting the backup removes it from the host.

## Downloading a backup (export)
`POST /v1/backups/{id}/export` creates an `export` op for the agent that holds the backup. The agent streams the backup directory as a gzipped tar to `PUT /agent/v1/ops/{id}/artifact` (same token and mTLS as the rest of the agent API; only the agent the op was given to, only while it is pending, capped at 16 GiB). The control plane writes it to `<data dir>/exports/<op id>.tar.gz` through a `.part` file and a rename, so a half-sent file is never served. `GET /v1/backups/{id}/export` reports `pending|ready|failed`; `GET /v1/backups/{id}/download` streams it (db:admin, audited as `backup.export` and `backup.download`). A download is kept 24 hours; an hourly sweep removes the file and the op so the backup can be exported again.
- The archive is a real mq-db backup: unpack it and `mq-db restore --from <dir> --output store.mq-db`. A test does exactly that with a real mq-db.
- The control plane's disk holds the copy while it exists. Putting exports in object storage is not built.
- `marquire backup download <db> <backup-id>`, `Client.ExportBackup/DownloadBackup`, `exportBackup/downloadBackup` in the TypeScript SDK and a Download button in the console use it.

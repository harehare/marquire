# ADR-0016: Backup, restore and maintenance (stage 6)

- Status: accepted (stage 6)
- Date: 2026-12-06

## Background
mq-db 0.4.2 had no `backup`, `restore`, WAL or `check`. Copying a live store file does not guarantee consistency, and calling that a "backup" would be a workaround that hides what mq-db lacks. So **we built only the parts that do not depend on mq-db (planning, scheduling, retention, the restore flow, cleanup) and put the actual operations behind the `Provisioner`**. Real backups now work through the agent ([ADR-0019](0019-agent-operations.md)).

## Decisions

**`Restore(spec, srcDB, backupID)` was added to the Provisioner.** It creates a database with a new ID and leaves the source unchanged. Both `fake:` and `agent:` implement it. For what `agent:` does, see ADR-0019.

**A restore is a new database.** `POST /v1/databases/{id}/restore {backup_id, name}` returns a 202 operation (`restore_database`). Its steps are `restore` (compensation: `Destroy`) and `activate` (shared with create). The new database inherits the source's `mqdb_version` and config and carries `restored_from {database_id, backup_id}`. It counts against the plan's database limit. A backup of another database, one still being taken or failed, and another organization's are rejected (404 or 409). Restoring to a point in time is in ADR-0019.

**Scheduled backups.** `PUT /v1/databases/{id}/backup-policy {enabled, interval_seconds (1h to 30d), retain}`.
- A `Scheduler` checks enabled policies every 30 seconds and, when one is due, creates a `kind=scheduled` backup and a `create_backup` operation. It only creates the operation; a worker runs it.
- The decision is made inside a transaction that holds the organization lock, after re-reading. Even with several control planes it creates one backup. (**This exclusion matters on PostgreSQL. SQLite is serial anyway, so tests do not fail if the lock is removed. It has not been verified on PostgreSQL.**)
- **Retention** keeps the newest `retain` scheduled backups and removes older ones. **Manual backups are never touched.** Removal deletes the record and uses a `delete_backup` operation to delete the data (so no data is left behind).
- **Failed scheduled backups count too.** If they did not, a run of failures would recreate one immediately each time and pile up. Failures stay in the list and are retried at the next interval.
- `retain` may be at most the plan's backup limit minus 1 (room for at least one manual backup). With no room, the scheduler logs a warning and does not create one (manual backups are not deleted).

**Maintenance windows.** A weekly slot per organization (`days`, `start` as HH:MM UTC, `duration_minutes` 15 to 1440, may cross midnight). `GET/PUT/DELETE /v1/orgs/{id}/maintenance-window`. With none, work runs any time. **Only scheduled work (scheduled backups and retention cleanup) is held back.** User-initiated operations (create, update, delete, manual backup, restore) are not. The window check is a pure function (`internal/maint`).

**Deleting a backup creates an operation.** Before, only the record was removed and the data stayed. Deleting a backup that is still being taken returns 409 (the job would lose its record).

**Audit**: `backup_policy.set`, `maintenance_window.set/delete`, `database.restore`, and the scheduler's `backup.schedule` and `backup.expire` (actor `system`).

## Version swaps (design only; not built)
Bumping the generation through `mqdb_version` on `PATCH /databases/{id}` so the agent restarts on the new version exists since stage 4. What is missing is the safe part: a newer `mq-db` may **migrate an old store automatically** (it cannot be downgraded), and the agent cannot avoid that. Once G11's `--no-migrate` and `--yes` and `mq-db check` exist, the flow will be:
1. Inside the maintenance window, take a backup before the update (stop if it cannot be taken).
2. Run `check` with the new version and abort if it cannot read the store.
3. Restart and confirm with `/health`. On failure go back to the old version. If the store was already migrated it cannot go back, so restore from the step 1 backup (as a new database).
Until then a version change is accepted as an explicit user action and is not tied to the window.

## Limits (honestly)
- Manual backup and restore work with a real mq-db (ADR-0019), as does restoring to a point in time with `to_time` (ADR-0019).
- There is no backup-freshness alert yet.
- There is no placement of restore targets, no external backup location (G16), no encryption and no copying across organizations.
- The scheduler's 30-second interval and the window's minute-level check assume a window of at least 15 minutes.

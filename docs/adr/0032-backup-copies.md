# ADR-0032: Copying backups off the agent host

## Background
Backups lived only on the disk of the host that took them (a limit noted in [ADR-0019](0019-agent-operations.md)), so losing the disk lost the database and its backups together.

## Decision
- With `MARQUIRE_BACKUP_URL` (`--backup-url`) set, the agent also copies every finished backup there, as `<database>/<backup>/<file>`. Unset, nothing changes.
- The destination is chosen by URL scheme behind a small interface (`internal/backupstore`: put, get, list, delete), as mail and the store are. Built in: `file:` (a directory, including a mounted share), `s3:` (AWS and anything S3-compatible) and `rclone:` (whatever the host's rclone reaches). Another one registers a scheme.
- A backup's base file never changes and its log is only appended to, so a file whose size is unchanged has been copied. A `_complete` object is written after the files; a copy without it is not restored from.
- The local backup stays the primary. A failed copy does not fail the backup; it is logged and retried every `MARQUIRE_ARCHIVE_EVERY`.
- A restore or download that finds no local backup fetches the copy. Deleting a backup deletes the copy, and is retried until it succeeds.
- Credentials come from the environment (or the AWS credentials file or instance role, or rclone's configuration), never from the URL, which a process listing shows.

## Limits
- The copy is behind the local backup by up to one interval, plus the time to send. Nothing in the console shows how far; the agent's log says when copying fails.
- This protects against losing a **disk**, with the host coming back under the same agent ID. A restore is still sent to the agent that took the backup, so restoring on a different host is not available.
- The control plane's database is not covered; back it up separately.
- Copies are not encrypted by Marquire. Use the destination's encryption.
- Changing the destination does not copy again what was already sent: remove the `.sent` files next to the backups.

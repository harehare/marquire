# Branches

A branch is a copy of a database, made as it is now, that deletes itself. Use it for what you want to try without touching the original: the documents of a pull request, a script that rewrites many of them, a scratch copy for a person.

```sh
marquire db branch myproject pr-142 -ttl 72h      # prints the new database's ID
marquire upload pr-142 ./docs                     # change the copy
marquire query pr-142 "SELECT path FROM documents WHERE title IS NULL"
marquire db rm pr-142                             # or let it expire
```

- The source is not changed and keeps serving while it is copied. The copy comes from a snapshot taken for the purpose, which is removed when the branch is ready, so a branch does not use up one of the source's backups.
- A branch has its own ID, keys and backups, and takes queries like any database. It is not replicated, and it never stays running when idle, whatever the source does.
- It lives 7 days unless you give `-ttl` (5 minutes to 30 days). When its time is up it is deleted like any database (`database.branch_expire` in the activity log). Deleting it earlier is the same as deleting a database.
- To keep a copy for good, [restore a backup](api.md) instead: that makes an ordinary database.
- Branches do not count against the plan's number of databases; `max_branches` limits them (2 on `free`, 20 on `pro`). Their storage counts, and making one the usual way needs room for about two more copies of the source while it is built (a copy-on-write branch needs none).
- A token limited to some databases cannot branch: the copy would be outside what it may reach.

## As of a time

A branch can be made from the database **as it was at a time**: to look at what a document said before a bad upload, to try a change against last week's data, or to take the data out before something was deleted.

```sh
marquire db branch myproject before-upload -at 90m                    # as it was 90 minutes ago
marquire db branch myproject before-upload -at 2026-01-02T15:04:05Z   # or at a time (RFC 3339)
```

- It is made from the newest backup taken at or before the time, and the write-ahead log is replayed up to it, as in a restore to a point in time. A database with no backup before that time cannot be branched as of it (the error says so); a time in the future is refused. Take [scheduled backups](api.md) so there is always one to start from.
- The time can be no later than the log reaches. If the log stops before it (the host was lost, or a [compaction](../reference/operating.md#dead-space) started a new log after the backup), the branch is as of the last point the log has, not as of the time asked.
- It is always a full copy, never a copy-on-write branch, so it needs room for the copy (about the backup's size) and takes as long as a restore. The backup it is made from is not changed or removed.
- Otherwise it is a branch like any other: it expires, counts in `max_branches`, and can be queried, diffed against its source, and deleted.
- The API takes `from_time` in the body of `POST /v1/databases/{id}/branches`, and `GET /v1/databases/{id}` of the branch has `branch.from_time`. The SDKs take it too (`from_time` in Python, the fourth argument in TypeScript, `BranchAt` in Go), and the console's Branch form has "As of".

## Copy-on-write branches

With `--branch-cow` (`MARQUIRE_BRANCH_COW=1`) a branch is made by mq-db's own `branch`: **at once, whatever the size of the source**, with no snapshot and no copy. The branch's file holds only what the branch writes; the rest it reads from the source's file. This needs `mq-db branch` on every agent (an older mq-db fails the branch), and it is only used for a source that holds data on one host and is not replicated. Any other source is branched from a snapshot, as above.

Because the branch reads the source's pages, a few things are refused while it lives:

- the source cannot be **compacted** (by hand, or automatically, which skips it), **deleted** or moved to a new mq-db version (the upgrade leaves it and its branches where they are). Delete the branches, or let them expire, first;
- a branch cannot be **backed up**, **compacted** or branched again, and has no write-ahead log, so it cannot be restored to a point in time. It is scratch data: if you need to keep it, copy out what you want;
- a branch runs on the same host as its source.

To keep one, **detach** it: `marquire db detach <branch>` (or `POST /v1/databases/{id}/detach`, or "Make standalone" on its page in the console). Its store is rewritten so it holds every page it uses, it gets a write-ahead log and a base backup, and it becomes an ordinary database: it stops expiring and counts against the plan's databases, not its branches. It is stopped while that runs, like a compaction (queries get 503 with `Retry-After`). After it, the source can be compacted or deleted without regard to the branch.

Writes to either stay out of the other. An expired source branch is not deleted before the branches made from it.

## In CI

Make a branch per pull request, publish the changed docs to it, check them, and delete it when the pull request closes. The TTL cleans up after a workflow that never got to the last step.

```yaml
- run: marquire db branch docs "pr-${{ github.event.number }}" -ttl 168h
- run: marquire upload "pr-${{ github.event.number }}" ./docs
- run: marquire query "pr-${{ github.event.number }}" -f scripts/check-docs.sql
```

## API

`POST /v1/databases/{id}/branches` with `{"name": "pr-142", "ttl_seconds": 259200}` returns `202` and an operation, like a restore. `GET /v1/databases/{id}` of the branch has `branch: {database_id, expire_time}`.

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

## Merge a branch, and reset it

Changes made on a copy-on-write branch can be published on the database it was made from, and the branch can be taken back to it. Together with `db diff` this is the whole pull-request loop: branch, change, look, merge.

```sh
marquire db diff myproject pr-142            # what the branch changed
marquire db merge pr-142                     # publish it on myproject
marquire db reset pr-142                     # the branch takes what myproject holds now
marquire db reset pr-142 -to-fork            # or goes back to where it was cut
marquire db merge pr-142 -n                  # only look: what differs, and nothing changed
```

- **Look before you act.** `db merge -n` and `db reset -n` print what differs between the source and the branch (`+` only in the branch, `-` only in the source, `~` in both and different) and change nothing; the console shows the same list when you press Merge or Reset, before the button that does it. A merge publishes the branch's side of it; a reset throws it away, and also takes what the source changed since. It compares documents by the hash of their blocks, so it counts as two queries and wakes both databases. For `reset -to-fork` it compares with the source as it is now, which may have changed since the cut, so it over-reports what would be lost.
- **A merge is by document path.** If `myproject` has not changed since the branch was made, the branch's pages are published as they are. If it has, the paths the branch added, changed or deleted are applied to it in one commit, and what `myproject` changed on its own is kept. A change inside a document counts as a change to the whole document.
- **A conflict merges nothing.** A path changed to different results on both sides, or deleted on one side and changed on the other, fails the operation, and its error lists the paths (the console shows them). Edit one side, or `reset` the branch and make the change again, and merge again. A path changed to the same result on both sides is not a conflict.
- **Only documents are merged.** Custom tables, views and vector indexes are not. A change made with SQL to a table of your own stays in the branch.
- **Both databases are stopped while a merge runs**, seconds for a branch of documents, and answer `503` with `Retry-After`, as during a compaction. A reset stops only the branch. The source keeps running.
- **The branch stays after a merge**, as it was. Reset it to bring it up to date, or delete it.
- **The merge is a commit to the source** like any write, so its backups and replica stay valid, and a [point in time](#as-of-a-time) after it can be restored.
- **Only a branch that shares its source's pages** can be merged or reset (one made with `--branch-cow`, see above). A branch made from a copy (a replicated source, or `--branch-cow` off) has nothing to merge by: change the source through the API instead. A branch that has branches of its own cannot be reset.
- **A token** needs `db:write` for the branch and for its source. They need mq-db with `branch merge --json` (0.5.0).
- The API is `POST /v1/databases/{id}/merge` and `POST /v1/databases/{id}/reset` (`{"to_fork": true}`), each `202` and an operation (`merge_branch`, `reset_branch`, `reset_branch_to_fork`). The SDKs have `mergeBranch` and `resetBranch` (`merge_branch`, `reset_branch` in Python, `Merge` and `Reset` in Go), and the Backups tab of a branch in the console has **Merge and reset**.

## Protect a database

A protected database takes no direct write: the change is made on a branch, looked at with `db diff`, and merged.

```sh
marquire db protect myproject      # unprotect to undo
```

- **Refused**: every document `PUT` and `DELETE`, imports, and SQL that changes anything, for any token, an administrator's included (`403`, `database-protected`). SQL that only reads keeps working, and so does the MCP server's reading. The instance itself refuses the change, not only the gateway.
- **Also refused**: deleting it (`409`). Turn protection off first.
- **Not refused**: merging a branch into it, and everything the service does itself (backups, compaction, a restore into a new database).
- **A branch, or a restore, made from it is not protected**, so it can be written to.
- **Who**: turning protection on or off needs `db:admin`. A token that can write cannot lift it.
- It is the `protected` field of the database's config (`PATCH /v1/databases/{id}`, or at creation), `protect` and `unprotect` in the TypeScript SDK (`protect_database`, `unprotect_database` in Python), and a switch on the Backups tab in the console.

## In CI

Make a branch per pull request, publish the changed docs to it, check them, and delete it when the pull request closes. The TTL cleans up after a workflow that never got to the last step.

```yaml
- run: marquire db branch docs "pr-${{ github.event.number }}" -ttl 168h
- run: marquire upload "pr-${{ github.event.number }}" ./docs
- run: marquire query "pr-${{ github.event.number }}" -f scripts/check-docs.sql
```

and, once the pull request is merged, publish the branch's documents on the database instead of uploading them again:

```yaml
- run: marquire db merge "pr-${{ github.event.number }}"
```

## API

`POST /v1/databases/{id}/branches` with `{"name": "pr-142", "ttl_seconds": 259200}` returns `202` and an operation, like a restore. `GET /v1/databases/{id}` of the branch has `branch: {database_id, expire_time}`.

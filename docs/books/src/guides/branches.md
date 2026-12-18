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
- Branches do not count against the plan's number of databases; `max_branches` limits them (2 on `free`, 20 on `pro`). Their storage counts, and making one needs room for about two more copies of the source while it is built.
- A token limited to some databases cannot branch: the copy would be outside what it may reach.

## In CI

Make a branch per pull request, publish the changed docs to it, check them, and delete it when the pull request closes. The TTL cleans up after a workflow that never got to the last step.

```yaml
- run: marquire db branch docs "pr-${{ github.event.number }}" -ttl 168h
- run: marquire upload "pr-${{ github.event.number }}" ./docs
- run: marquire query "pr-${{ github.event.number }}" -f scripts/check-docs.sql
```

## API

`POST /v1/databases/{id}/branches` with `{"name": "pr-142", "ttl_seconds": 259200}` returns `202` and an operation, like a restore. `GET /v1/databases/{id}` of the branch has `branch: {database_id, expire_time}`.

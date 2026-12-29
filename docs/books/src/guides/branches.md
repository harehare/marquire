# Branches

A branch is a database that starts as another one is now, and deletes itself. Use it for what you want to try without touching the original: the documents of a pull request, a script that rewrites many of them, a scratch copy for a person.

```sh
marquire db branch myproject pr-142 -ttl 72h      # prints the new database's ID
marquire upload pr-142 ./docs                     # change the branch
marquire query pr-142 "SELECT path FROM documents WHERE title IS NULL"
marquire db rm pr-142                             # or let it expire
```

- A branch is copy-on-write (mq-db's `branch`): it is made **at once, whatever the size of the source**. Its file holds only what the branch writes; the rest it reads from the source's file. The source is not changed, and writes to either stay out of the other.
- A branch has its own ID and keys, and takes queries like any database. It is not replicated, and it never stays running when idle, whatever the source does. A replicated database can be branched like any other.
- It lives 7 days unless you give `-ttl` (5 minutes to 30 days). When its time is up it is deleted like any database (`database.branch_expire` in the activity log). Deleting it earlier is the same as deleting a database.
- Branches do not count against the plan's number of databases; `max_branches` limits them (2 on `free`, 20 on `pro`). Their storage counts.
- A [token limited to some databases](tokens.md) can branch them, and reaches their branches, including ones others made. It cannot detach a branch, which would make a database outside that list. Branches it makes count in the organization's `max_branches`.
- Every agent needs an mq-db that has the `branch` command; with an older one the branch fails.
- To see the data as it was at an earlier time, [restore a backup](api.md) to that time: a branch is always made from the present.

## What a branch holds back

Because the branch reads the source's pages, a few things are refused while it lives:

- the source cannot be **compacted** (by hand, or automatically, which skips it), **deleted**, moved to another host or to a new mq-db version (the upgrade leaves it and its branches where they are). Delete the branches, or let them expire, first;
- a branch cannot be **backed up**, **compacted** or branched again, and has no write-ahead log, so it cannot be restored to a point in time;
- a branch runs on the same host as its source. If that host is lost and the source is [taken over](../reference/operating.md), its branches are deleted as expired.

To keep one, **detach** it: `marquire db detach <branch>` (or `POST /v1/databases/{id}/detach`, or "Make standalone" on its page in the console). Its store is rewritten so it holds every page it uses, it gets a write-ahead log and a base backup, and it becomes an ordinary database: it stops expiring and counts against the plan's databases, not its branches. It is stopped while that runs, like a compaction (queries get 503 with `Retry-After`). After it, the source can be compacted or deleted without regard to the branch.

## Merge a branch, and reset it

Changes made on a branch can be published on the database it was made from, and the branch can be taken back to it. Together with `db diff` this is the whole pull-request loop: branch, change, look, merge.

```sh
marquire db diff myproject pr-142            # what the branch changed
marquire db merge pr-142                     # publish it on myproject
marquire db reset pr-142                     # the branch takes what myproject holds now
marquire db reset pr-142 -to-fork            # or goes back to where it was cut
marquire db merge pr-142 -n                  # only look: what differs, and nothing changed
marquire db merge pr-142 -n -p               # and what changed inside each document
marquire db revert pr-142                    # after a merge: take it back
```

- **Look before you act.** `db merge -n` and `db reset -n` print what differs between the source and the branch (`+` only in the branch, `-` only in the source, `~` in both and different) and change nothing; the console shows the same list when you press Merge or Reset, before the button that does it. A merge publishes the branch's side of it; a reset throws it away, and also takes what the source changed since. It compares documents block by block (text, link addresses, heading levels, code languages, checkboxes and order; with an mq-db of 0.5.1 or older, emphasis and inline code are not stored, so a change to those alone is not seen), so it counts as two queries and wakes both databases. For `reset -to-fork` it compares with the source as it is now, which may have changed since the cut, so it over-reports what would be lost.
- **Read the changes.** `-p` shows each document's changed lines, as Markdown read back from the database, followed by the links and images that were added or removed (that Markdown does not have their addresses). In the console, **Show changes** beside a document does the same.
- **A merge is by document path.** The paths the branch added, changed or deleted are applied to it in one commit, and what `myproject` changed on its own is kept. (With SQL tables or views of your own, and `myproject` unchanged since the branch was made, its pages are published as they are instead, tables included.) A change inside a document counts as a change to the whole document.
- **A conflict merges nothing.** A path changed to different results on both sides, or deleted on one side and changed on the other, fails the operation, and its error lists the paths (the console shows them). Edit one side, or `reset` the branch and make the change again, and merge again. A path changed to the same result on both sides is not a conflict.
- **A merge can be undone.** `marquire db revert pr-142` (the console's **Undo last merge**, `POST /databases/{id}/revert-merge`) takes back what the branch's newest merge changed on `myproject` and keeps what `myproject` changed since. If a document the merge changed was changed again, nothing is undone. Running it again undoes the merge before. It needs the branch, so delete a merged branch only when you are sure. One case cannot be undone: `myproject` was unchanged since the branch was made **and** `myproject` or the branch has SQL tables or views of its own, so the pages were published as they are (that is what carries the tables).
- **Only documents are merged.** Custom tables, views and vector indexes are not. A change made with SQL to a table of your own stays in the branch.
- **Both databases are stopped while a merge runs**, seconds for a branch of documents, and answer `503` with `Retry-After`, as during a compaction. A reset stops only the branch. The source keeps running.
- **The branch stays after a merge**, as it was. Reset it to bring it up to date, or delete it.
- **The merge is a commit to the source** like any write, so its backups and replica stay valid, and a point in time after it can be restored.
- **A branch that has branches of its own cannot be reset.** A detached branch is no longer one, so it cannot be merged or reset.
- **A token** needs `db:write` for the branch and for its source. They need mq-db with `branch merge --json` (0.5.0).
- The API is `POST /v1/databases/{id}/merge` and `POST /v1/databases/{id}/reset` (`{"to_fork": true}`), each `202` and an operation (`merge_branch`, `reset_branch`, `reset_branch_to_fork`). The SDKs have `mergeBranch` and `resetBranch` (`merge_branch`, `reset_branch` in Python, `Merge` and `Reset` in Go), and the Branches tab of a branch in the console has **Merge and reset**.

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
- It is the `protected` field of the database's config (`PATCH /v1/databases/{id}`, or at creation), `protect` and `unprotect` in the TypeScript SDK (`protect_database`, `unprotect_database` in Python), and a switch on the Settings tab in the console.

## Review before merging

Another member can look at a branch and approve it before it is merged, and a database can insist on it.

```sh
marquire db require-review myproject                 # an owner or admin; -admins-only limits who approves
marquire db review request pr-142 -title "New setup guide"
marquire db review ls                                # the reviewer, signed in
marquire db review show pr-142 -p                    # what a merge would publish, and the revision
marquire db review approve pr-142 -revision 3
marquire db merge pr-142
```

The console has the same on the branch's Branches tab: **Request review**, the changes, **Approve what is shown**.

- **Who approves.** A member with `db:write` and [`write` access](organizations.md#access-to-each-database) to the database, who neither asked for the review nor changed the branch; with `-admins-only`, an owner or admin. It has to be a person who **signed in** (password, GitHub, Google or your identity provider): API tokens, CI workflows, applications over MCP, and sessions made with an API token cannot. The token `signup` gives is an API token, so sign in once after signing up.
- **An approval is of what was looked at.** It names a revision, and any later change to the branch leaves it behind. A merge spends it. It also stops counting when the one who gave it leaves the organization or is suspended, or when only owners and admins may approve and they are not one.
- **While a review is open** SQL on the branch only reads, so that nothing the merge takes can change unseen. Documents can still be changed, which takes the approval back. `marquire db review close pr-142` ends it.
- **A database that requires review** takes no direct write, like a [protected](#protect-a-database) one (documents, imports and SQL that changes anything get `403`), and cannot be deleted or reset. So a workflow that uploads straight to it stops working: turn this on where changes come by branches.
- **Past the review.** An owner or admin who is signed in can merge without an approval (`db merge -bypass-review`, **Merge without review**), or undo a merge. The audit log says so.
- Only an owner or admin who is signed in can turn the requirement on or off.
- **Who changed a branch** is shown with the review (`changed_by`). Uploads, document writes and SQL count, by whatever token of theirs, before the review was asked for too. SQL that starts with `SELECT`, `SHOW`, `EXPLAIN` or `DESCRIBE` only reads: on a branch it runs that way, and does not count. What a workflow uploads with a [CI trust](tokens.md#github-actions-without-a-stored-secret) counts as nobody's, so the member who set the trust up can approve it; with a stored API token it counts as the token's owner. Resetting a branch does not clear the list; make a new one.
- **News of it.** Those who can approve get an email when a review is asked for (up to 20 requests an hour for an organization), and whoever asked gets one when it is approved. [Webhooks](webhooks.md) have `review.requested` and `review.approved`.

## In CI

The preview action keeps one branch per pull request, named `<database>-pr-<number>`. It makes the branch mirror the folder (`upload -prune`), comments on the pull request with the documents that differ, and deletes the branch when the pull request closes.

```yaml
name: docs-preview
on:
  pull_request:
    types: [opened, synchronize, reopened, closed]
    paths: ["docs/**"]
permissions:
  contents: read
  pull-requests: write
  id-token: write # to sign in with no secret
concurrency: docs-preview-${{ github.event.number }}
jobs:
  preview:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: harehare/marquire/actions/preview@v0.1.0
        with:
          url: https://marquire.example.com
          trust: 01890000-0000-7000-8000-000000000000 # from `marquire ci add`; not a secret
          database: myproject
          version: v0.1.0
```

- Make the trust once: `marquire ci add owner/repository -db myproject`. No secret is stored in the repository ([how it works](tokens.md#github-actions-without-a-stored-secret)). The branch of a closed pull request expires by itself (`ttl`, 7 days); to delete it at once, add `-scope db:read,db:write,db:admin`, which also lets the workflow delete the database or turn its protection off.
- A stored token works too: `token: ${{ secrets.MARQUIRE_PREVIEW_TOKEN }}` in place of `trust`, made with `marquire token create preview -scope db:read,db:write -db myproject -days 90`.
- A pull request from a fork is given neither, so it gets no preview.
- `version` is the [release](https://github.com/harehare/marquire/releases) whose binary is downloaded.
- Publishing what was merged is the job of the [workflow on `main`](knowledge-base.md#keep-it-up-to-date-from-ci).

To do it with your own steps, the commands are:

```yaml
- run: marquire db branch docs "pr-${{ github.event.number }}" -ttl 168h
- run: marquire upload -prune "pr-${{ github.event.number }}" ./docs
- run: marquire query "pr-${{ github.event.number }}" -f scripts/check-docs.sql
```

and, once the pull request is merged, `marquire db merge "pr-${{ github.event.number }}"` publishes the branch's documents on the database instead of uploading them again.

## API

`POST /v1/databases/{id}/branches` with `{"name": "pr-142", "ttl_seconds": 259200}` returns `202` and an operation, like a restore. `GET /v1/databases/{id}` of the branch has `branch: {database_id, expire_time}`.

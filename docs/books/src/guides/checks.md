# Checks

A check is a query whose answer should be empty. The service runs it every day or week, keeps what it found, and tells you when it finds something. It keeps a folder of documents in shape while many people and assistants write to it.

```sh
marquire db checks docs add broken-links             # every day
marquire db checks docs add no-tags -every week
marquire db checks docs                              # what each found last
marquire db checks docs -run                         # run them now
```

The same is in the console (the **Checks** tab of a database), at `/v1/databases/{id}/checks`, and in the SDKs (`listChecks`, `runChecks` and `setCheck` in TypeScript; `list_checks` and so on in Python; `ListChecks` and so on in Go).

## The checks there are

| Check | Finds |
| --- | --- |
| `broken-links` | Links to a `.md`, `.markdown` or `.txt` file that is not a document of the database |
| `unlinked` | Documents that no other document links to, except an `index` or a `README` |
| `no-heading` | Documents without a heading |
| `no-tags` | Documents without `tags` in their front matter |

A link is followed as the console follows it: from the folder of the document it is in, or from the top if it starts with `/`; `guide` also finds `guide.md`, `guide/index.md` and `guide/README.md`. Links to the web, to images and to other files, such as source code, are not looked at. Nor is the part after `#`: a link to a heading that is gone is not found.

## A check of your own

Save a query that finds what should not be there, share it with the organization, and add it by its name. This one finds runbooks without a rollback:

```sql
SELECT path FROM documents
WHERE path LIKE 'runbooks/%'
  AND id NOT IN (SELECT document_id FROM blocks WHERE block_type = 'heading' AND content = 'Rollback')
```

```sh
marquire db checks docs add "No rollback"
```

It has to be shared because everyone who can read the database sees what a check finds. It runs with a key that can only read. When the query is changed, so is the check; when it is deleted or no longer shared, the check goes too.

## Before a merge, and in CI

A [branch](branches.md) has the checks of the database it was made from. They do not run there by themselves, but you can run them, and they answer for the branch:

```sh
marquire db checks docs-preview -run
```

The command exits with 1 if a check found something or could not run, so a workflow stops there.

## When something is found

Owners and admins are mailed once when a check begins to find something, and once when it finds nothing any more, not at every run in between. Each check counts for itself. Webhooks get [`alert.opened` and `alert.resolved`](webhooks.md#alerts) with the kind `check.found`. The mail can be turned off under **Account**, as "Documents".

## Good to know

- Adding, changing, removing and running a check takes [`write` access](organizations.md#access-to-each-database) and the `db:write` scope. Seeing the results takes reading.
- A run starts a database that is stopped, and counts against the month's [queries](../reference/limits.md): one or two for each check. Over the limit, checks wait until there is room, and the last result stays.
- Scheduled checks do not wait for the maintenance window.
- A database that cannot be reached is asked again within an hour.
- The first 100 rows are kept, and how many there were. A database has at most 20 checks.
- A database made from a backup, or a branch made standalone, starts with none.

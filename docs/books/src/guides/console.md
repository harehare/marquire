# Web console

The console is served at the same address as the API. The top bar shows where you are and links to the API reference, the status page and your account.

## Databases

The first screen shows totals for the organization, a card for each database, queries per day, recent activity and a `curl` command to connect with. Create a database with the field at the top right. Each card says how the database is serving now: **Running**, **Starting**, **Scaled to zero** (the next query starts it) or **Compacting** (stopped until that is done, queries get 503), and, once it has been measured, how much a compaction would reclaim.

## One database

| Tab | What is there |
| --- | --- |
| Overview | **Usage** (CPU, memory and the size of the store over the last hour, day or week, with the plan's limits as a dashed line; a gap means the database was stopped), then counts of documents, headings, code blocks and tags, code by language, and the largest documents. A new database shows three steps instead: add documents (samples are offered), run a query, connect |
| Query | A SQL editor with completion and highlighting, sortable results to copy or download, and [saved queries](#saved-queries) |
| Search | Full-text search of what the documents say, best match first. Turn on **Markdown** to read the matches as one text, grouped by document, and copy or download it |
| Insights | What the database was asked, by the shape of the statement: runs, errors, total, average and slowest time. Also what people search for, if you choose to keep it. [More](insights.md) |
| Documents | Folders on the left, the open document on the right. Filter by path, title or `#tag`, add, replace and delete |
| Connect | Commands and code for this database |
| Branches | The branches of this database, and a form to make one (it deletes itself). On a branch that shares its source's pages: review, **Merge** and **Reset** |
| Backups | The schedule, back up now, restore into a new database, download |
| Settings | Scaling to zero, replication, protection and review, **Compact** (reclaim dead space) or **Make standalone** for a branch, and deleting the database |

Usage comes from a reading the host takes about once a minute while the database runs, and is kept for 7 days (`GET /v1/databases/{id}/metrics`). Looking at it does not wake the database or count as a query. Memory and CPU need cgroups on the host (see `MARQUIRE_CGROUP`); without them only the size of the store is shown.

## Reading documents

An open document has its own address (`?doc=guides/start.md#documents`), so it can be bookmarked or sent to a colleague. Links to other documents in the database open here, a link to one that is not there has a dashed underline, and **Linked from** lists the documents that link to this one (with an mq-db that has the `links` table). A match in Search opens the document at that place.

The document is put together from the blocks mq-db parsed: headings, lists, tables, code, links and front matter. Images show as their description. Bold, italic and inline code need an mq-db newer than 0.5.1, and apply to documents uploaded with it. mq-db does not keep the Markdown source, so keep your own copy of the files.

With **Settings → Document history** on, **History** on a document lists its earlier versions, shows what each changed and puts one back, and **Deleted documents** below the list brings back what was deleted. [More](knowledge-base.md#earlier-versions)

## Search every database

**Search** in the menu, or typing words into **Go to…** (⌘K or Ctrl+K), looks in every database of the organization except branches. Matches are grouped by database, the five best of each; **All matches here** goes on in one of them. Each database searched counts as a query.

A database that is not running is not started for this: the page names those it left out, and **Start and search them** adds them. What you look for may be in one of them.

## Saved queries

**Save…** in the Query tab keeps a query by name, for this database, and asks who can see it:

- **Only me**: nobody else sees it, administrators of the organization included.
- **The organization**: every member who can read the database sees it under **Shared with me**, with your address. **Copy link** gives an address that opens it. Opening one never runs it.

A query someone else shared runs as **read-only**: the database refuses it if it would change anything, since its author can rewrite it and it runs with your access. Tick **Let this query change data** to allow it; that lasts until you open a query again or reload.

Only the author can change a query; others save a copy with **Save as new…**. An owner or admin can delete a shared one. When a member leaves, what they shared stays and the rest is deleted. Sharing, changing and deleting a shared query are in the organization's activity.

A query is kept as it is written, with the values in it, on the service, where whoever operates it could read it. It does not change what a person may do: running a query needs their own access. A member saves at most 100 in a database, and saving needs the `db:write` scope. A branch or a restore starts with none. The same is in the command line (`marquire query <db> -saved <name>`, with `-read-only` for one you did not write), the SDKs (`runSavedQuery` in TypeScript, `run_saved_query` in Python, `RunSavedQuery` in Go) and the API at `/v1/databases/{id}/queries`.

The history of what you ran stays in your browser. So did saved queries before the service kept them: **Move to my account** under **Saved in this browser** takes them over.

## Getting around

**⌘K** (Ctrl+K on Windows and Linux) opens a box that jumps to any database, section, screen or organization: type a few letters of each, such as `docs back`. The open section is in the address, so a link leads to it. The name at the top left is the organization you are in: open it to move to another. On a phone the list is in the account menu. The account menu also switches between the light and dark theme; without a choice, the console follows your system.

## What counts as a query

The console reads your data through the same gateway as the API, so its requests count against the monthly [limit](../reference/limits.md): opening the overview, the document list or the Query tab (one, for the names of the tables), opening a table there to see its columns, opening a document (two: its text, and what links to it) and each upload.

## Your sign-in

Each tab is signed in on its own, so two tabs can be in different organizations, and a new tab asks you to log in. Closing a tab does not end its session on the service: log out, or end it under **Account → Sessions**. A session lasts 30 days at most, and the browser forgets it when it exits (unless it is set to reopen the last tabs).

The console asks for your password, or an authentication code if you have multi-factor authentication on, before anything that gives lasting access: making or rotating an API token, allowing an application, inviting someone, linking a sign-in provider and setting up multi-factor authentication. It also asks before an administrator changes a member's role or access to databases, or the organization's single sign-on, multi-factor requirement or allowed addresses. It does not ask if you signed in or confirmed in the last 10 minutes.

## Settings

Account (password, sessions, what you are mailed about, connected applications, multi-factor authentication with a QR code), API tokens, and the organization's [members and invitations](organizations.md). The organization's page also has the maintenance window, with the choice to let the service [compact databases automatically](../reference/operating.md#automatic-compaction) inside it.

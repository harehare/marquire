# Web console

The console is served at the same address as the API. The top bar shows where you are and links to the API reference, the status page and your account.

## Databases

The first screen shows totals for the organization, a card for each database, queries per day, recent activity and a `curl` command to connect with. Create a database with the field at the top right. Each card says how the database is serving now: **Running**, **Starting**, **Scaled to zero** (the next query starts it) or **Compacting** (stopped until that is done, queries get 503), and, once it has been measured, how much a compaction would reclaim.

## One database

| Tab | What is there |
| --- | --- |
| Overview | **Usage** (CPU, memory and the size of the store over the last hour, day or week, with the plan's limits as a dashed line; a gap means the database was stopped), then counts of documents, headings, code blocks and tags, code by language, and the largest documents. An empty database offers sample documents instead |
| Query | A SQL editor with completion and highlighting, and sortable results |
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

The document is put together from the blocks mq-db parsed: headings, lists, tables, code, links and front matter. Bold and italic are not kept, and images show as their description. mq-db does not keep the Markdown source, so keep your own copy of the files.

## Getting around

**⌘K** (Ctrl+K on Windows and Linux) opens a box that jumps to any database, section or screen: type a few letters of each, such as `docs back`. The open section is in the address, so a link leads to it. The account menu switches between the light and dark theme; without a choice, the console follows your system.

## What counts as a query

The console reads your data through the same gateway as the API, so its requests count against the monthly [limit](../reference/limits.md): opening the overview or the document list, opening a document (two: its text, and what links to it) and each upload.

## Settings

Account (password, sessions, connected applications, multi-factor authentication with a QR code), API tokens, and the organization's members and invitations. The organization's page also has the maintenance window, with the choice to let the service [compact databases automatically](../reference/operating.md#automatic-compaction) inside it.

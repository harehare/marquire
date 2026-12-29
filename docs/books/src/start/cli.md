# Command Line

The binary that runs the service is also its client. It saves the URL and a token in your user config directory; `MARQUIRE_URL` and `MARQUIRE_TOKEN` override them. The password is read from a prompt, from `MARQUIRE_PASSWORD`, or from stdin.

| Command | What it does |
| --- | --- |
| `signup`, `login`, `logout`, `whoami` | Your account |
| `db ls \| create <name> \| rm <db>` | Databases |
| `db access <db> [<email> none\|read\|write\|default]`, `member access [none\|read\|write]` | What each member may do with a database, and the organization's default: [access](../guides/organizations.md#access-to-each-database) |
| `db branch <db> <name> [-ttl 72h]` | A branch that deletes itself, starting as the database is now: [branches](../guides/branches.md) |
| `db detach <branch>` | Keep a branch that shares its source's pages: it becomes a database of its own |
| `db review ls\|request\|show\|approve\|close`, `db require-review <db>` | [Review a branch before it is merged](../guides/branches.md#review-before-merging) |
| `db revert <branch>` | Undo the branch's newest merge on the database it was made from, keeping what that database changed since. Both are stopped meanwhile |
| `db diff <before> <after> [-p]` | Which documents differ between two databases, by their blocks. For a branch: the database it was made from, then the branch. It reads both with a query each, and sees documents only. `-p` also shows what changed in each document, the first 20, at a few queries each |
| `db merge <branch>` | Publish a branch on the database it was made from, by document path. A conflict merges nothing and lists the paths: [branches](../guides/branches.md#merge-a-branch-and-reset-it) |
| `db reset <branch> [-to-fork]` | Throw a branch's changes away: back to its source as it is, or to where it was cut |
| `db protect <db>`, `db unprotect <db>` | Refuse (or allow again) every direct write to a database and its deletion; it changes by merging a branch: [branches](../guides/branches.md#protect-a-database) |
| `db checks <db> [-run]`, `db checks <db> add\|rm <check>` | Find broken links and the like, by themselves or now; exits with 1 if something is found: [checks](../guides/checks.md) |
| `db compact <db>` | Reclaim the dead space in the store. The database is stopped meanwhile: [operating](../reference/operating.md#dead-space) |
| `db insights <db> [-sort total_time\|count\|max_time\|errors\|bytes_out] [-days 7] [-n 20]` | What the database was asked, by the shape of the statement: [insights](../guides/insights.md) |
| `db search-log <db> on\|off` | Keep what is searched for in the database (off by default; turning it off deletes it): [search log](../guides/insights.md#what-people-search-for) |
| `db semantic-search <db> on\|off` | Search by meaning as well as by word: [search](../guides/knowledge-base.md#search) |
| `db document-history <db> on\|off` | Keep [earlier versions](../guides/knowledge-base.md#earlier-versions) of the documents (off by default) |
| `history <db> <path> [-show v \| -diff v \| -clear]` | The versions kept of a document; print one, or what it changed; `-clear` forgets them for good (`-clear -all`: of every document) |
| `history <db> -deleted` | The deleted documents that can be restored |
| `restore-doc <db> <path> [-version v]` | Put a version back; a deleted document needs none |
| `db searches <db> [-empty] [-days 7] [-n 20]` | What was searched for; `-empty` shows only what found nothing |
| `db wake <db> [-wait]` | Start a database that is scaled to zero. With `-wait`, show its phase until it serves queries |
| `query <db> "SELECT ..."` | Run SQL (`-f file`, or `-f -` for stdin). A table on a terminal, JSON to a file or another program; `-o table\|json\|csv` chooses |
| `query <db> -saved <name>` | Run a [saved query](../guides/console.md#saved-queries), by its name or ID. One that someone else shared is shown before it runs |
| `query -read-only <db> "<query>"` | Have the database refuse a statement that would change anything, even if you may. Works with `-f` and `-saved` too, for SQL you did not write |
| `db queries <db>` | List the saved queries: yours, and those shared with you |
| `upload [-prune] <db> <dir\|file>...` | Upload Markdown files. `-prune` then deletes the documents the directories no longer hold |
| `import <db> <archive>` | Import a `.zip` or `.tar.gz` of Markdown |
| `docs <db> [prefix]` | List documents |
| `search <db> "words"` | Full-text search, best match first. A match is shown as `path#section`, the section being the headings above it |
| `search -all "words" [-n 5] [-wake]` | The same in every database except branches, shown as `database:path#section`. Those that are not running are named and left out unless you give `-wake`. Each database searched counts as a query |
| `rm-doc <db> <path>` | Delete a document |
| `token ls \| create \| rm` | [API tokens](../guides/tokens.md) |
| `ci ls \| add <owner/repo> -db a \| rm <id> \| token` | [Let GitHub Actions workflows in without a stored secret](../guides/tokens.md#github-actions-without-a-stored-secret) |
| `session ls \| rm <id> \| rm-others` | Where you are signed in |
| `backup ls \| create \| restore \| download` | Backups; a restore creates a new database |
| `usage`, `activity` | This month's usage and the audit log |
| `member`, `invite`, `password` | Organization and password |
| `webhook` | [Webhooks](../guides/webhooks.md) |

`<db>` is a database name or ID.

## Help

`marquire help` lists the commands, `marquire help db` those under one, and `marquire help db insights` (or `marquire db insights -h`) the flags of one. None of it needs a sign-in.

## In scripts

- Lists are laid out for people, with times in your own time zone. Add `--json` for a program to read; the times are then UTC.
- What a command found or made goes to stdout; what it says about it goes to stderr.
- The exit code is `0` when it worked, `1` when it failed, and `2` when the command itself was mistyped.

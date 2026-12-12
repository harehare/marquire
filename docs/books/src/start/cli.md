# Command Line

The binary that runs the service is also its client. It saves the URL and a token in your user config directory; `MARQUIRE_URL` and `MARQUIRE_TOKEN` override them. The password is read from a prompt, from `MARQUIRE_PASSWORD`, or from stdin.

| Command | What it does |
| --- | --- |
| `signup`, `login`, `logout`, `whoami` | Your account |
| `db ls \| create <name> \| rm <db>` | Databases |
| `query <db> "SELECT ..."` | Run SQL (`-f file`, or `-f -` for stdin) |
| `upload <db> <dir\|file>...` | Upload Markdown files |
| `import <db> <archive>` | Import a `.zip` or `.tar.gz` of Markdown |
| `docs <db> [prefix]` | List documents |
| `search <db> "words"` | Full-text search |
| `rm-doc <db> <path>` | Delete a document |
| `token ls \| create \| rm` | [API tokens](../guides/tokens.md) |
| `session ls \| rm <id> \| rm-others` | Where you are signed in |
| `backup ls \| create \| restore \| download` | Backups; a restore creates a new database |
| `usage`, `activity` | This month's usage and the audit log |
| `member`, `invite`, `password` | Organization and password |
| `webhook` | [Webhooks](../guides/webhooks.md) |
| `mcp` | [MCP server](../guides/mcp.md) |

`<db>` is a database name or ID. `marquire help-user` lists everything.

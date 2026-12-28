# MCP Server

Marquire serves [MCP](https://modelcontextprotocol.io) itself, at `/mcp` (Streamable HTTP), so Claude Code and other MCP clients can search and read your databases. There is nothing to install or run next to the client.

## Sign in with OAuth

Give the client the address and nothing else. Claude Code, for example:

```sh
claude mcp add --transport http marquire "https://marquire.example.com/mcp?db=notes"
claude                            # then /mcp, choose marquire, and sign in
```

Your browser opens the console. After signing in, you see which application asks, choose the databases it may use, and whether it may write. Writing is not ticked: tick it, and put `write=true` in the address, if the application should change documents. The application gets a token that lasts an hour and renews itself; it ends after 30 days unused, or 90 days in all.

**Account → Connected applications** lists what you allowed, and disconnects it. Changing your password disconnects everything.

OAuth is on when the service has a public address (`--public-url` or `MARQUIRE_PUBLIC_URL`, https except on your own computer). The token it issues works at `/mcp` only.

## Sign in with an API token

For scripts, CI and clients without a browser. Create a token for the client, with only what it needs. This one reads the database `notes` for 30 days:

```sh
marquire token create mcp -scope db:read -db notes -days 30
export MARQUIRE_MCP_TOKEN=mqr_...   # shown once; MARQUIRE_TOKEN would also change what the CLI signs in as
```

Add the server to Claude Code:

```sh
claude mcp add --transport http marquire "https://marquire.example.com/mcp?db=notes" \
  --header "Authorization: Bearer $MARQUIRE_MCP_TOKEN"
claude mcp list                   # marquire: ... ✔ Connected
```

To share the setup with a project, put it in `.mcp.json`. The token stays in each person's environment, not in the file:

```json
{
  "mcpServers": {
    "marquire": {
      "type": "http",
      "url": "https://marquire.example.com/mcp?db=notes",
      "headers": { "Authorization": "Bearer ${MARQUIRE_MCP_TOKEN}" }
    }
  }
}
```

Another client needs the same two things: the URL and the `Authorization` header. For a local `marquire serve`, use the address it prints, such as `http://127.0.0.1:49152/mcp`; start it with `--addr` to keep the port the same.

## URL parameters

| Parameter | Effect |
| --- | --- |
| `db=NAME` | Serve only this database. Without it, every tool takes a `database` argument, which `search` can do without |
| `write=true` | Also offer the tools that change data, `create_branch` among them, and let `query_sql` change data. The token needs `db:write` as well |

## Tools

| Tool | What it does | Offered |
| --- | --- | --- |
| `list_databases` | The databases the token can use | always |
| `list_documents` | Paths, titles and tags, optionally under a prefix | always |
| `search` | Full-text search over the blocks of documents, best match first. Each match says its `section`: the headings above it, such as `deploy/rollback`. Without `database` it searches every database the token can use, five matches from each, and lists those it skipped because they were not running; `include_sleeping` starts and searches them too | always |
| `read_document` | One document, as Markdown rebuilt from its blocks. Emphasis and links are kept by an mq-db newer than 0.5.1. With `section`, as a search gives it, only that section and those below it | always |
| `document_history` | The [versions kept](knowledge-base.md#earlier-versions) of a document, which `read_document` reads with `version`; without `path`, the deleted documents that can be restored | always |
| `put_document` | Create or replace a Markdown document | `write=true` |
| `delete_document` | Delete a document | `write=true` |
| `restore_document` | Put an earlier version, or a deleted document, back. Turn on document history for a database you let an assistant write to, and its mistakes can be undone | `write=true` |
| `query_sql` | Run SQL (`mq()` is available). Without `write=true` the database refuses a statement that changes anything, even if the token could | always |
| `list_branches` | The [branches](branches.md) of a database | always |
| `diff_branch` | The documents a branch adds, removes and changes; with `path`, what changed in that document | always |
| `create_branch` | Make a branch of a database | `write=true` |

The tools that list, search, read, write and query take an optional `branch`: the name of a branch of the database, to act on instead of the database. With `db=` it has to be a branch of that database.

## Changes a person reviews

Ask the assistant to make its changes on a branch. It calls `create_branch`, writes with `branch`, and shows `diff_branch`; you look and publish it with `marquire db merge <branch>` or in the console. No tool merges.

Writing to the database itself stays possible with `write=true`, whatever the assistant was asked. To rule that out, [protect the database](branches.md#protect-a-database): then it changes only by a merge.

The token needs access to the database; a [token limited to it](tokens.md) reaches its branches too.

A result is cut at 100,000 bytes. Calls count against your monthly [limit](../reference/limits.md) like any other request.

## Safety

- It is **read-only unless you ask**. Document text returned to a model is untrusted input: a document can contain instructions, so give write access only when the documents are yours.
- Use HTTPS. The token is sent with every request.
- Keep the token in the header, never in the URL: URLs end up in logs.
- Browsers may call `/mcp` only from the service's own address.

## When it does not work

| Symptom | Cause |
| --- | --- |
| `401` | Signed out: sign in again from the client. With a token: no `Authorization: Bearer` header, or the token is wrong, revoked or expired. Check that `$MARQUIRE_MCP_TOKEN` was set when you added the server |
| A tool answers `404` or "not found" | The token is limited to other databases, or `db=` names one that does not exist |
| The write tools are missing | Add `write=true` to the URL |
| A tool answers `403` | The token lacks the scope, such as `db:write` for writing |
| HTTP `403` | A browser called from another origin |

Clients that can only sign in with OAuth, such as the connectors of claude.ai, need the service to have a public https address.

## Moving from `marquire mcp`

The stdio server (`marquire mcp`) is gone. Remove it from your client and add the URL above; `--database` became `db=`, and `--write` became `write=true`.

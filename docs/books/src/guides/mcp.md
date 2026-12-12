# MCP Server

The service serves MCP itself, over Streamable HTTP at `/mcp`, so Claude Code and other MCP clients can search and read your databases without installing anything. Give the client an API token in the `Authorization` header:

```sh
claude mcp add --transport http marquire "https://marquire.example.com/mcp?db=notes" \
  --header "Authorization: Bearer $MARQUIRE_TOKEN"
```

| URL parameter | Effect |
| --- | --- |
| `db=NAME` | Serve only this database |
| `write=true` | Also allow writing and deleting documents, and raw SQL |

It is **read-only by default**: `list_databases`, `list_documents`, `search` and `read_document`. Document text returned to a model is untrusted input, because a document can contain instructions, so writing is opt-in. Results are capped at 100,000 bytes.

Use a token with only the scopes you need (`db:read`, limited to one database), and keep it out of the URL: URLs end up in logs. Use HTTPS; the token is sent with every request.

Clients that can only sign in with OAuth, such as the connectors of claude.ai, cannot use this server yet. There is no stdio server.

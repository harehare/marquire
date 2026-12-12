# MCP Server

`marquire mcp` lets Claude Desktop, Claude Code and other MCP clients search and read your databases over stdio. It uses the token saved by the command line, so it can do nothing that token cannot.

```sh
claude mcp add marquire -- marquire mcp -db notes
```

| Flag | Effect |
| --- | --- |
| `-db NAME` | Serve only this database |
| `-write` | Also allow writing and deleting documents, and raw SQL |

It is **read-only by default**: `list_databases`, `list_documents`, `search` and `read_document`. Document text returned to a model is untrusted input, because a document can contain instructions, so writing is opt-in. Results are capped at 100,000 bytes.

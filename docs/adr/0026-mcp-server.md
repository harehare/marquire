# ADR-0026: MCP server

`marquire mcp` is a stdio MCP server (newline-delimited JSON-RPC 2.0, no dependencies) so Claude Desktop, Claude Code and other MCP clients can search and read a user's databases.

- It is a client of the public API (`client` package) using the CLI's saved token, so it can do nothing the token cannot. Scoped tokens (ADR-0021) limit it further.
- **Read-only by default**: `list_databases`, `list_documents`, `search`, `read_document`. `-write` adds `put_document`, `delete_document` and `query_sql`. Document text returned to a model is untrusted input (a document can contain instructions), so writing is opt-in and the server's `instructions` say document text is data.
- `-db NAME` pins every tool to one database and removes the argument.
- Results are capped at 100,000 bytes. `read_document` rebuilds text from blocks, so it may differ in formatting from the uploaded file.

Claude Code: `claude mcp add marquire -- marquire mcp -db notes`.

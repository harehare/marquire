# ADR-0026: MCP server

The control plane answers MCP over Streamable HTTP at `POST /mcp` (`mcpserver.Handler`, no dependencies), so MCP clients can search and read a user's databases.

- There are no sessions and no server-sent stream: one message, one JSON answer, so any process can take any request. `GET` and `DELETE` answer 405.
- Every tool calls the public API in the same process with the caller's bearer token (`client` package), so it can do nothing the token cannot, and authentication, scopes, quotas and the audit log apply as for any API call. Scoped tokens (ADR-0021) limit it further.
- **Read-only by default**: `list_databases`, `list_documents`, `search`, `read_document`. `?write=true` adds `put_document`, `delete_document` and `query_sql`. Document text returned to a model is untrusted input (a document can contain instructions), so writing is opt-in and the server's `instructions` say document text is data.
- `?db=NAME` pins every tool to one database and removes the argument.
- Results are capped at 100,000 bytes. `read_document` returns Markdown from `export_markdown()`, rebuilt from blocks: inline markup is lost and formatting may differ from the uploaded file.
- A request with a foreign `Origin` is refused (DNS rebinding).
- Bearer tokens: an API token, or one an application got by signing in with OAuth ([ADR-0034](0034-oauth-for-mcp.md)).
- A stdio server (`marquire mcp`) existed first and was removed: the remote server needs no binary or saved token on the client.

Claude Code: `claude mcp add --transport http marquire https://HOST/mcp --header "Authorization: Bearer TOKEN"`.

## Protocol revisions (updated 2026-12-12)

`/mcp` serves 2026-07-28, which has no handshake, beside 2025-06-18 and 2025-03-26, which begin with `initialize`. A request is of the newer one when it names its revision in `_meta` or in `MCP-Protocol-Version: 2026-07-28`; the older behaviour is otherwise unchanged. In the newer one the headers `MCP-Protocol-Version`, `Mcp-Method` and, for a tool call, `Mcp-Name` must agree with the body, and `server/discover` and `tools/list` say their answers are private and good for five minutes. Claude Code 2.1.346 connects with it.

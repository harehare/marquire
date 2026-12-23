# Tokens and Scopes

A token belongs to one user in one organization. It has scopes, an optional expiry and an optional list of databases.

| Scope | For |
| --- | --- |
| `db:read` | Reading and querying |
| `db:write` | Uploading and deleting documents |
| `db:admin` | Managing databases |
| `org:admin` | Managing the organization |

What a token can actually do is its scopes intersected with your role, checked on every request.

```sh
marquire token create -name ci -scope db:read -db docs -days 30
```

A token limited to databases reaches them and their [branches](branches.md), answers `404` for any other database, and cannot be combined with `org:admin`. The secret is shown once; only a hash is stored.

## Limit a token to addresses

A token that CI or a server holds can be limited to the addresses it runs from. A request with it from any other address gets `403` (`ip-not-allowed`), on the API, the query path and MCP, even if the secret leaks.

```sh
marquire token create -name ci -scope db:write -db docs -from 203.0.113.0/24,198.51.100.9
marquire token ls                  # the FROM column says where each may be used
```

- Addresses and CIDR ranges, at most 20. The organization's own [allowlist](api.md) still applies: a request must pass both.
- The address of the person who makes the token does not have to be on the list; it is the token's users who are limited.
- It is for API tokens. Sign-ins (sessions) are not limited this way, and a token cannot be changed afterwards: make a new one and revoke the old.
- The API takes `allowed_cidrs` in the body of `POST /v1/tokens`; the SDKs take it as `allowedCidrs` (TypeScript) and `TokenOptions.AllowedCIDRs` (Go). The console has an "Where it may be used from" field.

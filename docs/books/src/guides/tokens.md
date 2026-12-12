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

A token limited to databases answers `404` for any other database, and cannot be combined with `org:admin`. The secret is shown once; only a hash is stored.

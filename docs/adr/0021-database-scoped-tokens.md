# ADR-0021: Tokens limited to databases

- Status: accepted
- Date: 2026-12-07

## Decisions

**1. A token carries `database_ids`.** Empty means all of the organization's databases (as before). Otherwise only the databases listed. It is not embedded in the scope string (a `db:read:<id>` form was rejected because it complicates scope validation). The column is `tokens.database_ids` (comma-separated, migration 0009).

**2. A limited token can reach a narrow set of places, and everything else is denied (deny by default).**
- `GET /me` and `GET /databases` (the handler filters the list).
- Under `/databases/{id}` (queries, documents, backups, policies and so on) when `{id}` is one of its databases. Any other database gives **404** (indistinguishable from a missing one). The gateway does the same.
- Everything else is 403: creating databases, `/restore` (it creates a new database), `/tokens`, `/orgs`, `/usage`, `/operations` and `/backups/{id}`.

**3. Conditions at issue time.** It cannot be combined with `org:admin` (422). A database that is not in the organization gives 422. A limited token cannot create a token beyond its range (`/tokens` is 403 for it anyway). At most 20 entries, no duplicates (400).

**4. UI.** On Tokens, the page explains permissions and offers a "which databases" choice. The token that a database's Connect card creates is limited to that database.

## Limits (honestly)
- A limited token cannot read operations (`/operations`). Creating a backup returns an operation, but its progress must be seen with an unlimited token. Adding a check that matches an operation to its database would allow it.
- Filtering the list happens inside the page that was fetched, so a page may come back short (the next-page token is still attached).
- Deleting a database leaves its ID in the token's `database_ids` (harmless: no database matches).

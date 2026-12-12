# ADR-0009: Identifiers are UUIDv7; names are renamable labels

- Decision: every resource (user, organization, token, database, backup, operation) has a UUIDv7 ID in lowercase canonical form. URLs address resources by ID (`/databases/{id}`). A database `name` is a label, unique within an organization, and can be changed with `PATCH`.
- Reasons:
  - IDs sort by time, so keyset paging and indexes behave well.
  - It is a standard format, usable from any language, and hard to guess (another tenant's ID is hard to hit).
  - If the name were the ID, a rename would break routing, sharing and backup references.
- Cost: an ID reveals its creation time. That is acceptable here.
- Storage: `TEXT` for portability, not PostgreSQL's `uuid` type ([ADR-0008](0008-storage-abstraction.md)). Input is checked with a regular expression: a bad format returns 400, a missing resource 404.
- Tokens use a different format (`mqr_<prefix>_<secret>`). They are secrets, not IDs.
- Dependency: `github.com/google/uuid`, only to generate UUIDv7. The standard library lacks it, and it is less error-prone than our own.

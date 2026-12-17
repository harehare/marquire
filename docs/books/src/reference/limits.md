# Plan Limits

Limits apply per organization.

| | Free | Pro |
| --- | --- | --- |
| Databases | 3 | 50 |
| Backups per database | 5 | 100 |
| API tokens | 20 | 200 |
| Members | 3 | 50 |
| Queries per UTC month | 10,000 | 1,000,000 |
| Storage (databases and backups) | 100 MB | 10 GB |
| Memory of each running database | 256 MiB | 2 GiB |
| CPU of each running database | 0.5 core | 2 cores |

Going over returns `403 quota-exceeded`. Owners and admins get an email at 80% and 100% of the monthly query limit. A platform operator changes an organization's plan, or sets limits for it alone. A service can define other plans.

A database that uses more memory than its limit is stopped and starts again; queries fail meanwhile.

At the storage limit, document writes, imports, manual backups and restores are refused, and SQL runs
read-only (the answer carries `X-Marquire-Storage-Full: true`). Reading and deleting still work, and
scheduled backups still run. A database file does not always shrink when documents are deleted, so
delete a database or a backup to free space. Sizes are measured about once a minute, and once more before an idle
database stops, so usage can pass the limit by a little.

## Suspension

A platform operator can suspend an organization, for abuse or a breach of the terms. A suspended organization cannot add or change anything: its API tokens and the gateway answer `403 org-suspended`, and so does everything that writes. People signed in to the console can still look around, see why in the banner, and delete databases, backups and tokens. The contents of backups (export and download) are closed. Suspending and lifting it are recorded in the organization's activity log (`org.suspend`, `org.resume`).

A platform operator can also suspend a user. Every token of theirs then answers `403 user-suspended`, in every organization, and so does signing in. Their organizations and the other members are untouched; suspend the organization as well to close its data. The change is recorded in the audit log of the operator's organization (`user.suspend`, `user.resume`).

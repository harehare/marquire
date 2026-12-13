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

Going over returns `403 quota-exceeded`. Owners and admins get an email at 80% and 100% of the monthly query limit. A platform operator changes an organization's plan.

At the storage limit, document writes, imports, manual backups and restores are refused, and SQL runs
read-only (the answer carries `X-Marquire-Storage-Full: true`). Reading and deleting still work, and
scheduled backups still run. A database file does not always shrink when documents are deleted, so
delete a database or a backup to free space. Sizes are measured about once a minute, and once more before an idle
database stops, so usage can pass the limit by a little.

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
| Always-on databases | 0 | 5 |
| Branches at once | 2 | 20 |
| Queries allowed over the monthly limit | 0% | 10% |
| Longest one request may run | 10 s | 60 s |
| Requests in flight, over all databases | 32 | 256 |
| Data requests a second (burst of twice that) | 20 | 200 |

Going over returns `403 quota-exceeded`. Where a plan allows an overage (`query_overage_percent`), queries are refused only after the monthly limit plus that percent. Those past the limit carry `X-Marquire-Over-Limit: true`, and the emails at 80% and 100% still come. Owners and admins get an email at 80% and 100% of the monthly query limit. A platform operator changes an organization's plan, or sets limits for it alone. A service can define other plans.

Past the requests in flight or the requests a second, the answer is `429 too-many-requests` with `Retry-After`; the request did not run, so send it again. The SDKs do. They do the same with a `503`, but not with a `502`: the database stopped answering after a statement that may change something was sent, so it may have taken effect. Look before you send it again. A database can set a shorter time for itself with `config.timeout_s`, not a longer one.

No file of a database may grow past twice the storage limit (at least 256 MiB): a write beyond that fails at once, without waiting for the next measurement. A database that has reached that size can be read, but no statement can change it, not even one that removes rows; compact it (`marquire db compact`, needs `db:admin`), which is allowed although the organization is over its storage limit. While the host of a database is short of disk, it takes no writes (document writes and imports answer `503`, and SQL runs read-only with `X-Marquire-Storage-Full: true`).

A database that uses more memory than its limit is stopped and starts again; queries fail meanwhile.

At the storage limit, document writes, imports, manual backups and restores are refused, and SQL runs
read-only (the answer carries `X-Marquire-Storage-Full: true`). Reading and deleting still work, and
scheduled backups still run. A database file does not always shrink when documents are deleted, so
delete a database or a backup to free space. Sizes are measured about once a minute, and once more before an idle
database stops, so usage can pass the limit by a little.

## Suspension

A platform operator can suspend an organization, for abuse or a breach of the terms. A suspended organization cannot add or change anything: its API tokens and the gateway answer `403 org-suspended`, and so does everything that writes. People signed in to the console can still look around, see why in the banner, and delete databases, backups and tokens. The contents of backups (export and download) are closed. Suspending and lifting it are recorded in the organization's activity log (`org.suspend`, `org.resume`).

A platform operator can also suspend a user. Every token of theirs then answers `403 user-suspended`, in every organization, and so does signing in. Their organizations and the other members are untouched; suspend the organization as well to close its data. The change is recorded in the audit log of the operator's organization (`user.suspend`, `user.resume`).

## Scaling to zero

A database that gets no query for `idle_after_s` seconds (5 minutes unless you say otherwise) is stopped and costs nothing; the next query starts it, and the answer carries `X-Marquire-Cold-Start: true`.

```sh
# wait an hour before stopping
curl -X PATCH $ADDR/v1/databases/$DB_ID -H "authorization: Bearer $TOKEN" -H "If-Match: \"1\"" \
  -H 'content-type: application/json' -d '{"config":{"idle_after_s":3600}}'
```

- At least 30 seconds, at most a day. `0` keeps the database running and never stops it: the plan limits how many (`max_always_on_databases`, none on `free`).
- `POST /v1/databases/{id}/wake` starts a stopped database at once and returns `202` with `{"state": "starting"}` (or `running`), the instance's `phase` (`stopped`, `starting`, `running`, `failed`) and, while it starts, `retry_after_seconds`: call it again after that until it says `running` (`marquire db wake <db> -wait` and the SDKs' `wake_and_wait` do). It is not a query and does not count against the monthly allowance. The console calls it when the query or search tab opens; call it yourself just before a job that will query.

## What is metered

`GET /v1/usage` (and the console's Usage page) reports, per day and per database: queries, errors, data returned, **running seconds** (what the database was up, so an always-on one counts all month and a scaled-to-zero one almost nothing) and **cold starts** (queries that waited for the database to start). Counts reach it within about a minute. For the running month it also gives a **forecast**: the queries by month's end if they keep coming at the pace so far, and the day the limit is passed at that pace (`forecast.projected_queries`, `forecast.reaches_limit_on`; a straight line, only after the first day, and only for the whole organization). The Usage page shows it as a notice.

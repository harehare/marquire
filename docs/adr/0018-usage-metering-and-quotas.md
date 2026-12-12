# ADR-0018: Usage metering and quotas (stage 8)

- Status: accepted (stage 8). Replicas and storage separation are **not built, waiting on mq-db** (see below)
- Date: 2026-12-06

## Decisions

**What is measured**: per organization, per database, per UTC day: queries, errors, bytes returned and seconds the database was running. The table is `usage_daily` (added to, not appended).
- **Queries**: those the gateway sent to a database. Not counted: authentication failures, missing permissions, other tenants, missing databases, load shedding (429), open circuit (503) and quota exceeded (403).
- **Errors**: queries where mq-db returned 5xx or could not be reached. A 4xx (a mistyped query) is the user's result and is not counted.
- **Bytes**: the size of the body returned to the user.
- **Running seconds**: the gateway's sweep loop checks running instances every second and adds the elapsed seconds. One addition is at most 60 seconds (time while stopped is not billed). It is a sample, so just after a start and just before a stop it can be off by up to one sampling interval.

**Writes are delayed.** Counts accumulate in memory and are added every 30 seconds (and at shutdown). Queries do not wait on a store write. On failure they accumulate again. Cost: a crash loses up to 30 seconds, and the display lags by up to 30 seconds. If used for billing, a stronger method (an append log) is needed.

**The plan holds a monthly query limit** (free 10,000, pro 1,000,000). Exceeding it returns 403 `quota-exceeded` until next month (UTC). It is the same code as the other quotas (database count and so on).
- The limit is checked **in-process**. At the first use in a month it starts counting from the store's total plus the unwritten part, and rereads every 5 minutes. With several gateways, each may let through up to the limit until the reread.
- **A broken meter is not an outage**: if the plan or the store's total cannot be read, requests pass (with a warning in the log).

**API**: `GET /v1/usage?month=YYYY-MM&database_id=` returns totals, per-database and per-day figures. The organization's `limits.max_queries_per_month` and `usage.queries_this_month` are returned too. The console shows a table on the organization page.

## Not built (waiting on mq-db)
- **Read replicas** (G13): there is no `read_only` start (one that takes no exclusive lock) and no way to follow files a writer changed. Today there is one process per database, and no way for two mq-db processes to open the same file. When it lands, `instances` becomes one-to-many and the gateway's `wake` spreads read queries (SQL `SELECT`) across them.
- **Separating compute and storage** (G16): the store is assumed to be a local file, so workers cannot be swapped or moved to another host. "Unpack at start, write back at stop" would be a workaround that hides what mq-db lacks, so we do not do it.
- **Usage-based billing itself**: measuring only. Invoicing and payment are out of scope.

## Limits
- Metering is up to 30 seconds late and loses a little in a crash. Running seconds are samples.
- The monthly limit is per process, shared with a delay of up to 5 minutes.
- Deleting a database leaves its usage rows (for billing). The list shows them as `(deleted)`.

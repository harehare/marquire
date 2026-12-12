# ADR-0022: Measuring database size and showing usage

- Status: accepted
- Date: 2026-12-07

## Decisions

**1. The agent measures size.** For each running instance, once a minute the agent reads mq-db's `/version` (with the monitor key, which cannot read data) and sends `store_bytes` and `documents` in its normal report. The interval is `Config.MeasureEvery` (default 1 minute, negative disables). No mq-db change is needed (`/version` already exists).

**2. Stored in `instances`** (`store_bytes`, `documents`, `measured_at`, migration 0010). A report without a measurement does not erase the last reading. A stopped database keeps its last reading. If never measured it is NULL (the UI shows "—").

**3. How it is shown.** `GET /usage` `databases[]` gained `size_bytes`, `document_count` and `measured_time` (optional; absent before a measurement). Databases with 0 queries are listed too. The UI shows it in the database list (size, document count), the database detail (daily chart, size) and the organization page (daily chart, per-database table).

**4. Warnings.** Query count, database count, token count and member count raise a notice at 80% of the limit and an error display at 100% (from `/me`'s `limits` and `usage`; a UI-only decision, the API is unchanged).

## Limits (honestly)
- Size is the store file's bytes and excludes the WAL and backups. It is not total disk use.
- It is a once-a-minute reading, so it does not show right after a write.
- Plans have no size limit yet, so there is no warning for it. Adding one means a new `plan.Limits` field enforced at the gateway or write path (to be decided together with mq-db's G12 resource limits).
- The daily chart covers the current month only. Past months are available from `GET /usage?month=` but cannot be chosen in the UI.

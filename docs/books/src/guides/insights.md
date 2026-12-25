# Query insights

Insights show what a database was asked and how it fared, so you can find the statement that is slow, the one that runs a million times a day, and the one that keeps failing.

```sh
marquire db insights docs                      # the last 7 days, by total time
marquire db insights docs -sort count -days 1 -n 10
```

```
QUERIES  ERRORS  TOTAL   AVG    MAX     STATEMENT
1200     3       1m30s   75ms   2.4s    select path from documents where path = ?
```

The same is in the console (the **Insights** tab of a database), at `GET /v1/databases/{id}/insights`, and in the SDKs (`insights` in TypeScript and Python, `Insights` in Go).

## Shapes, not values

A statement is reduced to its shape: strings, numbers and blobs become `?`, a list of values (`IN (1, 2, 3)`) becomes one `?`, comments are dropped, and keywords and names are lower-cased. `WHERE path = 'a.md'` and `WHERE path = 'b.md'` are one row, and **the values are never stored**. Quoted names are kept: they are the schema, not data.

The one exception is the [search log](#what-people-search-for), which is off until you turn it on.

Ordering is by `total_time` (the default, what costs the most), `count`, `max_time`, `errors` or `bytes_out`.

## What is counted

- Every statement sent to `/sql` and `/sql/batch` that reached the database, with the time the database took, whether it answered with an error (4xx, 5xx, or no answer), and how many bytes it returned. A request the gateway refused (no scope, over the monthly allowance, too many in flight) is not a statement of the database, and is not counted.
- Documents written with `PUT /documents` and imports are not SQL, and are not in insights.
- Figures lag by tens of seconds, like usage.

## Limits

- A database keeps at most **200 shapes a day**. A program that puts its values in the text without placeholders would otherwise make a row for each; past 200 the rest are counted together as `other`.
- Figures are kept for **30 days**. The API clamps an older `from`.
- A token needs the `db:read` scope for the database, like a query. Insights do not wake a stopped database.

## What people search for

A search that finds nothing is a document you have not written. Turn the search log on for a database to see them:

```sh
marquire db search-log docs on       # needs db:admin
marquire db searches docs -empty     # what found nothing in the last 7 days
```

```
SEARCHES  FOUND NOTHING  QUERY
14        14             vpn setup
```

It is also in the console (the **Insights** tab), at `GET /v1/databases/{id}/searches`, and in the SDKs (`searches` in TypeScript and Python, `Searches` in Go).

- **It keeps the words themselves**, so tell the people who search. It never keeps who searched, but whoever can read the database can read the log.
- It counts searches from the console, `marquire search`, the SDKs and the MCP `search` tool. A `match()` written in SQL is not one.
- Searches that differ only in case or spacing are one row, cut at 200 characters. A database keeps at most 500 different searches a day, for 30 days.
- Turning it off deletes what was kept. A branch or a restore starts with it off.

## OpenTelemetry

The gateway also exports the statements in the general terms of the OpenTelemetry database conventions, so a tracing or metrics backend you already use sees them:

- on the request's span: `db.system.name` (`mq-db`), `db.operation.name` (`SELECT`, `INSERT`, ...) and `db.query.text` (the shape, with no values);
- the metric `marquire.gateway.query.duration` (seconds), labelled only with `db.operation.name` and `result` (`ok` or `error`). A statement or a database is too many distinct values for a label, so per-statement figures are in insights, not in the metric.

# Webhooks

Organization admins can register up to 10 HTTPS endpoints that receive signed JSON events: `operation.succeeded`, `operation.failed`, `member.joined`, `review.requested`, `review.approved`, `alert.opened`, `alert.resolved` and `webhook.test` (or `*` for all).

```sh
marquire webhook create https://example.com/hooks -events operation.failed
```

## Verify the signature

Each delivery has a header:

```text
Marquire-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "<unix>.<body>">
```

The key is the webhook's secret (`whsec_...`), shown once. Reject old timestamps.

## Alerts

`alert.opened` comes once when a problem begins, and `alert.resolved` once when it is over. `data.alert` has the `kind`, the `database_id` (absent when it is about the organization) and a `detail`:

| `kind` | The problem |
|---|---|
| `backup.failed` | The last backup of a database failed. Over with the next good one |
| `backup.skipped` | A scheduled backup was due, and the database has as many as the plan allows |
| `database.down` | A database cannot start |
| `check.found` | A [check](checks.md) found something, or could not run. `check` says which: each opens and ends on its own |
| `storage.near`, `storage.full` | The organization's storage is over 80%, or at the limit. The end of `storage.near` is not sent |

`GET /v1/alerts` lists the problems open now. Owners and admins are [mailed](../reference/operating.md#mail-about-problems) about the same.

## Delivery

A `2xx` response is success; redirects are not followed. Failures are retried after 30 seconds, 2 minutes, 10 minutes, 1 hour and 6 hours, with identical bytes. URLs must be `https` and name a public host.

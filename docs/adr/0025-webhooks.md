# ADR-0025: Webhooks

Organization admins register HTTPS endpoints (max 10 per organization) that receive signed JSON events: `operation.succeeded`, `operation.failed`, `member.joined`, `webhook.test` (or `*`).

- **Outbox.** Events are written to `webhook_deliveries` in the same transaction as the change (operation finish, invitation accept), so an event exists if and only if the change committed. A worker claims due rows with a lease (`FOR UPDATE SKIP LOCKED` on PostgreSQL) and posts them.
- **Signing.** `Marquire-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "<unix>.<body>">` with a per-webhook secret (`whsec_…`), sealed at rest and shown once. Receivers should reject old timestamps. Retries send identical bytes.
- **Retries.** After 30s, 2m, 10m, 1h and 6h; the sixth failure marks the delivery `failed`. Finished deliveries are kept 14 days. A 2xx is success; redirects are not followed.
- **SSRF.** Endpoints are user-chosen, so URLs must be https and name a public host, and the dialer refuses loopback, private, link-local (metadata), CGNAT and other non-public addresses at connect time, which defeats DNS tricks. `--webhook-allow-private` / `MARQUIRE_WEBHOOK_ALLOW_PRIVATE=1` lifts this for development only. Error texts and audit entries record the host, never the path or query, which may hold a secret.
- Deleting a webhook deletes its deliveries.

# Usage alert emails (same release)
`jobs.UsageAlerter` runs every 10 minutes (with the workers), sums each organization's queries for the UTC month and mails owners and admins at 80% and 100% of the plan's `MaxQueriesPerMonth`. `usage_alerts (org, month, threshold)` is claimed atomically, so each warning is sent once per month even with several processes. If usage jumps past both thresholds, only the 100% mail is sent. Thresholds are fixed.

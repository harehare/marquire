# Runbook: API availability (ApiAvailabilityFastBurn, ApiAvailabilitySlowBurn)

**Meaning**: the share of `/v1` requests returning 5xx is burning the monthly error budget (0.1%) faster than allowed.

1. Find the route: the dashboard panel "API requests by status class", and `sum by (route) (rate(marquire_http_requests_total{status_class="5xx"}[10m]))`.
2. Logs: filter by `trace_id`. Lines with `level=ERROR` carry the cause of an `internal error` (request bodies and tokens are never logged).
3. Common causes: the database (SQLite or PostgreSQL) is unreachable, the disk is full, mail sending is stuck (sign-up is designed not to fail, but it slows down).
4. Fix: remove the cause. Restarting the control plane leaves running databases' `mq-db` processes alive, but the gateway shares the process, so queries stop meanwhile ([ADR-0014](../adr/0014-gateway.md)).
5. Verify: the 5xx ratio returns to 0 and `marquire probe` succeeds.

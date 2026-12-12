# ADR-0015: Observability (stage 5)

- Status: accepted (stage 5)
- Date: 2026-12-06

## Decisions

**Instrumentation is OpenTelemetry, with two outputs.**
- Metrics: `GET /metrics` (Prometheus format). It needs a dedicated token (`MARQUIRE_METRICS_TOKEN`, or one generated at `<data>/metrics-token`) and must not be exposed publicly. Export over OTLP happens only when `OTEL_EXPORTER_OTLP_ENDPOINT` is set.
- Traces: OTLP/HTTP only. A request, its operation, the steps and the agent form one trace. The W3C `traceparent` is stored on the operation and instance rows, and the job and agent resume from it. The gateway forwards `traceparent` to mq-db (mq-db does not read it yet: G7).
- Reason: no vendor lock-in; the collector can be swapped. Dependencies added: the otel SDK and the Prometheus exporter (official, so we do not invent a metrics format).

**No IDs, emails or SQL in labels.** HTTP is recorded by the OpenAPI route template, not the raw path. The tenant ID goes only into log and span attributes, never into metrics (cardinality).

**Logs are JSON and redacted.** `trace_id` and `span_id` are added automatically. Values are hidden by key name (`token|secret|password|authorization|api_key|cookie|data_key|pepper`) and by shape (`mqr_…`). A redaction processor on the collector adds a second layer.

**The audit log is a hash chain.** Each row contains the hash of the previous one. `marquire audit verify` detects changes, deletions and reordering in the middle. **Truncating the tail cannot be detected by the chain alone**, so `audit anchor` saves the head hash somewhere the administrator cannot write, and `verify --anchors` checks against it. The application only inserts. A permission design that denies the database administrator UPDATE and DELETE is the operator's job (runbook: [audit-log-integrity](../runbooks/audit-log-integrity.md)). Email addresses are not recorded; a short hash refers to them.

**Agent liveness comes from polling.** Every poll updates `agents.last_seen_at`. An agent silent for 90 seconds is lost.

**SLOs** (alerts use multi-window burn rates): API availability 99.9% over 30 days, data path 99.5% (platform-caused failures only), 95% of creates within 120 seconds.

**Synthetic monitoring**: `marquire probe` really creates, queries and deletes a database and prints each step's seconds as JSON. It deletes what it created even if a step fails.

## Limits (honestly)
- The alert expressions have not been run with promtool. Tests only check that the metric names exist and that each alert has a runbook (`deploy/`). Load them in a staging Prometheus to confirm.
- The Grafana dashboard and the collector configuration have not been displayed or started on real systems either (only checked to parse as JSON and YAML, and for metric names).
- There is no backup-freshness alert yet (backups work now: ADR-0019). Free disk space assumes node_exporter.
- mq-db has no metrics or traces of its own (G5 to G7, G14). Data-plane SLIs are what the gateway observes.
- The metrics sampler reads databases through a 15-second cache. The rate limiter is in-process memory (as in ADR-0010).

## Later

The alert rules, the Grafana dashboard and the collector configuration (`deploy/observability`) and their tests were removed: the deployment is one small server with nothing to load them. The metrics, traces and runbooks remain. Alert names in the runbooks name the condition each one is about.

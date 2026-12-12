# Runbook: a background component keeps failing

**Alert** `ComponentFailing`: `marquire_supervisor_failures_total` is rising. Something panicked, or a supervised component stopped with an error. The service keeps running, and the component is started again, so users may not notice yet.

1. Find the log lines `recovered from a panic` or `stopped with an error`. `component` names what failed; `stack` shows where.
2. By component:
   - `job`: the operation is retried, and given up after 3 x MaxAttempts claims. Check for failed operations and clean up as in [jobs stuck](jobs-stuck.md).
   - `webhook delivery`: counted as a failed attempt and given up like any other.
   - `agent op`, `agent instance`: one database or backup on that host. An instance that keeps failing is restarted at most every 30 seconds.
   - `reconciler`, `scheduler`, `usage alerts`, `export cleanup`, `gateway reaper`, `webhooks`, `job worker`: that loop is not doing its work between restarts. If it fails on one record, everything after that record waits too.
   - `change listener`: PostgreSQL LISTEN is down; waiters poll slowly meanwhile.
   - `in-process agent`: databases do not start or stop until it runs again.
3. A panic is a bug: keep the stack. Restarting the process helps only if the state in memory was the cause.

An agent run with `marquire agent` has no metrics endpoint: watch its logs.

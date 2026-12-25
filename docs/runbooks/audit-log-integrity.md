# Runbook: audit log integrity (AuditLogUnverified)

**Meaning**: `marquire audit verify` failed. An entry in the middle of the audit log was changed, deleted or reordered, or the log is shorter than the anchor (the tail was cut off).

1. Read the output of `marquire audit verify --anchors <file>`. It says one of `entry N was modified`, `missing or reordered`, `truncated` or `rewritten`.
2. **Preserve evidence**: back up the database and export the `audit_log` table. Do not repair anything automatically at this point.
3. Find out who could write: the application only INSERTs, unless `MARQUIRE_AUDIT_DAYS` is set, when it also removes the oldest entries and records that (`audit.prune`). Only database administrator rights can UPDATE or DELETE. Check that `REVOKE UPDATE, DELETE ON audit_log FROM <app role>` was done.
4. Keep the anchor file where the database administrator cannot write (another host, append-only storage). Run `marquire audit anchor --anchors <file>` daily.
5. Operations: running `marquire audit verify --prom-file /var/lib/node_exporter/textfile/marquire_audit.prom` from cron makes this alert work.

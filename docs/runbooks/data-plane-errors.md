# Runbook: data plane errors (DataPlaneFastBurn, InstancesFailed, ColdStartsSlow, AgentProcessCrashLoop)

**Meaning**: users' queries are failing for platform reasons (an instance is down, or a start is too slow).

1. Kind: `sum by (result) (rate(marquire_gateway_requests_total[10m]))`. `upstream_unavailable` appears right after a process dies, and `cold_start_timeout` is a failure while waiting for a start.
2. Instance state: `marquire_instances{phase="failed"}`. To find which database, look at the instance side (the `message` column of the `instances` table: the reason the agent reported, holding the last 4 KiB of mq-db's output, with keys redacted).
3. By cause:
   - `mq-db X is not installed on agent`: install that version of `mq-db` on the agent (`--mqdb-bin`).
   - Dies right after start (`exited during start`): the store is corrupt, the disk is full, or memory is short (mq-db reads the whole store at startup, and there is no limit: G12).
   - Restarts repeatedly: `AgentProcessCrashLoop`. Read the tail of the output.
4. Slow starts: the store is large. If `ColdStartsSlow` persists, raise `--idle-after` to reduce scale-to-zero.
5. Verify: `marquire probe`.

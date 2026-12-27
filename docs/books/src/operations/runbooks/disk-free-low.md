# Runbook: disk free low (DiskFreeLow)

1. On the agent's host, find what is large under `<agent dir>` (one directory per database).
2. mq-db stores grow by appending. `mq-db vacuum` can compact one, but only while it is stopped (exclusive lock). Marquire cannot run it today.
3. If you cannot free space, add disk. mq-db has no per-plan disk limit (G12).

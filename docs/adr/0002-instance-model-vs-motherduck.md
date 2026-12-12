# ADR-0002: Serverless databases (the MotherDuck model)

- Status: **accepted** (the user's decision)
- Decision: Users follow one flow: sign up, create a token, create a database, query it. Processes and instances are never shown to users.
- What changes (the three layers of ADR-0001 stay, with new roles):
  - The **database** is the first-class resource. A plan is per organization (usage limits).
  - **Gateway (new)**: a shared endpoint. It authenticates, picks the backend from the database, waits for a start if needed, and proxies. **The data path goes through the gateway** (the earlier "direct connection" is dropped).
  - **Scale to zero**: an idle `mq-db serve` is stopped and started again on the next query (cold start).
  - **Share**: publish read-only to another account (not built yet).
  - The instance becomes an internal concept (one process on a `Runtime`, one "worker" per database) and appears only in the operator API.
- Static stability, redefined: while the control plane is down, queries to **running databases** continue. Starting a stopped (scaled-to-zero) database is not possible during a control-plane outage. This is an accepted degradation and is stated in the SLO.
- Cost: mq-db needs writes (G1), reload (G3), faster startup (G15) and store placement (G16). We do not build workarounds for these.
- Rejected: dedicated instances as the central model (the earlier version).

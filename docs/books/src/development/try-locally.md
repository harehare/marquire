# Try it locally

How to see each feature work on your own machine.

| Feature | How to see it |
| --- | --- |
| Sign-up and email verification | [Quick start](../start/quick-start.md). Read mail with `./bin/marquire mailbox` |
| Login rate limit | Send 6 wrong passwords to `POST /v1/login`: `429` with `Retry-After` |
| Organizations, members, roles | `POST /v1/orgs` and `POST /v1/orgs/{id}/members` (the member must have signed up) |
| Plan limits (free: 3 databases, 5 backups per database, 20 tokens, 3 members) | Create a 4th database: `403 quota-exceeded`. `GET /v1/me` shows usage |
| MFA (TOTP) | `POST /v1/mfa/totp/setup`, add the `otpauth_uri` to an authenticator, `confirm`, keep the recovery codes. Logins then need `mfa_code` |
| Database lifecycle | Create a database, then poll `GET /v1/operations/{id}` (`step`, `progress`). Deleting frees the name. Files live in `marquire-data/agent/<id>/` |
| Scale to zero and cold start | Start with `--idle-after 10s`, query, wait 10 s (the `mq-db` process disappears), query again: it succeeds with `X-Marquire-Cold-Start: true` |
| Console queries | Sign in at `/`, open a database, run SQL under **Query** (`mq()` is available inside SQL) |
| Tenant isolation | Query a database ID with another organization's token: `404` |
| Usage and quotas | `GET /v1/usage` or the console. Free allows 10,000 queries a month, then `403 quota-exceeded` |
| Metrics | `curl -H "Authorization: Bearer $(cat marquire-data/metrics-token)" <addr>/metrics` |
| Audit log integrity | `./bin/marquire audit verify`. `audit anchor --anchors FILE` records the head, and `verify --anchors FILE` also detects truncation |
| Synthetic monitoring | `./bin/marquire probe --url http://<addr> --token-file <file>` prints create, query and delete timings as JSON |
| Agent mTLS | `marquire pki init/issue`, then `serve --tls-cert --tls-key --agent-client-ca` and `agent -tls-ca -client-cert -client-key` ([runbook](../operations/runbooks/mtls.md)) |
| Store outage, overload, failures | `go test ./internal/gateway ./internal/jobs`: failure injection, clock control, workers dying mid-job |
| Runbooks | [Runbooks](../operations/runbooks/index.md) |

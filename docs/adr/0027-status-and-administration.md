# ADR-0027: Status page and operator administration

## Public status
`GET /v1/status` (no token) and the console page `/status` report `operational`, `degraded` or `outage` for four components, computed from signals the service already has and cached for 10 seconds:
- **Control plane database**: the store answers within 3 seconds, else `outage` for the whole service.
- **Database operations**: the oldest operation that is due (pending past its time, or running with a lapsed lease) waited more than 5 minutes (degraded) or 30 minutes (outage). This is how a dead job worker shows up.
- **Database hosts**: instances wanted running whose agent has not reported for 5 minutes. Agents report every minute while a database runs. Some stale is degraded; all stale is outage.
- **Webhooks**: a delivery overdue by more than 10 minutes.
The response holds no tenant data and no counts, only words. It is not a substitute for the synthetic probe (`marquire probe`), which checks the whole path from outside.

## Operators
A platform administrator is a user with `users.platform_admin`. It is set only on the server: `marquire operator grant|revoke <email>` writes to the control plane's database, so there is no API to become one. `/v1/admin/*` and the console's Administration page need:
- the flag, **MFA turned on** (403 otherwise, with the reason), and an unrestricted token (not one limited to databases) with `org:admin`;
- a customer gets 404, so the API does not advertise itself.
Endpoints: overview counts (users, organizations, databases and operations by state, running instances, webhook backlog), organizations with their plan, databases, members and this month's queries, failed and waiting operations of every organization, and `PATCH /admin/orgs/{id}` to change a plan (no billing system exists yet, so this is how a plan is upgraded). A plan change is written to that organization's own audit log with the operator as actor.
Not built: suspending users or organizations, impersonation, reading tenant content. Operators see operational facts only.

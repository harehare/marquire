/**
 * TypeScript client for the Marquire API: the control plane (accounts, databases, tokens, backups)
 * and the data path (SQL, mq and documents). It uses `fetch`, so it runs on Node 20+, Deno, Bun,
 * Cloudflare Workers and browsers, and has no dependencies.
 *
 * ```ts
 * const c = new Marquire({ baseUrl: "https://marquire.example.com", token });
 * const db = await c.createDatabase("notes"); // waits until it is ready
 * await c.putDocument(db.id, "a.md", "# Hello");
 * const result = await c.sql(db.id, "SELECT path FROM documents");
 * ```
 */

export interface User { id: string; email: string; email_verified: boolean; create_time?: string }
export interface Org { id: string; name: string; plan: string; role?: string }
export interface Me { user: User; org: Org; role: string; mfa_enabled: boolean }
export interface Token {
  id: string; org_id?: string; name: string; prefix: string; scopes: Scope[];
  database_ids?: string[]; create_time?: string; expire_time?: string; last_used_time?: string;
  /** Where the token may be used from, as well as the organization's own list. Absent: anywhere that list allows. */
  allowed_cidrs?: string[];
}
/** A sign-in: a browser or tool that logged in to the account. */
export interface Session {
  id: string; org_id: string;
  /** The client as it described itself when it signed in. */
  user_agent: string;
  /** Where the session was created from, and where it was last seen. */
  ip: string; last_used_ip: string;
  create_time: string; last_used_time?: string; expire_time?: string;
  /** True for the session that made the request. */
  current: boolean;
}
export type OAuthProviderId = "github" | "google";
export interface OAuthProvider { id: OAuthProviderId; name: string }
/** A provider account linked to the signed-in user. */
export interface Identity { provider: string; email: string; create_time: string; org_id?: string }
/** An organization's own OpenID Connect provider. The client secret is never returned. */
export interface OrgSso {
  configured: boolean; required: boolean; issuer?: string; client_id?: string;
  /** Register this at the provider. Empty if the service has no public address. */
  callback_url: string; login_url: string; update_time?: string;
}
/** Returned once, when a token is created: `secret` is never shown again. */
export interface TokenCreated { token: Token; secret: string }
export interface AuthResult { user: User; org: Org; token: TokenCreated }
export type Scope = "db:read" | "db:write" | "db:admin" | "org:admin";
export interface DatabaseConfig {
  timeout_s?: number; rate_limit_rps?: number; access_log?: boolean; replicated?: boolean; protected?: boolean;
  /** Seconds without a query before the database scales to zero (30 and up). 0 keeps it running; a plan limits how many may. */
  idle_after_s?: number;
  /** Keep what is searched for, for `searches`. Needs db:admin; turning it off deletes what was kept. */
  search_log?: boolean;
  /** Search by meaning too: sends the documents to the service's embeddings API. Needs db:admin. */
  semantic_search?: boolean;
  document_history?: boolean;
}
export interface Database {
  id: string; name: string; state: "creating" | "active" | "deleting" | "failed" | "deleted";
  /** Set on a deleted database: when it was deleted, and when it is removed for good. */
  delete_time?: string; purge_time?: string;
  mqdb_version: string; create_time: string; config?: DatabaseConfig;
  /** What the caller may do with it as a member of the organization. A token's scopes can allow less. */
  access?: Access;
  /** Set on a branch: the database it was copied from, and when it is deleted. */
  branch?: { database_id: string; expire_time: string; shares_pages?: boolean };
}
/** What a member may do with a database. Owners and admins may change every one. */
export type Access = "none" | "read" | "write";
/** `own`: given to them on this database, not the organization's default or that of an owner or admin. */
export interface DatabaseAccess { user_id: string; email: string; role: string; access: Access; own: boolean }
/** One shape of statement a database was asked: its text with literals replaced by ?, and how it fared. */
export interface Insight {
  shape_id: string; shape: string; queries: number; errors: number;
  total_ms: number; avg_ms: number; max_ms: number; bytes_out: number;
}
export interface InsightOptions {
  /** UTC days, YYYY-MM-DD. Default: the last 7 days. */
  from?: string; to?: string;
  sort?: "total_time" | "count" | "max_time" | "errors" | "bytes_out";
  /** At most 200. Default 50. */
  limit?: number;
}
/** What was searched for in a database; `enabled` says whether it keeps that (config `search_log`). */
export interface SearchReport { enabled: boolean; from: string; to: string; retention_days: number; items: { query: string; searches: number; empty: number }[] }
/** Who sees a saved query: its author alone, or everyone in the organization who can read the database. */
export type Visibility = "private" | "organization";
export type CheckEvery = "day" | "week" | "manual";
/** `id`: broken-links, unlinked, no-heading, no-tags, or the ID of a saved query. `rows` are the first of what was found. */
export interface Check {
  id: string; name: string; every: CheckEvery; state: "never_run" | "passed" | "found" | "failed";
  found: number; rows: Record<string, unknown>[]; detail?: string; run_time?: string; next_run_time?: string;
}
export interface SavedQuery {
  id: string; name: string; query: string; visibility: Visibility;
  /** Whether the caller is the author. `author` is an address, absent once they have left. */
  mine: boolean; author?: string;
  create_time: string; update_time: string;
}
/** What a database used over one span. memory_bytes and cpu_cores are absent where the host cannot measure them. */
export interface MetricPoint { time: string; memory_bytes?: number; cpu_cores?: number; store_bytes: number; documents: number }
export interface Metrics {
  range: "1h" | "24h" | "7d"; step_seconds: number;
  /** What the plan lets the database use; absent when it is left to the host. */
  memory_limit_bytes?: number; cpu_limit?: number;
  points: MetricPoint[];
}
export interface Member { user_id: string; email: string; role: string; create_time: string }
export type Role = "owner" | "admin" | "member";
export interface Invitation {
  id: string; org_id: string; email: string; role: Role; invited_by: string; create_time: string; expire_time: string;
}
export interface ImportIssue { path: string; reason: string }
/**
 * What an import did. `skipped` files were refused before upload (unsafe path, too large, not
 * UTF-8); `failed` files were refused by the database. The lists are cut at 100 entries; the
 * counts are complete.
 */
export interface ImportResult {
  imported: number; ignored: number;
  skipped?: ImportIssue[]; failed?: ImportIssue[];
  skipped_count: number; failed_count: number;
  /** The import stopped at the service's limit (5000 files or 128 MiB unpacked). */
  truncated?: boolean;
}
export interface ImportOptions {
  /** Drop this many leading directories from every path (the folder a repository archive wraps everything in). */
  strip?: number;
  /** Put this in front of every path. */
  prefix?: string;
}
/** A document to import. */
export interface DocumentFile { path: string; content: string | Uint8Array }

/** Makes the database refuse a statement that would change anything, whatever the token may do. */
export interface ReadOnlyOption {
  readOnly?: boolean;
}

const readOnlyHeader = (o: ReadOnlyOption): Record<string, string> => (o.readOnly ? { "X-Marquire-Read-Only": "true" } : {});

/** The answer to one statement of `sqlBatch`: what the database answered, and its body (JSON, or a string for text). */
export interface BatchResult { status: number; body: unknown }
export interface BatchAnswer {
  results: BatchResult[];
  /** How many statements succeeded. */
  completed: number;
  /** Why fewer ran than were sent: a statement failed ("error"), or the monthly allowance ran out ("quota"). */
  stopped?: "error" | "quota";
}

/** A member's API token, as an administrator sees it. */
export interface OrgToken { token: Token; user_id: string; email: string }
/** A request for a branch to be looked at before it is merged. */
export interface Review {
  branch_id: string; branch: string; base_id: string; title: string; requested_by: string;
  /** Grows with each write to the branch; an approval names the one that was looked at. */
  revision: number;
  approved: boolean; approved_by?: string;
  /** Who has changed the branch, and so cannot approve it. */
  changed_by: string[];
  merging: boolean; create_time: string;
}
/** Lets a GitHub Actions workflow sign in without a stored secret. */
export interface CiTrustSpec { repository: string; ref?: string; environment?: string; scopes: Scope[]; database_ids: string[] }
export interface CiTrust extends CiTrustSpec { id: string; create_time: string; last_used_time?: string }
export interface BackupPolicy { enabled: boolean; interval_seconds: number; /** How many scheduled backups are kept. */ retain: number }
export interface IpAllowlist { cidrs: string[]; your_ip: string }
export interface DocumentInfo { path: string; title: string | null; tags: string | null }
/**
 * One state a document was in. `kind` is what made it; `found` is what it was when its first change
 * was recorded.
 */
export interface DocumentVersion { version: string; time: string; kind: "write" | "restore" | "delete" | "found"; size: number }
export interface DeletedDocument { path: string; delete_time: string }
/**
 * A block that matched a full-text search. `section` is where in the document it is: the slugs of the
 * headings above it, such as "deploy/rollback", or empty above the first heading.
 */
export interface SearchHit { path: string; section: string; block_type: string; content: string }

/** Matches of several databases, listed by database: scores of different ones do not compare. */
export interface SearchAllResult {
  /** Those that were searched, the ones with a match first. */
  databases: { database_id: string; name: string; items: SearchHit[]; semantic: boolean }[];
  skipped: { database_id: string; name: string; reason: "not_running" | "too_many" }[];
  failed: { database_id: string; name: string; status: number; detail: string }[];
}

/** One entry of an organization's audit log. */
export interface AuditEvent { seq: number; time: string; actor: string; action: string; target: string; detail: string }

export type WebhookEventType = "*" | "operation.succeeded" | "operation.failed" | "member.joined" | "review.requested" | "review.approved" | "alert.opened" | "alert.resolved" | "webhook.test";
/** An endpoint that receives events. */
export interface Webhook {
  id: string; org_id: string; url: string; description: string; events: WebhookEventType[]; enabled: boolean; create_time: string;
}
/** Returned once, when a webhook is created: `secret` is never shown again. */
export interface WebhookCreated { webhook: Webhook; secret: string }
export interface WebhookDelivery {
  id: string; webhook_id: string; event_id: string; event_type: string; state: "pending" | "succeeded" | "failed";
  attempts: number; last_status: number; last_error: string; create_time: string; next_attempt_time?: string; deliver_time?: string;
}

export interface BackupExport { backup_id: string; state: "pending" | "ready" | "failed"; bytes?: number; expire_time?: string; message?: string }

export type ComponentStatus = "operational" | "degraded" | "outage";
export interface ServiceStatus { status: ComponentStatus; update_time: string; components: { name: string; status: ComponentStatus; detail?: string }[] }

export interface Operation {
  id: string; type: string; target: string; resource?: string;
  state: "pending" | "running" | "succeeded" | "failed" | "cancelled";
  error?: { detail?: string };
}
export interface Backup {
  id: string; database_id: string; kind: "manual" | "scheduled";
  state: "pending" | "available" | "failed"; bytes?: number; create_time: string;
}

/** An RFC 9457 problem returned by the service. */
export class MarquireError extends Error {
  constructor(
    readonly status: number,
    readonly title: string,
    readonly detail?: string,
    readonly retryAfterSeconds?: number,
    /** The last part of the problem's type, such as "quota-exceeded". */
    readonly code?: string,
  ) {
    super(detail ? `${title} (HTTP ${status}): ${detail}` : `${title} (HTTP ${status})`);
    this.name = "MarquireError";
  }
}

/** A weekly window in UTC. */
export interface MaintenanceWindow {
  days: ("sun" | "mon" | "tue" | "wed" | "thu" | "fri" | "sat")[];
  /** HH:MM */
  start: string;
  duration_minutes: number;
  auto_compact?: boolean;
}

export interface Options {
  baseUrl: string;
  token?: string;
  /** Defaults to the global `fetch`. */
  fetch?: typeof fetch;
  /** How often to poll an operation, in milliseconds. Default 500. */
  pollIntervalMs?: number;
  /** How long to wait for an operation, in milliseconds. Default 300000. */
  timeoutMs?: number;
  /** Lets the token go over http to another host, for a network that is trusted as it is. */
  allowHttp?: boolean;
}

// A caller that brings its own fetch decides where the bytes go.
function checkUrl(o: Options): void {
  if (o.allowHttp || o.fetch || !/^http:/i.test(o.baseUrl)) return;
  const host = new URL(o.baseUrl).hostname;
  if (host === "localhost" || host.endsWith(".localhost") || host === "[::1]" || /^127\.\d+\.\d+\.\d+$/.test(host)) return;
  throw new Error(`refusing to send credentials unencrypted to ${host}: use https, or set allowHttp`);
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

function newKey(): string {
  const b = new Uint8Array(12);
  crypto.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

export class Marquire {
  private baseUrl: string;
  token?: string;
  private f: typeof fetch;
  private poll: number;
  private timeout: number;

  constructor(o: Options) {
    checkUrl(o);
    this.baseUrl = o.baseUrl.replace(/\/+$/, "");
    this.token = o.token;
    this.f = o.fetch ?? ((...a) => fetch(...a));
    this.poll = o.pollIntervalMs ?? 500;
    this.timeout = o.timeoutMs ?? 300_000;
  }

  private async request<T>(method: string, path: string, body?: unknown, headers: Record<string, string> = {}, raw = false): Promise<{ data: T; headers: Headers }> {
    const h: Record<string, string> = { ...headers };
    if (this.token) h.Authorization = `Bearer ${this.token}`;

    if (body !== undefined && !raw) h["Content-Type"] = "application/json";
    const res = await this.f(this.baseUrl + path, { method, redirect: "error", headers: h, body: body === undefined ? undefined : raw ? (body as BodyInit) : JSON.stringify(body) });
    const text = await res.text();
    if (!res.ok) {
      let p: { title?: string; detail?: string; error?: string; type?: string; retry_after_seconds?: number } = {}; // error: the database's own answer to SQL it cannot run
      try { p = JSON.parse(text); } catch { /* not JSON */ }
      throw new MarquireError(res.status, p.title ?? (res.statusText || "Error"), p.detail ?? p.error, p.retry_after_seconds, p.type?.split(":").pop());
    }
    return { data: (text ? JSON.parse(text) : undefined) as T, headers: res.headers };
  }

  /** The public service status. Needs no token. */
  async status(): Promise<ServiceStatus> {
    return (await this.request<ServiceStatus>("GET", "/v1/status")).data;
  }

  // ---- identity

  /** Creates a user and an organization. The returned token's secret is also saved as this client's token; it expires after 90 days. */
  async signup(email: string, password: string, orgName?: string): Promise<AuthResult> {
    const { data } = await this.request<AuthResult>("POST", "/v1/signup", { email, password, ...(orgName ? { org_name: orgName } : {}) });
    this.token = data.token.secret;
    return data;
  }

  async login(email: string, password: string, opts: { mfaCode?: string; orgId?: string } = {}): Promise<AuthResult> {
    const { data } = await this.request<AuthResult>("POST", "/v1/login", {
      email, password, ...(opts.mfaCode ? { mfa_code: opts.mfaCode } : {}), ...(opts.orgId ? { org_id: opts.orgId } : {}),
    });
    this.token = data.token.secret;
    return data;
  }

  async verifyEmail(token: string): Promise<void> {
    await this.request("POST", "/v1/verify-email", { token });
  }

  /**
   * Mails a password reset token. It resolves whether or not the address has an account, so it
   * cannot be used to find accounts.
   */
  async requestPasswordReset(email: string): Promise<void> {
    await this.request("POST", "/v1/password-reset", { email });
  }

  /**
   * Sets a new password with the mailed token. `mfaCode` is needed only when the account has MFA.
   * Every token of the user is revoked, so sign in again afterwards.
   */
  async confirmPasswordReset(token: string, newPassword: string, mfaCode?: string): Promise<void> {
    await this.request("POST", "/v1/password-reset/confirm", { token, new_password: newPassword, ...(mfaCode ? { mfa_code: mfaCode } : {}) });
  }

  /** Mails the token that confirms the signed-in user's address again. */
  async resendVerification(): Promise<void> {
    await this.request("POST", "/v1/verify-email/resend");
  }

  /** Makes a secret for multi-factor authentication. It does nothing until {@link confirmTotp}. */
  async setupTotp(): Promise<{ secret: string; otpauth_uri: string }> {
    return (await this.request<{ secret: string; otpauth_uri: string }>("POST", "/v1/mfa/totp/setup")).data;
  }

  /** Turns multi-factor authentication on, and returns the recovery codes, which are shown only this once. */
  async confirmTotp(code: string): Promise<string[]> {
    return (await this.request<{ recovery_codes: string[] }>("POST", "/v1/mfa/totp/confirm", { code })).data.recovery_codes;
  }

  async disableTotp(password: string, code: string): Promise<void> {
    await this.request("POST", "/v1/mfa/totp/disable", { password, code });
  }

  /** Replaces the recovery codes; the old ones stop working. */
  async regenerateRecoveryCodes(code: string): Promise<string[]> {
    return (await this.request<{ recovery_codes: string[] }>("POST", "/v1/mfa/recovery-codes/regenerate", { code })).data.recovery_codes;
  }

  /** Changes the password. The caller's other tokens are revoked; this client's token stays valid. */
  async changePassword(currentPassword: string, newPassword: string): Promise<void> {
    await this.request("POST", "/v1/me/password", { current_password: currentPassword, new_password: newPassword });
  }

  async me(): Promise<Me> {
    return (await this.request<Me>("GET", "/v1/me")).data;
  }

  /**
   * The organization's newest audit events, newest first (needs org:admin). `action` keeps events
   * whose action starts with it ("token."). `limit` defaults to 50 and is at most 1000.
   */
  async auditLog(orgId: string, opts: { action?: string; limit?: number } = {}): Promise<AuditEvent[]> {
    const limit = Math.min(Math.max(Math.trunc(opts.limit ?? 50), 1), 1000);
    const out: AuditEvent[] = [];
    let tok = "";
    while (out.length < limit) {
      const q = new URLSearchParams({ page_size: String(Math.min(limit - out.length, 100)) });
      if (opts.action) q.set("action", opts.action);

      if (tok) q.set("page_token", tok);
      const { data } = await this.request<{ items: AuditEvent[]; next_page_token?: string }>("GET", `/v1/orgs/${orgId}/audit-log?${q}`);
      out.push(...data.items);

      if (!data.next_page_token) break;
      tok = data.next_page_token;
    }
    return out;
  }

  // ---- webhooks (need org:admin)

  /**
   * Registers an https endpoint. Every delivery carries `Marquire-Signature`; verify it with
   * {@link verifyWebhookSignature} and the returned secret.
   */
  async createWebhook(orgId: string, o: { url: string; events: WebhookEventType[]; description?: string }): Promise<WebhookCreated> {
    return (await this.request<WebhookCreated>("POST", `/v1/orgs/${orgId}/webhooks`, o)).data;
  }

  async listWebhooks(orgId: string): Promise<Webhook[]> {
    return (await this.request<{ items: Webhook[] }>("GET", `/v1/orgs/${orgId}/webhooks?page_size=100`)).data.items;
  }

  /** Pause or resume, or change the URL, events or description. */
  async updateWebhook(orgId: string, id: string, patch: { url?: string; events?: WebhookEventType[]; description?: string; enabled?: boolean }): Promise<Webhook> {
    return (await this.request<Webhook>("PATCH", `/v1/orgs/${orgId}/webhooks/${id}`, patch)).data;
  }

  async deleteWebhook(orgId: string, id: string): Promise<void> {
    await this.request("DELETE", `/v1/orgs/${orgId}/webhooks/${id}`);
  }

  /** The newest deliveries to a webhook (up to 100), newest first. */
  async webhookDeliveries(orgId: string, id: string): Promise<WebhookDelivery[]> {
    return (await this.request<{ items: WebhookDelivery[] }>("GET", `/v1/orgs/${orgId}/webhooks/${id}/deliveries?page_size=100`)).data.items;
  }

  /** Queues a `webhook.test` event; read {@link webhookDeliveries} for the result. */
  async testWebhook(orgId: string, id: string): Promise<WebhookDelivery> {
    return (await this.request<WebhookDelivery>("POST", `/v1/orgs/${orgId}/webhooks/${id}/test`)).data;
  }

  // ---- members and invitations

  async listMembers(orgId: string): Promise<Member[]> {
    return (await this.request<{ items: Member[] }>("GET", `/v1/orgs/${orgId}/members?page_size=100`)).data.items;
  }

  async setMemberRole(orgId: string, userId: string, role: Role): Promise<Member> {
    return (await this.request<Member>("PATCH", `/v1/orgs/${orgId}/members/${userId}`, { role })).data;
  }

  async removeMember(orgId: string, userId: string): Promise<void> {
    await this.request("DELETE", `/v1/orgs/${orgId}/members/${userId}`);
  }

  /** Mails an invitation. The invitee accepts with the token in the mail ({@link acceptInvitation}). */
  async invite(orgId: string, email: string, role: Role = "member"): Promise<Invitation> {
    return (await this.request<Invitation>("POST", `/v1/orgs/${orgId}/invitations`, { email, role })).data;
  }

  /** Pending invitations of the organization. */
  async listInvitations(orgId: string): Promise<Invitation[]> {
    return (await this.request<{ items: Invitation[] }>("GET", `/v1/orgs/${orgId}/invitations?page_size=100`)).data.items;
  }

  async revokeInvitation(orgId: string, invitationId: string): Promise<void> {
    await this.request("DELETE", `/v1/orgs/${orgId}/invitations/${invitationId}`);
  }

  /** Joins the organization of a mailed invitation. The caller's address must be verified and be the one invited. */
  async acceptInvitation(token: string): Promise<Org> {
    return (await this.request<Org>("POST", "/v1/invitations/accept", { token })).data;
  }

  // ---- databases

  async listDatabases(): Promise<Database[]> {
    const all: Database[] = [];
    let tok = "";
    for (;;) {
      const { data } = await this.request<{ items: Database[]; next_page_token?: string }>(
        "GET", `/v1/databases?page_size=100${tok ? `&page_token=${encodeURIComponent(tok)}` : ""}`);
      all.push(...data.items);

      if (!data.next_page_token) return all;
      tok = data.next_page_token;
    }
  }

  async getDatabase(id: string): Promise<Database> {
    return (await this.request<Database>("GET", `/v1/databases/${id}`)).data;
  }

  /** Accepts an ID or a name. */
  async findDatabase(idOrName: string): Promise<Database> {
    try { return await this.getDatabase(idOrName); } catch (e) {
      if (!(e instanceof MarquireError) || (e.status !== 404 && e.status !== 400)) throw e;
    }
    const found = (await this.listDatabases()).find((d) => d.name === idOrName);
    if (!found) throw new MarquireError(404, "Not Found", `no database ${idOrName}`);
    return found;
  }

  /** Creates a database and waits until it is active. `config` sets what it should start with, such as `protected`. */
  async createDatabase(name: string, config?: DatabaseConfig): Promise<Database> {
    const { data: op } = await this.request<Operation>("POST", "/v1/databases", { name, ...(config ? { config } : {}) }, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
    return this.getDatabase((op.resource ?? "").replace(/^databases\//, ""));
  }

  /**
   * Copies a database into a new one that is deleted after `ttlSeconds` (default 7 days, at most
   * 30) and waits for it. The source is not changed and keeps serving.
   */
  async branch(dbId: string, name: string, ttlSeconds?: number): Promise<Database> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${dbId}/branches`,
      { name, ...(ttlSeconds ? { ttl_seconds: ttlSeconds } : {}) }, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
    return this.getDatabase((op.resource ?? "").replace(/^databases\//, ""));
  }

  /**
   * Reclaims the dead space in a database's store and waits. The database is stopped meanwhile
   * (queries get 503 with Retry-After) and starts again with the next query. It takes a new
   * backup, which counts against the database's backups. Needs db:admin.
   */
  async compact(dbId: string): Promise<void> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${dbId}/compact`, undefined, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
  }

  /** Makes a branch that shares its source's pages a database of its own, and waits. It is stopped meanwhile and no longer expires. Needs db:admin. */
  async detach(dbId: string): Promise<void> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${dbId}/detach`, undefined, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
  }

  /**
   * Publishes a branch made at once (one that shares its source's pages) on the database it was cut
   * from, by document path, and waits. Both are stopped meanwhile. If a document was changed
   * differently on both sides this rejects, and the message lists the paths; nothing is merged.
   * The branch keeps its changes (`resetBranch` takes it back to the source). Needs db:write on both.
   */
  async mergeBranch(dbId: string): Promise<void> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${dbId}/merge`, undefined, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
  }

  /** Undoes a branch's newest merge on the database it was cut from, and waits. Both are stopped meanwhile. Rejects if there is none to undo, or a document it changed has changed since. Needs db:write on both. */
  async revertMerge(dbId: string): Promise<void> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${dbId}/revert-merge`, undefined, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
  }

  /** Throws a branch's changes away and waits: back to its source as it is now, or with `toFork` to where it was cut. The branch is stopped meanwhile. */
  async resetBranch(dbId: string, toFork = false): Promise<void> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${dbId}/reset`, { to_fork: toFork }, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
  }

  /** Starts a database that is scaled to zero, so the next query does not wait for it. It is not a query. */
  async wake(dbId: string): Promise<"running" | "starting"> {
    return (await this.request<{ state: "running" | "starting" }>("POST", `/v1/databases/${dbId}/wake`)).data.state;
  }

  /** What a database was asked, grouped by the shape of the statement. It does not wake the database. */
  async insights(dbId: string, o: InsightOptions = {}): Promise<Insight[]> {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(o)) if (v !== undefined) q.set(k, String(v));
    const qs = q.size > 0 ? `?${q}` : "";
    return (await this.request<{ items: Insight[] }>("GET", `/v1/databases/${dbId}/insights${qs}`)).data.items;
  }

  /**
   * What was searched for, the most frequent first; with `empty` only what found nothing. Days are
   * UTC, YYYY-MM-DD; the default is the last 7. It does not wake the database.
   */
  async searches(dbId: string, o: { from?: string; to?: string; empty?: boolean; limit?: number } = {}): Promise<SearchReport> {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(o)) if (v !== undefined) q.set(k, String(v));
    return (await this.request<SearchReport>("GET", `/v1/databases/${dbId}/searches${q.size > 0 ? `?${q}` : ""}`)).data;
  }

  /** How much memory and CPU a database used, and how big its store was, over the last hour, day (default) or week. It does not wake the database. */
  async metrics(dbId: string, range: "1h" | "24h" | "7d" = "24h"): Promise<Metrics> {
    return (await this.request<Metrics>("GET", `/v1/databases/${dbId}/metrics?range=${range}`)).data;
  }

  /** Starts a database and resolves when it serves queries; onProgress gets the instance's phase each time it is asked. */
  async wakeAndWait(dbId: string, onProgress?: (phase: string) => void): Promise<void> {
    for (;;) {
      const { data } = await this.request<{ state: string; phase?: string; retry_after_seconds?: number }>("POST", `/v1/databases/${dbId}/wake`);
      onProgress?.(data.phase ?? "");

      if (data.state === "running") return;
      await new Promise((r) => setTimeout(r, Math.max(data.retry_after_seconds ?? 1, 1) * 1000));
    }
  }

  /**
   * Renames a database and/or changes its settings, waits, and returns it. A setting left out stays
   * as it is. Changing `protected` needs db:admin.
   */
  async updateDatabase(dbId: string, patch: { name?: string; config?: DatabaseConfig }): Promise<Database> {
    const { headers } = await this.request("GET", `/v1/databases/${dbId}`);
    const { data: op } = await this.request<Operation>("PATCH", `/v1/databases/${dbId}`, patch,
      { "If-Match": headers.get("ETag") ?? "", "Idempotency-Key": newKey() });
    await this.wait(op.id);
    return this.getDatabase(dbId);
  }

  /**
   * Refuses every write made directly to a database (documents, imports, SQL that changes anything)
   * and its deletion, for every token. It changes by merging a branch into it (`mergeBranch`).
   * Needs db:admin.
   */
  protect(dbId: string): Promise<Database> { return this.updateDatabase(dbId, { config: { protected: true } }); }

  /** Allows writes to a protected database again. Needs db:admin. */
  unprotect(dbId: string): Promise<Database> { return this.updateDatabase(dbId, { config: { protected: false } }); }

  /** Deletes a database and waits until it is gone. A protected database is refused (409): unprotect it first. */
  async deleteDatabase(id: string, opts: { purge?: boolean } = {}): Promise<void> {
    const { headers } = await this.request("GET", `/v1/databases/${id}`);
    const { data: op } = await this.request<Operation>("DELETE", `/v1/databases/${id}${opts.purge ? "?purge=true" : ""}`, undefined,
      { "If-Match": headers.get("ETag") ?? "", "Idempotency-Key": newKey() });
    await this.wait(op.id);
  }

  /** The organizations the caller belongs to. A token works in one of them. */
  async listOrgs(): Promise<Org[]> {
    return (await this.request<{ items: Org[] }>("GET", "/v1/orgs?page_size=100")).data.items;
  }

  /** Makes an organization the caller owns. */
  async createOrg(name: string): Promise<Org> {
    return (await this.request<Org>("POST", "/v1/orgs", { name })).data;
  }

  async renameOrg(orgId: string, name: string): Promise<Org> {
    return (await this.request<Org>("PATCH", `/v1/orgs/${orgId}`, { name })).data;
  }

  /** Deletes an organization without databases for good. Takes a session of an owner, and the organization's name. */
  async deleteOrg(orgId: string, name: string): Promise<void> {
    await this.request("POST", `/v1/orgs/${orgId}/delete`, { confirm_name: name });
  }

  /** What members may do with databases they have no access of their own to, later ones among them. */
  async setMemberAccess(orgId: string, access: Access): Promise<void> {
    await this.request("PUT", `/v1/orgs/${orgId}/member-access`, { access });
  }

  /** What each member may do with a database. Needs org:admin. */
  async listDatabaseAccess(databaseId: string): Promise<DatabaseAccess[]> {
    return (await this.request<{ items: DatabaseAccess[] }>("GET", `/v1/databases/${databaseId}/access`)).data.items;
  }

  /** Gives a member an access of their own to a database, before the organization's default. */
  async setDatabaseAccess(databaseId: string, userId: string, access: Access): Promise<DatabaseAccess> {
    return (await this.request<DatabaseAccess>("PUT", `/v1/databases/${databaseId}/access/${userId}`, { access })).data;
  }

  /** Takes it back, which leaves the member the organization's default. */
  async resetDatabaseAccess(databaseId: string, userId: string): Promise<void> {
    await this.request("DELETE", `/v1/databases/${databaseId}/access/${userId}`);
  }

  /** The addresses the organization accepts requests from. Needs org:admin. */
  async getIpAllowlist(orgId: string): Promise<IpAllowlist> {
    return (await this.request<IpAllowlist>("GET", `/v1/orgs/${orgId}/ip-allowlist`)).data;
  }

  /** Replaces the allowlist; none allows any address. It must include the caller's own. */
  async setIpAllowlist(orgId: string, cidrs: string[]): Promise<IpAllowlist> {
    return (await this.request<IpAllowlist>("PUT", `/v1/orgs/${orgId}/ip-allowlist`, { cidrs })).data;
  }

  /** The API tokens of every member. Needs org:admin. */
  async listOrgTokens(orgId: string): Promise<OrgToken[]> {
    const out: OrgToken[] = [];
    let tok = "";
    do {
      const { data } = await this.request<{ items: OrgToken[]; next_page_token?: string }>(
        "GET", `/v1/orgs/${orgId}/tokens?page_size=100${tok ? `&page_token=${encodeURIComponent(tok)}` : ""}`);
      out.push(...data.items);
      tok = data.next_page_token ?? "";
    } while (tok);
    return out;
  }

  /** Revokes a member's API token. Needs org:admin; an owner's token takes an owner. */
  async revokeOrgToken(orgId: string, tokenId: string): Promise<void> {
    await this.request("DELETE", `/v1/orgs/${orgId}/tokens/${tokenId}`);
  }

  // ---- reviews

  /** The reviews that are open. */
  async listReviews(): Promise<Review[]> {
    return (await this.request<{ items: Review[] }>("GET", "/v1/reviews")).data.items;
  }

  async getReview(branchId: string): Promise<Review> {
    return (await this.request<Review>("GET", `/v1/databases/${branchId}/review`)).data;
  }

  /** Asks for a branch to be reviewed. While the review is open, SQL on the branch only reads. */
  async requestReview(branchId: string, title: string): Promise<Review> {
    return (await this.request<Review>("POST", `/v1/databases/${branchId}/review`, { title })).data;
  }

  /** Approves the branch as it was at `revision`. Only a signed-in person who did not ask for the review can. */
  async approveReview(branchId: string, revision: number): Promise<Review> {
    return (await this.request<Review>("POST", `/v1/databases/${branchId}/review/approve`, { revision })).data;
  }

  async closeReview(branchId: string): Promise<void> {
    await this.request("DELETE", `/v1/databases/${branchId}/review`);
  }

  // ---- signing in from GitHub Actions

  /** The caller's trusts; all the organization's for an org:admin. */
  async listCiTrusts(): Promise<CiTrust[]> {
    return (await this.request<{ items: CiTrust[] }>("GET", "/v1/ci-trusts")).data.items;
  }

  async createCiTrust(trust: CiTrustSpec): Promise<CiTrust> {
    return (await this.request<CiTrust>("POST", "/v1/ci-trusts", trust)).data;
  }

  /** Removes a trust and revokes the tokens issued under it. */
  async deleteCiTrust(id: string): Promise<void> {
    await this.request("DELETE", `/v1/ci-trusts/${id}`);
  }

  /** Trades a workflow's identity token for an access token of the trust, which lasts an hour, and uses it from now on. */
  async exchangeGitHubToken(trustId: string, idToken: string): Promise<string> {
    const { data } = await this.request<{ secret: string }>("POST", "/v1/auth/github-actions", { trust_id: trustId, id_token: idToken });
    this.token = data.secret;
    return data.secret;
  }

  /** When scheduled work may run; undefined if no window is set, and it then runs at any time. */
  async getMaintenanceWindow(orgId: string): Promise<MaintenanceWindow | undefined> {
    try {
      return (await this.request<MaintenanceWindow>("GET", `/v1/orgs/${orgId}/maintenance-window`)).data;
    } catch (e) {
      if (e instanceof MarquireError && e.status === 404) return undefined;
      throw e;
    }
  }

  async setMaintenanceWindow(orgId: string, window: MaintenanceWindow): Promise<void> {
    await this.request("PUT", `/v1/orgs/${orgId}/maintenance-window`, window);
  }

  async deleteMaintenanceWindow(orgId: string): Promise<void> {
    await this.request("DELETE", `/v1/orgs/${orgId}/maintenance-window`);
  }

  /** The databases that were deleted and can still be brought back. */
  async listDeletedDatabases(): Promise<Database[]> {
    const out: Database[] = [];
    let token = "";
    do {
      const { data } = await this.request<{ items: Database[]; next_page_token?: string }>(
        "GET", `/v1/databases?deleted=true&page_size=100${token ? `&page_token=${encodeURIComponent(token)}` : ""}`);
      out.push(...data.items);
      token = data.next_page_token ?? "";
    } while (token);
    return out;
  }

  /** Brings a deleted database back, under a new name if another has taken the old one. */
  async undeleteDatabase(id: string, name?: string): Promise<Database> {
    return (await this.request<Database>("POST", `/v1/databases/${id}/undelete`, name ? { name } : {})).data;
  }

  /** Removes a deleted database for good and waits until it is done. */
  async purgeDatabase(id: string): Promise<void> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${id}/purge`, undefined, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
  }

  /** The latest operations, newest first; with `databaseId` only that database's. `limit` is at most 200. */
  async listOperations(opts: { databaseId?: string; limit?: number } = {}): Promise<Operation[]> {
    const q = new URLSearchParams({ page_size: String(Math.min(Math.max(Math.trunc(opts.limit ?? 50), 1), 200)) });
    if (opts.databaseId) q.set("target", `databases/${opts.databaseId}`);
    return (await this.request<{ items: Operation[] }>("GET", `/v1/operations?${q}`)).data.items;
  }

  async cancelOperation(operationId: string): Promise<void> {
    await this.request("POST", `/v1/operations/${operationId}/cancel`);
  }

  async getBackupPolicy(dbId: string): Promise<BackupPolicy> {
    return (await this.request<BackupPolicy>("GET", `/v1/databases/${dbId}/backup-policy`)).data;
  }

  async setBackupPolicy(dbId: string, policy: BackupPolicy): Promise<void> {
    await this.request("PUT", `/v1/databases/${dbId}/backup-policy`, policy);
  }

  async deleteBackup(backupId: string): Promise<void> {
    await this.request("DELETE", `/v1/backups/${backupId}`);
  }

  /** Starts replacing a database's internal key, without downtime. `revokePrevious` ends the old one at once, for one that has leaked. */
  async rotateKey(dbId: string, revokePrevious = false): Promise<void> {
    await this.request("POST", `/v1/databases/${dbId}/rotate-key`, { revoke_previous: revokePrevious });
  }

  /** Polls an operation until it succeeds. Throws if it fails, is cancelled or times out. */
  async wait(operationId: string): Promise<void> {
    const deadline = Date.now() + this.timeout;
    for (;;) {
      const { data: op } = await this.request<Operation>("GET", `/v1/operations/${operationId}`);
      if (op.state === "succeeded") return;

      if (op.state === "failed" || op.state === "cancelled") {
        throw new Error(`operation ${op.state}${op.error?.detail ? `: ${op.error.detail}` : ""}`);
      }

      if (Date.now() > deadline) throw new Error(`operation ${operationId} did not finish within ${this.timeout} ms`);
      await sleep(this.poll);
    }
  }

  // ---- data path

  /**
   * Runs SQL and returns the response body as is. A cold start (503) is retried. With `readOnly` the
   * database refuses a statement that would change anything, whatever the token may do.
   */
  sql<T = unknown>(dbId: string, query: string, params?: unknown[], opts: ReadOnlyOption = {}): Promise<T> {
    return this.data<T>("POST", `/v1/databases/${dbId}/sql`, { query, ...(params ? { params } : {}) }, readOnlyHeader(opts));
  }

  /** The checks of a database (queries whose answer should be empty) and what each found last. */
  async listChecks(dbId: string): Promise<Check[]> {
    return (await this.request<{ items: Check[] }>("GET", `/v1/databases/${dbId}/checks`)).data.items;
  }

  /** Runs them now. On a branch it answers for the branch, and keeps nothing. */
  async runChecks(dbId: string): Promise<Check[]> {
    return (await this.request<{ items: Check[] }>("POST", `/v1/databases/${dbId}/checks/run`)).data.items;
  }

  /** Adds a check, or changes how often it runs. A saved query has to be shared with the organization. */
  async setCheck(dbId: string, checkId: string, every: CheckEvery = "day"): Promise<Check> {
    return (await this.request<Check>("PUT", `/v1/databases/${dbId}/checks/${checkId}`, { every })).data;
  }

  async deleteCheck(dbId: string, checkId: string): Promise<void> {
    await this.request("DELETE", `/v1/databases/${dbId}/checks/${checkId}`);
  }

  /** The caller's saved queries for a database, and those shared with them. */
  async savedQueries(dbId: string): Promise<SavedQuery[]> {
    return (await this.request<{ items: SavedQuery[] }>("GET", `/v1/databases/${dbId}/queries`)).data.items;
  }

  /** Saves a query under a name the caller has not used in this database. It is private unless said otherwise. */
  async saveQuery(dbId: string, q: { name: string; query: string; visibility?: Visibility }): Promise<SavedQuery> {
    return (await this.request<SavedQuery>("POST", `/v1/databases/${dbId}/queries`, q)).data;
  }

  /** Renames, rewrites, shares or stops sharing a saved query of the caller's own. */
  async updateSavedQuery(dbId: string, id: string, patch: { name?: string; query?: string; visibility?: Visibility }): Promise<SavedQuery> {
    return (await this.request<SavedQuery>("PATCH", `/v1/databases/${dbId}/queries/${id}`, patch)).data;
  }

  /** Deletes a saved query: the caller's own or, for an administrator, a shared one. */
  async deleteSavedQuery(dbId: string, id: string): Promise<void> {
    await this.request("DELETE", `/v1/databases/${dbId}/queries/${id}`);
  }

  /** The saved query with that ID or name. The caller's own goes before a shared one; several shared by one name are an error. */
  async findSavedQuery(dbId: string, idOrName: string): Promise<SavedQuery> {
    const all = await this.savedQueries(dbId);
    const mine = all.find((q) => q.id === idOrName || (q.mine && q.name === idOrName));
    if (mine) return mine;
    const shared = all.filter((q) => q.name === idOrName);
    if (shared.length > 1) throw new MarquireError(409, "Conflict", `${shared.length} members share a query named ${idOrName}: use its ID`);

    if (!shared[0]) throw new MarquireError(404, "Not Found", `no saved query ${idOrName}`);
    return shared[0];
  }

  /**
   * Runs the saved query with that ID or name, as it is now. A shared one is its author's to change:
   * run it with `readOnly`, or read it with {@link findSavedQuery} first, if that matters.
   */
  async runSavedQuery<T = unknown>(dbId: string, idOrName: string, params?: unknown[], opts: ReadOnlyOption = {}): Promise<T> {
    return this.sql<T>(dbId, (await this.findSavedQuery(dbId, idOrName)).query, params, opts);
  }

  /**
   * Runs up to 50 statements that take effect together or not at all. Each counts as a query for
   * the monthly allowance. Needs a database on mq-db 0.5 or later.
   */
  transaction<T = unknown>(dbId: string, statements: (string | { query: string; params?: unknown[] })[]): Promise<T> {
    return this.data<T>("POST", `/v1/databases/${dbId}/sql/transaction`, { statements });
  }

  /** Creates or replaces a document. */
  async putDocument(dbId: string, path: string, content: string): Promise<void> {
    await this.data("PUT", `/v1/databases/${dbId}/documents`, { path, content });
  }

  /**
   * Uploads a zip or tar.gz archive (up to 32 MiB) and puts every Markdown file in it into the
   * database as a document, keeping its path. One bad file does not stop the others.
   */
  async importArchive(dbId: string, archive: Blob | Uint8Array | ArrayBuffer, opts: ImportOptions = {}): Promise<ImportResult> {
    const q = new URLSearchParams();
    if (opts.strip) q.set("strip", String(opts.strip));

    if (opts.prefix) q.set("prefix", opts.prefix);
    const body = archive instanceof Blob ? archive : new Blob([archive as BlobPart]);
    const headers: Record<string, string> = { "Content-Type": "application/gzip" };
    for (let i = 0; ; i++) {
      try {
        return (await this.request<ImportResult>("POST", `/v1/databases/${dbId}/import${q.size ? `?${q}` : ""}`, body, headers, true)).data;
      } catch (e) {
        if (!(e instanceof MarquireError) || (e.status !== 503 && e.status !== 429) || i >= 5) throw e;
        await sleep(Math.max(e.retryAfterSeconds ?? 1, 1) * 1000);
      }
    }
  }

  /**
   * Packs documents into archives of at most 1000 files or 16 MiB and imports them, one request
   * each, adding the results up. `onProgress` is called after every batch with the files done.
   */
  async importFiles(dbId: string, files: Iterable<DocumentFile>, onProgress?: (done: number) => void): Promise<ImportResult> {
    const total: ImportResult = { imported: 0, ignored: 0, skipped: [], failed: [], skipped_count: 0, failed_count: 0 };
    let batch: DocumentFile[] = [];
    let size = 0, done = 0;
    const flush = async () => {
      if (!batch.length) return;
      const r = await this.importArchive(dbId, await packTarGz(batch));
      total.imported += r.imported; total.ignored += r.ignored;
      total.skipped_count += r.skipped_count; total.failed_count += r.failed_count;
      total.skipped!.push(...(r.skipped ?? [])); total.failed!.push(...(r.failed ?? []));
      total.truncated = total.truncated || r.truncated;
      done += batch.length; batch = []; size = 0;
      onProgress?.(done);
    };
    for (const f of files) {
      const n = typeof f.content === "string" ? f.content.length * 3 : f.content.length; // an upper bound on the UTF-8 size
      if (batch.length >= 1000 || size + n > 16 << 20) await flush();
      batch.push(f); size += n;
    }
    await flush();
    return total;
  }

  /**
   * Lists documents whose path starts with `prefix`, ordered by path. `limit` defaults to 100 and
   * is capped at 1000; pass the last path as `after` to page.
   */
  listDocuments(dbId: string, opts: { prefix?: string; after?: string; limit?: number } = {}): Promise<DocumentInfo[]> {
    const limit = Math.min(Math.max(Math.trunc(opts.limit ?? 100), 1), 1000);
    let q = `SELECT path, title, tags FROM documents WHERE path LIKE ${likePrefix(opts.prefix ?? "")} ESCAPE '\\'`;
    if (opts.after) q += ` AND path > ${sqlString(opts.after)}`;
    return this.sql<DocumentInfo[]>(dbId, `${q} ORDER BY path LIMIT ${limit}`);
  }

  /**
   * A document as Markdown, or undefined if there is none with that path. It is rebuilt from the
   * blocks the database keeps, so not byte for byte; emphasis and links need an mq-db newer than 0.5.1.
   */
  async readDocument(dbId: string, path: string): Promise<string | undefined> {
    try {
      return (await this.data<{ content: string }>("GET", `/v1/databases/${dbId}/documents/content?path=${encodeURIComponent(path)}`)).content;
    } catch (e) {
      if (e instanceof MarquireError && e.code === "document-not-found") return undefined;
      throw e;
    }
  }

  /** The versions kept of a document, newest first. They are kept while `config.document_history` is on. */
  async documentVersions(dbId: string, path: string): Promise<DocumentVersion[]> {
    return (await this.data<{ items: DocumentVersion[] }>("GET", `/v1/databases/${dbId}/documents/history?path=${encodeURIComponent(path)}`)).items;
  }

  /** The Markdown a document had, as it was sent, or undefined if that version is not kept. */
  async readDocumentVersion(dbId: string, path: string, version: string): Promise<string | undefined> {
    try {
      return (await this.data<{ content: string }>("GET", `/v1/databases/${dbId}/documents/content?path=${encodeURIComponent(path)}&version=${encodeURIComponent(version)}`)).content;
    } catch (e) {
      if (e instanceof MarquireError && e.code === "document-not-found") return undefined;
      throw e;
    }
  }

  /** The deleted documents that can be restored, the last one first. */
  async deletedDocuments(dbId: string): Promise<DeletedDocument[]> {
    return (await this.data<{ items: DeletedDocument[] }>("GET", `/v1/databases/${dbId}/documents/deleted`)).items;
  }

  /**
   * Puts a version back, as a write that can be undone the same way. A deleted document needs no
   * version: it comes back as it last was.
   */
  async restoreDocument(dbId: string, path: string, version?: string): Promise<void> {
    await this.data("POST", `/v1/databases/${dbId}/documents/restore`, { path, ...(version ? { version } : {}) });
  }

  /**
   * Full-text search over blocks, best match first. A block that holds the query as it is written
   * matches too, which finds the words inside a run of Japanese or Chinese. `limit` defaults to 20
   * and is capped at 1000.
   */
  async search(dbId: string, query: string, limit = 20): Promise<SearchHit[]> {
    const n = Math.min(Math.max(Math.trunc(limit), 1), 1000);
    return (await this.data<{ items: SearchHit[] }>("POST", `/v1/databases/${dbId}/search`, { query, limit: n })).items;
  }

  /**
   * Searches every database the token can use except branches, or those in `databaseIds`. `limit` is
   * for each database: 5 unless given, at most 50. A database that is not running is in `skipped`
   * unless `wake` is set. Each database searched counts as a query.
   */
  searchAll(query: string, opts: { limit?: number; wake?: boolean; databaseIds?: string[] } = {}): Promise<SearchAllResult> {
    const limit = Math.min(Math.max(Math.trunc(opts.limit ?? 5), 1), 50);
    return this.data<SearchAllResult>("POST", "/v1/search",
      { query, limit, wake: opts.wake ?? false, ...(opts.databaseIds ? { database_ids: opts.databaseIds } : {}) });
  }

  /**
   * Runs up to 50 statements in one request, in order. It is not a transaction: statements that worked
   * before a failure stay done. A failed one ends the batch unless `continueOnError` is set. Each
   * statement counts as a query for the monthly allowance.
   */
  sqlBatch(dbId: string, queries: string[], opts: { continueOnError?: boolean } & ReadOnlyOption = {}): Promise<BatchAnswer> {
    return this.data<BatchAnswer>("POST", `/v1/databases/${dbId}/sql/batch`,
      { queries, ...(opts.continueOnError ? { continue_on_error: true } : {}) }, readOnlyHeader(opts));
  }

  async deleteDocument(dbId: string, path: string): Promise<void> {
    await this.data("DELETE", `/v1/databases/${dbId}/documents?path=${encodeURIComponent(path)}`);
  }

  // A 502 is not sent again: the database stopped answering, and the request may have taken effect.
  private async data<T>(method: string, path: string, body?: unknown, headers?: Record<string, string>): Promise<T> {
    for (let i = 0; ; i++) {
      try {
        return (await this.request<T>(method, path, body, headers)).data;
      } catch (e) {
        if (!(e instanceof MarquireError) || (e.status !== 503 && e.status !== 429) || i >= 5) throw e;
        await sleep(Math.max(e.retryAfterSeconds ?? 1, 1) * 1000);
      }
    }
  }

  // ---- tokens

  async listTokens(): Promise<Token[]> {
    return (await this.request<{ items: Token[] }>("GET", "/v1/tokens?page_size=100")).data.items;
  }

  /** `allowedCidrs` limits the token to addresses or CIDR ranges (at most 20): a request from any other gets 403. */
  async createToken(o: { name: string; scopes: Scope[]; expiresInDays?: number; databaseIds?: string[]; allowedCidrs?: string[] }): Promise<TokenCreated> {
    const body: Record<string, unknown> = { name: o.name, scopes: o.scopes };
    if (o.expiresInDays) body.expires_in_days = o.expiresInDays;

    if (o.databaseIds?.length) body.database_ids = o.databaseIds;

    if (o.allowedCidrs?.length) body.allowed_cidrs = o.allowedCidrs;
    return (await this.request<TokenCreated>("POST", "/v1/tokens", body)).data;
  }

  /** Replaces one of the caller's tokens with one that may do the same and lasts as long. The old one stops working at once. */
  async rotateToken(id: string): Promise<TokenCreated> {
    return (await this.request<TokenCreated>("POST", `/v1/tokens/${id}/rotate`)).data;
  }

  async revokeToken(id: string): Promise<void> {
    await this.request("DELETE", `/v1/tokens/${id}`);
  }

  // ---- signing in with a provider

  /** The providers the service lets people sign in with. Empty if none; needs no token. */
  async oauthProviders(): Promise<OAuthProvider[]> {
    return (await this.request<{ items: OAuthProvider[] }>("GET", "/v1/oauth/providers")).data.items;
  }

  /**
   * Trades the one-time code from a provider sign-in (`sso=` in the address the browser comes
   * back to; for an organization's provider it reads `ORG.CODE`) for a session, and uses it from now on. With multi-factor authentication on, the
   * first try fails with `mfa-required` and leaves the code usable: repeat with `mfaCode`.
   */
  async exchangeOAuthCode(code: string, mfaCode?: string): Promise<AuthResult> {
    const { data } = await this.request<AuthResult>("POST", "/v1/oauth/exchange", { code, ...(mfaCode ? { mfa_code: mfaCode } : {}) });
    this.token = data.token.secret;
    return data;
  }

  /** The providers linked to this account. */
  async listIdentities(): Promise<Identity[]> {
    return (await this.request<{ items: Identity[] }>("GET", "/v1/oauth/identities")).data.items;
  }

  /** Where to send the browser to link a provider to this account. */
  async linkOAuthProvider(provider: OAuthProviderId): Promise<string> {
    return (await this.request<{ url: string }>("POST", `/v1/oauth/${provider}/link`)).data.url;
  }

  /** Unlinks a provider. Fails with 409 if it is the only way to sign in. */
  async unlinkOAuthProvider(provider: OAuthProviderId): Promise<void> {
    await this.request("DELETE", `/v1/oauth/${provider}/link`);
  }

  // ---- single sign-on of an organization

  async getOrgSso(orgId: string): Promise<OrgSso> {
    return (await this.request<OrgSso>("GET", `/v1/orgs/${orgId}/sso`)).data;
  }

  /**
   * Connects the organization's OpenID Connect provider; the service checks the issuer's discovery
   * document first. Leave `clientSecret` out to keep the stored one (the issuer must not change).
   * Needs an admin.
   */
  async setOrgSso(orgId: string, issuer: string, clientId: string, clientSecret?: string): Promise<OrgSso> {
    return (await this.request<OrgSso>("PUT", `/v1/orgs/${orgId}/sso`, { issuer, client_id: clientId, ...(clientSecret ? { client_secret: clientSecret } : {}) })).data;
  }

  /** Removes the provider. Everyone is unlinked from it and it stops being required. */
  async deleteOrgSso(orgId: string): Promise<void> {
    await this.request("DELETE", `/v1/orgs/${orgId}/sso`);
  }

  /**
   * Makes members and admins sign in with the provider; owners are exempt and API tokens are
   * unaffected. The caller must have linked the provider themselves in the browser first.
   */
  async requireSso(orgId: string, required: boolean): Promise<void> {
    await this.request("PUT", `/v1/orgs/${orgId}/sso/requirement`, { required });
  }

  /** Unlinks the caller's account from the organization's provider. */
  async unlinkSso(orgId: string): Promise<void> {
    await this.request("DELETE", `/v1/sso/${orgId}/link`);
  }

  // ---- sessions

  /** Where the account is signed in, in every organization, newest first. */
  async listSessions(): Promise<Session[]> {
    return (await this.request<{ items: Session[] }>("GET", "/v1/sessions")).data.items;
  }

  /** Signs one session out. Ending the current session is a log out. */
  async revokeSession(id: string): Promise<void> {
    await this.request("DELETE", `/v1/sessions/${id}`);
  }

  /** Signs out every session but this one, and returns how many ended. API tokens are not touched. */
  async revokeOtherSessions(): Promise<number> {
    return (await this.request<{ revoked: number }>("POST", "/v1/sessions/revoke-others")).data.revoked;
  }

  // ---- account

  /**
   * Deletes the account for good. The token must be a session, not an API token. `password` is
   * needed if the account has one and `code` if MFA is on. Databases in an organization nobody
   * else belongs to must be deleted first.
   */
  async deleteAccount(confirmEmail: string, password?: string, code?: string): Promise<void> {
    await this.request("POST", "/v1/me/delete", { confirm_email: confirmEmail, password, code });
  }

  // ---- backups

  async listBackups(dbId: string): Promise<Backup[]> {
    return (await this.request<{ items: Backup[] }>("GET", `/v1/databases/${dbId}/backups?page_size=100`)).data.items;
  }

  /** Takes a manual backup and waits for it. */
  async createBackup(dbId: string): Promise<void> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${dbId}/backups`, undefined, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
  }

  /**
   * Asks for a downloadable copy of a backup and waits until it is ready. The copy is a gzipped
   * tar of the backup directory (what `mq-db restore --from` reads) and is kept for 24 hours.
   * Needs db:admin.
   */
  async exportBackup(backupId: string): Promise<BackupExport> {
    let { data: ex } = await this.request<BackupExport>("POST", `/v1/backups/${backupId}/export`);
    while (ex.state === "pending") {
      await sleep(this.poll);
      ex = (await this.request<BackupExport>("GET", `/v1/backups/${backupId}/export`)).data;
    }

    if (ex.state === "failed") throw new Error(`export failed: ${ex.message ?? ""}`);
    return ex;
  }

  /** Downloads a ready export (see {@link exportBackup}) as bytes. */
  async downloadBackup(backupId: string): Promise<Uint8Array> {
    const res = await this.f(`${this.baseUrl}/v1/backups/${backupId}/download`, { redirect: "error", headers: this.token ? { Authorization: `Bearer ${this.token}` } : {} });
    if (!res.ok) {
      let p: { title?: string; detail?: string } = {};
      try { p = await res.json(); } catch { /* not JSON */ }
      throw new MarquireError(res.status, p.title ?? (res.statusText || "Error"), p.detail);
    }
    return new Uint8Array(await res.arrayBuffer());
  }

  /** Creates a new database from a backup and waits for it. The source is not changed. */
  async restore(dbId: string, backupId: string, newName: string): Promise<Database> {
    const { data: op } = await this.request<Operation>("POST", `/v1/databases/${dbId}/restore`,
      { backup_id: backupId, name: newName }, { "Idempotency-Key": newKey() });
    await this.wait(op.id);
    return this.getDatabase((op.resource ?? "").replace(/^databases\//, ""));
  }

  /** Monthly usage. `month` is "YYYY-MM"; default is this month. */
  async usage<T = unknown>(month?: string): Promise<T> {
    return (await this.request<T>("GET", `/v1/usage${month ? `?month=${encodeURIComponent(month)}` : ""}`)).data;
  }
}

// ---- archives

const enc = new TextEncoder();

function octal(n: number, width: number): string {
  return n.toString(8).padStart(width - 1, "0") + "\0";
}

function put(buf: Uint8Array, at: number, text: string, max: number) {
  const b = enc.encode(text);
  if (b.length > max) throw new Error(`"${text}" is too long for an archive entry`);
  buf.set(b, at);
}

/** One ustar entry: a 512-byte header, then the content padded to a multiple of 512. */
function tarEntry(path: string, content: Uint8Array): Uint8Array[] {
  let name = path, prefix = "";
  if (enc.encode(name).length > 100) {
    // ustar splits a long path at a "/" into a prefix (up to 155 bytes) and a name (up to 100).
    let at = -1;
    for (let i = path.indexOf("/"); i >= 0; i = path.indexOf("/", i + 1)) {
      if (enc.encode(path.slice(0, i)).length <= 155 && enc.encode(path.slice(i + 1)).length <= 100) { at = i; break; }
    }

    if (at < 0) throw new Error(`"${path}" is too long for an archive entry`);
    prefix = path.slice(0, at); name = path.slice(at + 1);
  }
  const h = new Uint8Array(512);
  put(h, 0, name, 100);
  put(h, 100, "0000644\0", 8);
  put(h, 108, "0000000\0", 8);
  put(h, 116, "0000000\0", 8);
  put(h, 124, octal(content.length, 12), 12);
  put(h, 136, octal(0, 12), 12);
  h.fill(0x20, 148, 156); // the checksum is computed with this field as spaces
  h[156] = "0".charCodeAt(0);
  put(h, 257, "ustar\0", 6);
  put(h, 263, "00", 2);
  put(h, 345, prefix, 155);
  let sum = 0;
  for (const b of h) sum += b;
  put(h, 148, sum.toString(8).padStart(6, "0") + "\0 ", 8);
  const pad = new Uint8Array((512 - (content.length % 512)) % 512);
  return [h, content, pad];
}

/** Packs documents into a tar.gz. Uses the platform's CompressionStream (Node 18+, browsers, Workers). */
export async function packTarGz(files: Iterable<DocumentFile>): Promise<Blob> {
  const parts: Uint8Array[] = [];
  for (const f of files) parts.push(...tarEntry(f.path, typeof f.content === "string" ? enc.encode(f.content) : f.content));
  parts.push(new Uint8Array(1024)); // end of archive
  const raw = new Blob(parts as BlobPart[]);
  return new Response(raw.stream().pipeThrough(new CompressionStream("gzip"))).blob();
}

/** Quotes a string as a SQL literal. */
const sqlString = (s: string) => `'${s.replaceAll("'", "''")}'`;
/** A LIKE pattern that matches paths starting with `prefix`, whatever characters it holds. */
const likePrefix = (prefix: string) => sqlString(prefix.replace(/[\\%_]/g, (c) => `\\${c}`) + "%");

// ---- receiving webhooks

/**
 * Checks the `Marquire-Signature` header of a delivery. Pass the raw request body (not parsed and
 * re-serialized JSON). `toleranceSeconds` rejects old signatures, which stops replays (default 300).
 * Uses Web Crypto, so it runs on Node 20+, Deno, Bun and Workers.
 */
export async function verifyWebhookSignature(secret: string, header: string, rawBody: string, toleranceSeconds = 300, now = Date.now()): Promise<boolean> {
  const parts = Object.fromEntries(header.split(",").map((p) => p.trim().split("=", 2) as [string, string]));
  const t = Number(parts.t);
  if (!Number.isFinite(t) || !parts.v1 || Math.abs(now / 1000 - t) > toleranceSeconds) return false;
  const key = await crypto.subtle.importKey("raw", enc.encode(secret), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
  const mac = new Uint8Array(await crypto.subtle.sign("HMAC", key, enc.encode(`${parts.t}.${rawBody}`)));
  const want = Array.from(mac, (b) => b.toString(16).padStart(2, "0")).join("");
  if (want.length !== parts.v1.length) return false;
  let diff = 0; // compare without stopping at the first difference
  for (let i = 0; i < want.length; i++) diff |= want.charCodeAt(i) ^ parts.v1.charCodeAt(i);
  return diff === 0;
}

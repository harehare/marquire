// The parts of the API's responses the console reads (api/openapi.yaml has the full shapes).

export interface List<T> { items: T[] }

export interface Limits { max_databases: number; max_backups_per_database?: number; max_members: number; max_tokens: number; max_queries_per_month: number; max_storage_bytes: number; db_memory_bytes?: number; db_cpus?: number; max_always_on_databases?: number; max_branches?: number; query_overage_percent?: number; query_timeout_s?: number; max_concurrent_queries?: number; max_requests_per_second?: number }
// What an operator set for one organization over its plan's. A key that is missing keeps the plan's.
export type LimitOverrides = Partial<Limits>;
export interface AdminPlan { name: string; limits: Limits }
export interface OrgUsage { databases: number; members: number; tokens: number; queries_this_month: number; storage_bytes: number }
export interface Org { id: string; name: string; plan: string; suspended?: boolean; usage: OrgUsage; limits: Limits; member_access?: Access }
// What a member may do with a database; owners and admins may change every one.
export type Access = "none" | "read" | "write";
// own: given on this database, not the organization's default or the role's.
export interface MemberDatabaseAccess { user_id: string; email: string; role: string; access: Access; own: boolean }
export interface OrgSummary { id: string; name: string; role: string }

export interface Me {
  user: { id: string; email: string; email_verified: boolean };
  org: Org;
  role: string;
  mfa_enabled?: boolean;
  mfa_required?: boolean;
  sso_configured?: boolean;
  sso_required?: boolean;
  platform_admin?: boolean;
}

export interface TokenResult { token: { id: string }; secret: string } // no secret for a session: it is in a cookie

export type DatabaseState = "creating" | "active" | "deleting" | string | "deleted";
export interface Database {
  id: string;
  name: string;
  state: DatabaseState;
  access?: Access; // the caller's own
  mqdb_version: string;
  create_time: string;
  delete_time?: string;
  purge_time?: string;
  restored_from?: { backup_id: string; database_id: string };
  branch?: { database_id: string; expire_time: string; shares_pages?: boolean };
  config?: { replicated?: boolean; idle_after_s?: number; protected?: boolean; require_review?: boolean; review_by_admins?: boolean; search_log?: boolean; semantic_search?: boolean; document_history?: boolean };
  replicated_time?: string;
  serving?: { state: "running" | "starting" | "stopped" | "compacting"; reclaimable_bytes?: number; reclaimable_measured_time?: string };
}

export interface DayUsage { day: string; queries: number; errors: number }
export interface DatabaseUsage {
  database_id: string;
  size_bytes?: number | null;
  document_count?: number | null;
  measured_time?: string;
  queries: number;
  errors: number;
  bytes_out: number;
  running_seconds: number;
  cold_starts?: number;
}
export interface Usage {
  month: string;
  queries_limit: number;
  queries_refused_above?: number;
  forecast?: { projected_queries: number; reaches_limit_on?: string };
  days: DayUsage[];
  totals: { queries: number; errors: number; bytes_out: number; running_seconds: number; cold_starts?: number };
  databases: DatabaseUsage[];
}

export interface AuditEvent { time: string; action: string; actor: string; target: string; detail?: string }

export interface Alert { kind: "backup.failed" | "backup.skipped" | "database.down" | "storage.near" | "storage.full" | "check.found"; database_id?: string; title: string; detail: string; open_time: string }
export interface Notifications { usage: boolean; backups: boolean; databases: boolean; documents?: boolean }

export interface Backup { id: string; state: string; create_time: string; bytes?: number | null }
export interface BackupPolicy { enabled: boolean; interval_seconds: number; retain: number; update_time?: string }
export interface MaintenanceWindow { days: string[]; start: string; duration_minutes: number; auto_compact?: boolean }
export interface BackupExport { state: string; message?: string }

/** What a token may do; the values the API's Scope schema allows. */
export const Scope = { DbRead: "db:read", DbWrite: "db:write", DbAdmin: "db:admin", OrgAdmin: "org:admin" } as const;
export type Scope = (typeof Scope)[keyof typeof Scope];
/** The most a member may hold; owners and admins may hold every scope. */
export const ALL_SCOPES: Scope[] = [Scope.DbRead, Scope.DbWrite, Scope.DbAdmin, Scope.OrgAdmin];
export interface ApiToken { id: string; name: string; prefix: string; scopes: Scope[]; database_ids?: string[]; allowed_cidrs?: string[]; last_used_time?: string; expire_time?: string | null }
export interface Member { user_id: string; email: string; role: string; create_time: string }
export interface InvitationPreview { org_name: string; email: string; role: string; invited_by?: string; expire_time: string }
export interface Invitation { id: string; email: string; role: string; expire_time: string }
export interface Webhook { id: string; url: string; events: string[]; enabled: boolean }
export interface Delivery { create_time: string; event_type: string; state: string; attempts: number; last_status?: number; last_error?: string }
export interface Session { id: string; current?: boolean; user_agent?: string; ip?: string; last_used_ip?: string; create_time: string; last_used_time?: string }
export interface AuthorizationRequest { client_name: string; client_domain?: string; redirect_host: string; loopback: boolean; write_requested: boolean; database?: string; org_id: string; org_name: string }
export interface Grant { id: string; client_name: string; org_id: string; scopes: string[]; database_ids: string[]; create_time: string; last_use_time?: string }
export interface AdminAgent { id: string; first_seen_time: string; last_seen_time: string; responding: boolean; databases: number; max_databases: number; free_bytes?: number }
export interface IpAllowlist { cidrs: string[]; your_ip: string }
export interface Identity { provider: string; email?: string; org_id?: string }

export interface OrgSso {
  configured: boolean; required: boolean; issuer?: string; client_id?: string;
  callback_url: string; login_url: string; update_time?: string;
}
export interface Provider { id: string; name: string }

export interface StatusComponent { name: string; status: string; detail?: string }
export interface Status { status: string; components: StatusComponent[]; update_time: string }

export interface AdminOverview {
  users: number; orgs: number; running_instances: number; deliveries_waiting: number; deliveries_failed: number;
  databases: Record<string, number>; operations: Record<string, number>;
}
export interface AdminUser { id: string; email: string; email_verified: boolean; suspended: boolean; create_time: string }
export interface AdminOrg { id: string; name: string; plan: string; suspended: boolean; databases: number; members: number; queries_this_month: number; storage_bytes: number; max_storage_bytes: number; limits: Limits; limit_overrides: LimitOverrides; create_time: string }
export interface AdminOperation { org_id: string; operation: { create_time: string; type: string; target: string; state: string; attempt?: number } }

export interface ImportResult {
  imported: number; skipped_count?: number; failed_count?: number; ignored?: number; truncated?: boolean;
  skipped?: { path: string; reason: string }[]; failed?: { path: string; reason: string }[];
}

export interface Insight { shape_id: string; shape: string; queries: number; errors: number; total_ms: number; avg_ms: number; max_ms: number; bytes_out: number }
export type CheckEvery = "day" | "week" | "manual";
export interface Check { id: string; name: string; every: CheckEvery; state: "never_run" | "passed" | "found" | "failed"; found: number; rows: Record<string, unknown>[]; detail?: string; run_time?: string; next_run_time?: string }
export type Visibility = "private" | "organization";
export interface SavedQuery { id: string; name: string; query: string; visibility: Visibility; mine: boolean; author?: string; create_time: string; update_time: string }
export interface SearchReport { enabled: boolean; from: string; to: string; retention_days: number; items: { query: string; searches: number; empty: number }[] }
export interface InsightReport { from: string; to: string; retention_days: number; items: Insight[] }

export type MetricsRange = "1h" | "24h" | "7d";
export interface MetricPoint { time: string; memory_bytes?: number; cpu_cores?: number; store_bytes: number; documents: number }
export interface MetricsReport { range: MetricsRange; step_seconds: number; memory_limit_bytes?: number; cpu_limit?: number; points: MetricPoint[] }

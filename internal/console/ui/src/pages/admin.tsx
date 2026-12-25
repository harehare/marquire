import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";
import { api } from "../api/client";
import type { AdminAgent, AdminOperation, AdminOrg, AdminOverview, AdminPlan, AdminUser, LimitOverrides, Limits, List } from "../api/types";
import { Modal, useConfirm } from "../components/dialog";
import { Stat, PageHead, Badge, LoadError, Loading, Table, useTitle } from "../components/ui";
import { fmt, human } from "../lib/format";
import { useAction } from "../lib/hooks";

const by = (m: Record<string, number>) => Object.entries(m).map(([k, v]) => `${v} ${k}`).join(", ") || "none";

function Operations({ title, list }: { title: string; list: List<AdminOperation> }) {
  return (
    <div>
      <h2>{title}</h2>
      {list.items.length ? (
        <div className="card">
          <Table head={["Created", "Type", "Target", "State", "Attempt", "Org"]}>
            {list.items.map(({ org_id, operation: o }, i) => (
              <tr key={i}>
                <td>{fmt(o.create_time)}</td><td>{o.type}</td><td className="mono">{o.target}</td><td><Badge state={o.state} /></td>
                <td>{String(o.attempt ?? "")}</td><td className="mono">{org_id.slice(0, 8)}…</td>
              </tr>
            ))}
          </Table>
        </div>
      ) : <p className="muted">None.</p>}
    </div>
  );
}

const gib = (n?: number) => (n === undefined ? "unknown" : (n / 2 ** 30).toFixed(1) + " GiB");

function Users() {
  const run = useAction();
  const ask = useConfirm();
  const [email, setEmail] = useState("");
  const [found, setFound] = useState<AdminUser | null>(null);
  const [missing, setMissing] = useState(false);

  const look = async (ev: React.FormEvent) => {
    ev.preventDefault();
    setMissing(false);

    try {
      setFound(await api<AdminUser>("GET", "/admin/users?email=" + encodeURIComponent(email.trim())));
    } catch {
      setFound(null);
      setMissing(true);
    }
  };

  const toggle = async (u: AdminUser) => {
    const suspended = !u.suspended;
    const text = suspended
      ? `${u.email} can no longer sign in, and every token of theirs stops working in every organization. Their organizations stay as they are.`
      : `${u.email} can sign in again.`;

    if (!(await ask(suspended ? "Suspend user?" : "Lift the suspension?", text, suspended ? "Suspend" : "Lift"))) return;
    await run(async () => { setFound(await api<AdminUser>("PATCH", `/admin/users/${u.id}`, { suspended })); }, suspended ? `${u.email} is suspended.` : `${u.email} can sign in again.`);
  };

  return (
    <div>
      <h2>Users</h2>
      <div className="card">
        <form className="row" onSubmit={(ev) => void look(ev)}>
          <label>Email<input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} placeholder="someone@example.com" /></label>
          <button className="secondary" type="submit">Find</button>
        </form>
        {missing && <p className="muted">No user has that address.</p>}
        {found && (
          <Table head={["Email", "Verified", "Created", "Status"]}>
            <tr>
              <td>{found.email}</td>
              <td>{found.email_verified ? "yes" : "no"}</td>
              <td>{fmt(found.create_time)}</td>
              <td>
                {found.suspended && <Badge state="failed">suspended</Badge>}{" "}
                <button className="secondary" onClick={() => void toggle(found)}>{found.suspended ? "Lift" : "Suspend"}</button>
              </td>
            </tr>
          </Table>
        )}
      </div>
    </div>
  );
}

function Agents({ list }: { list: AdminAgent[] }) {
  return (
    <div>
      <h2>Database hosts</h2>
      {list.length ? (
        <div className="card">
          <Table head={["Agent", "State", "Databases", "Free disk", "Last contact"]}>
            {list.map((a) => (
              <tr key={a.id}>
                <td className="mono">{a.id}</td>
                <td><Badge state={a.responding ? "active" : "failed"} /></td>
                <td>{a.max_databases ? `${a.databases} of ${a.max_databases}` : String(a.databases)}</td>
                <td>{gib(a.free_bytes)}</td><td>{fmt(a.last_seen_time)}</td>
              </tr>
            ))}
          </Table>
        </div>
      ) : <p className="muted">None has asked for work yet.</p>}
    </div>
  );
}

const MIB = 1024 * 1024;

// How each limit is typed in the form: the key, its label, and what one unit is in the API's.
const LIMIT_FIELDS: { key: keyof Limits; label: string; unit: number; step?: string }[] = [
  { key: "max_databases", label: "Databases", unit: 1 },
  { key: "max_backups_per_database", label: "Backups per database", unit: 1 },
  { key: "max_tokens", label: "API tokens", unit: 1 },
  { key: "max_members", label: "Members", unit: 1 },
  { key: "max_queries_per_month", label: "Queries per month", unit: 1 },
  { key: "max_storage_bytes", label: "Storage (MB)", unit: 1e6 },
  { key: "db_memory_bytes", label: "Memory per database (MiB)", unit: MIB },
  { key: "db_cpus", label: "CPU cores per database", unit: 1, step: "0.1" },
  { key: "max_always_on_databases", label: "Always-on databases", unit: 1 },
  { key: "max_branches", label: "Branches", unit: 1 },
  { key: "query_overage_percent", label: "Queries allowed over the limit (%)", unit: 1 },
  { key: "query_timeout_s", label: "Query timeout (seconds)", unit: 1 },
  { key: "max_concurrent_queries", label: "Requests in flight", unit: 1 },
  { key: "max_requests_per_second", label: "Requests per second", unit: 1 },
];

const overridden = (o: LimitOverrides) => Object.values(o).some((v) => v !== undefined && v !== null);

// The limits of one organization alone, over its plan's. A field left empty keeps the plan's.
function LimitsDialog({ org, plan, onClose }: { org: AdminOrg; plan?: Limits; onClose: () => void }) {
  const run = useAction();
  const [text, setText] = useState<Record<string, string>>(() =>
    Object.fromEntries(LIMIT_FIELDS.map((f) => [f.key, org.limit_overrides[f.key] === undefined ? "" : String(org.limit_overrides[f.key]! / f.unit)])));
  const save = async (limit_overrides: LimitOverrides) => {
    if (await run(() => api("PATCH", `/admin/orgs/${org.id}`, { limit_overrides }), `Limits of ${org.name} saved.`)) onClose();
  };
  return (
    <Modal wide onClose={onClose} labelledBy="limits-title">
      <h3 id="limits-title">Limits of {org.name}</h3>
      <p className="muted">Leave a field empty to use the {org.plan} plan's. The organization sees the change in its activity log, and its running databases take up new memory and CPU limits within a minute. A new query timeout or storage limit reaches a database when it next starts.</p>
      <form onSubmit={(e) => {
        e.preventDefault();
        const out: Record<string, number> = {};

        for (const f of LIMIT_FIELDS) if (text[f.key] !== "") out[f.key] = Math.round(Number(text[f.key]) * f.unit * 1000) / 1000;
        void save(out);
      }}>
        <div className="row">
          {LIMIT_FIELDS.map((f) => (
            <label key={f.key}>{f.label}
              <input type="number" min="0" step={f.step ?? "any"} aria-label={f.label} value={text[f.key]}
                placeholder={plan?.[f.key] === undefined ? "" : String(plan[f.key]! / f.unit)}
                onChange={(e) => setText({ ...text, [f.key]: e.target.value })} />
            </label>
          ))}
        </div>
        <div className="toolbar end">
          <button type="button" className="secondary" onClick={onClose}>Cancel</button>
          <button type="button" className="secondary" disabled={!overridden(org.limit_overrides)} onClick={() => void save({})}>Use the plan's</button>
          <button className="primary" type="submit">Save</button>
        </div>
      </form>
    </Modal>
  );
}

// The plans of the service's plans file, as the service has them.
function Plans({ plans }: { plans: AdminPlan[] }) {
  const cell = (n: number | undefined, unit = 1, suffix = "") => (n ? `${n / unit}${suffix}` : "default");
  return (
    <div>
      <h2>Plans</h2>
      <div className="card">
        <Table head={["Plan", "Databases", "Backups each", "Tokens", "Members", "Queries a month", "Storage", "Memory each", "CPUs each", "Always on", "Branches"]}>
          {plans.map(({ name, limits: l }) => (
            <tr key={name}>
              <td>{name}</td><td>{l.max_databases}</td><td>{l.max_backups_per_database}</td><td>{l.max_tokens}</td><td>{l.max_members}</td>
              <td>{l.max_queries_per_month}</td><td>{human(l.max_storage_bytes)}</td>
              <td>{cell(l.db_memory_bytes, MIB, " MiB")}</td><td>{cell(l.db_cpus)}</td><td>{l.max_always_on_databases ?? 0}</td><td>{l.max_branches ?? 0}</td>
            </tr>
          ))}
        </Table>
      </div>
      <p className="muted">Defined by the file named by <code>MARQUIRE_PLANS_FILE</code>; a change takes a restart. An organization can have limits of its own, over its plan's.</p>
    </div>
  );
}

// Operations for people who run the service. The server decides who may see this; a customer
// gets a 404 and sees an empty page.
export function AdminPage() {
  useTitle("Administration");
  const run = useAction();
  const ask = useConfirm();
  const overview = useQuery({ queryKey: ["admin", "overview"], queryFn: () => api<AdminOverview>("GET", "/admin/overview") });
  const orgs = useQuery({ queryKey: ["admin", "orgs"], queryFn: () => api<List<AdminOrg>>("GET", "/admin/orgs?page_size=100") });
  const plans = useQuery({ queryKey: ["admin", "plans"], queryFn: () => api<{ items: AdminPlan[] }>("GET", "/admin/plans") });
  const [editing, setEditing] = useState<string | null>(null);
  const agents = useQuery({ queryKey: ["admin", "agents"], queryFn: () => api<{ items: AdminAgent[] }>("GET", "/admin/agents") });
  const failed = useQuery({ queryKey: ["admin", "failed"], queryFn: () => api<List<AdminOperation>>("GET", "/admin/operations?state=failed&page_size=20") });
  const waiting = useQuery({ queryKey: ["admin", "waiting"], queryFn: () => api<List<AdminOperation>>("GET", "/admin/operations?state=pending&page_size=20") });

  const error = overview.error ?? orgs.error ?? failed.error ?? waiting.error ?? agents.error ?? plans.error;

  // The one refusal there is something to do about.
  if (error instanceof Error && error.message.includes("multi-factor")) {
    return <><PageHead title="Administration" /><div className="notice">Administrators need multi-factor authentication. <Link to="/settings/account">Set it up in your account</Link>, then come back.</div></>;
  }

  if (error) return <LoadError error={error} />;

  if (!overview.data || !orgs.data || !failed.data || !waiting.data || !agents.data || !plans.data) return <Loading />;
  const ov = overview.data;
  return (
    <div>
      <PageHead title="Administration" />
      <div className="card grid five">
        <Stat label="Users" value={ov.users ?? 0} />
        <Stat label="Organizations" value={ov.orgs ?? 0} />
        <Stat label="Running databases" value={ov.running_instances ?? 0} />
        <Stat label="Webhooks waiting" value={ov.deliveries_waiting ?? 0} />
        <Stat label="Webhooks given up" value={ov.deliveries_failed ?? 0} />
      </div>
      <p className="muted">{"Databases: " + by(ov.databases) + ". Operations: " + by(ov.operations) + "."}</p>
      <Agents list={agents.data.items} />
      <Plans plans={plans.data.items} />
      <h2>Organizations</h2>
      <div className="card">
        <Table head={["Name", "Plan", "Databases", "Members", "Queries this month", "Storage", "Created", "Status"]}>
          {orgs.data.items.map((o) => (
            <tr key={o.id}>
              <td className="nowrap">{o.name}</td>
              <td className="nowrap">
                <select aria-label={"plan of " + o.name} value={o.plan} onChange={async (e) => {
                  const plan = e.target.value;

                  if (!(await ask("Change plan?", `${o.name} moves from ${o.plan} to ${plan}. The organization sees this in its activity log.`, "Change plan"))) return;
                  await run(() => api("PATCH", `/admin/orgs/${o.id}`, { plan }), `${o.name} is now on ${plan}.`);
                }}>
                  {plans.data.items.map((p) => <option key={p.name} value={p.name}>{p.name}</option>)}
                </select>
                {overridden(o.limit_overrides) && <> <Badge state="pending">own limits</Badge></>}
                {" "}<button className="secondary" onClick={() => setEditing(o.id)}>Limits</button>
              </td>
              <td>{String(o.databases)}</td><td>{String(o.members)}</td><td>{String(o.queries_this_month)}</td>
              <td title={`${Math.round((o.storage_bytes / o.max_storage_bytes) * 100)}% of the ${o.plan} plan`}>{human(o.storage_bytes)} / {human(o.max_storage_bytes)}</td>
              <td>{fmt(o.create_time)}</td>
              <td>
                {o.suspended && <Badge state="failed">suspended</Badge>}{" "}
                <button className="secondary" onClick={async () => {
                  const suspended = !o.suspended;
                  const text = suspended
                    ? `${o.name} can no longer add or change anything, and its API tokens stop working. Its members can still sign in, look around and delete. The organization sees this in its activity log.`
                    : `${o.name} gets its data back. The organization sees this in its activity log.`;

                  if (!(await ask(suspended ? "Suspend organization?" : "Lift the suspension?", text, suspended ? "Suspend" : "Lift"))) return;
                  await run(() => api("PATCH", `/admin/orgs/${o.id}`, { suspended }), suspended ? `${o.name} is suspended.` : `${o.name} is open again.`);
                }}>{o.suspended ? "Lift" : "Suspend"}</button>
              </td>
            </tr>
          ))}
        </Table>
      </div>
      {orgs.data.items.filter((o) => o.id === editing).map((o) => (
        <LimitsDialog key={o.id} org={o} plan={plans.data.items.find((p) => p.name === o.plan)?.limits} onClose={() => setEditing(null)} />
      ))}
      <Users />
      <Operations title="Failed operations" list={failed.data} />
      <Operations title="Waiting operations" list={waiting.data} />
      <p className="muted"><Link to="/status">Public status page</Link></p>
    </div>
  );
}

import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";
import { api } from "../api/client";
import type { AdminAgent, AdminOperation, AdminOrg, AdminOverview, AdminUser, List } from "../api/types";
import { useConfirm } from "../components/dialog";
import { Badge, LoadError, Loading, Table, useTitle } from "../components/ui";
import { fmt, human } from "../lib/format";
import { useAction } from "../lib/hooks";

const by = (m: Record<string, number>) => Object.entries(m).map(([k, v]) => `${v} ${k}`).join(", ") || "none";

function Stat({ label, v }: { label: string; v?: number }) {
  return <div className="stat"><div className="muted">{label}</div><div className="big">{String(v ?? 0)}</div></div>;
}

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

// Operations for people who run the service. The server decides who may see this; a customer
// gets a 404 and sees an empty page.
export function AdminPage() {
  useTitle("Administration");
  const run = useAction();
  const ask = useConfirm();
  const overview = useQuery({ queryKey: ["admin", "overview"], queryFn: () => api<AdminOverview>("GET", "/admin/overview") });
  const orgs = useQuery({ queryKey: ["admin", "orgs"], queryFn: () => api<List<AdminOrg>>("GET", "/admin/orgs?page_size=100") });
  const agents = useQuery({ queryKey: ["admin", "agents"], queryFn: () => api<{ items: AdminAgent[] }>("GET", "/admin/agents") });
  const failed = useQuery({ queryKey: ["admin", "failed"], queryFn: () => api<List<AdminOperation>>("GET", "/admin/operations?state=failed&page_size=20") });
  const waiting = useQuery({ queryKey: ["admin", "waiting"], queryFn: () => api<List<AdminOperation>>("GET", "/admin/operations?state=pending&page_size=20") });

  const error = overview.error ?? orgs.error ?? failed.error ?? waiting.error ?? agents.error;

  if (error) return <LoadError error={error} />;

  if (!overview.data || !orgs.data || !failed.data || !waiting.data || !agents.data) return <Loading />;
  const ov = overview.data;
  return (
    <div>
      <h1>Administration</h1>
      <div className="stats">
        <Stat label="Users" v={ov.users} />
        <Stat label="Organizations" v={ov.orgs} />
        <Stat label="Running databases" v={ov.running_instances} />
        <Stat label="Webhooks waiting" v={ov.deliveries_waiting} />
        <Stat label="Webhooks given up" v={ov.deliveries_failed} />
      </div>
      <p className="muted">{"Databases: " + by(ov.databases) + ". Operations: " + by(ov.operations) + "."}</p>
      <Agents list={agents.data.items} />
      <h2>Organizations</h2>
      <div className="card">
        <Table head={["Name", "Plan", "Databases", "Members", "Queries this month", "Storage", "Created", "Status"]}>
          {orgs.data.items.map((o) => (
            <tr key={o.id}>
              <td>{o.name}</td>
              <td>
                <select aria-label={"plan of " + o.name} value={o.plan} onChange={async (e) => {
                  const plan = e.target.value;

                  if (!(await ask("Change plan?", `${o.name} moves from ${o.plan} to ${plan}. The organization sees this in its activity log.`, "Change plan"))) return;
                  await run(() => api("PATCH", `/admin/orgs/${o.id}`, { plan }), `${o.name} is now on ${plan}.`);
                }}>
                  {["free", "pro"].map((p) => <option key={p} value={p}>{p}</option>)}
                </select>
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
      <Users />
      <Operations title="Failed operations" list={failed.data} />
      <Operations title="Waiting operations" list={waiting.data} />
      <p className="muted"><Link to="/status">Public status page</Link></p>
    </div>
  );
}

import { useQueries, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";
import { api, idempotencyKey, request } from "../api/client";
import { useDatabases } from "../api/hooks";
import type { AuditEvent, Database, List, Usage } from "../api/types";
import { useMe } from "../auth/session";
import { DayChart, LimitNotices, Sparkline } from "../components/charts";
import { useConfirm } from "../components/dialog";
import { Badge, CopyButton, LoadError, Loading, PageHead, PageSub, Stat, useTitle, BranchBadge } from "../components/ui";
import { fmt, human, DB_NAME_PATTERN } from "../lib/format";
import { branchTree, type Listed } from "../lib/branches";
import { useAction } from "../lib/hooks";
import { databasePath, orgPath } from "../routes";

const SERVING_LABEL = { running: "Running", starting: "Starting", stopped: "Scaled to zero", compacting: "Compacting" } as const;
const SERVING_HINT = {
  running: "Serving queries now.",
  starting: "Starting; queries wait a moment.",
  stopped: "Stopped while idle; the next query starts it.",
  compacting: "Stopped while its store is compacted; queries get 503 until it is done.",
} as const;
const SPARK_CARDS = 12; // cards that get a chart: each one is a request of its own

function CreateForm() {
  const me = useMe();
  const run = useAction();
  const [name, setName] = useState("");
  return (
    <form className="create" onSubmit={async (ev) => {
      ev.preventDefault();

      if (await run(() => api("POST", "/databases", { name }, idempotencyKey()), `Creating ${name}…`)) setName("");
    }}>
      <input placeholder="database name" required pattern={DB_NAME_PATTERN} aria-label="database name" value={name} onChange={(e) => setName(e.target.value)} />
      <button className="primary" disabled={!me.user.email_verified} type="submit">Create database</button>
    </form>
  );
}

// The latest changes, without the sign-ins that would otherwise be most of them.
function ActivityCard({ events }: { events: AuditEvent[] }) {
  const me = useMe();
  const shown = events.filter((e) => !e.action.startsWith("session.")).slice(0, 4);
  return (
    <div className="card">
      <h3>Recent activity</h3>
      {shown.length ? (
        <ul className="plain recent">
          {shown.map((e, i) => <li key={i}><span className="mono" title={e.target}>{e.action}</span><span className="muted">{fmt(e.time)}</span></li>)}
        </ul>
      ) : <div className="muted">Nothing yet.</div>}
      <Link className="more" to={orgPath(me.org.id, "/settings/organization")}>All activity</Link>
    </div>
  );
}

function StartCard() {
  const line = `curl -s ${location.origin}/v1/databases \\\n  -H "Authorization: Bearer $MARQUIRE_TOKEN"`;
  return (
    <div className="card connect">
      <h3>Connect from code</h3>
      <pre className="mono">{line}</pre>
      <div className="toolbar">
        <span className="grow"><Link to="/settings/tokens">Create a token</Link> · <a href="/api">API reference</a></span>
        <CopyButton text={line} />
      </div>
    </div>
  );
}

// The databases that were deleted and can still be brought back. Nothing is shown without one.
function RecentlyDeleted() {
  const me = useMe();
  const run = useAction();
  const ask = useConfirm();
  const q = useQuery({ queryKey: ["databases", "deleted"], queryFn: () => api<List<Database>>("GET", "/databases?deleted=true&page_size=100").catch(() => null) });
  const list = q.data?.items.filter((d) => d.state === "deleted") ?? [];

  if (!list.length) return null;

  const restore = (d: Database) => run(() => api("POST", `/databases/${d.id}/undelete`, {}), `${d.name} is back`);
  const purge = async (d: Database) => {
    if (!(await ask(`Remove ${d.name} for good?`, "Its data and backups are removed now. This cannot be undone.", "Remove for good"))) return;
    await run(() => api("POST", `/databases/${d.id}/purge`, undefined, idempotencyKey()), `Removing ${d.name}…`);
  };

  return (
    <div className="card">
      <h3>Recently deleted</h3>
      <p className="muted">They still count against your storage until they are removed.</p>
      <table>
        <thead><tr><th>Name</th><th>Removed on</th><th /></tr></thead>
        <tbody>
          {list.map((d) => (
            <tr key={d.id}>
              <td>{d.name}</td>
              <td>{d.purge_time ? fmt(d.purge_time) : ""}</td>
              <td>
                <button className="small" aria-label={"restore " + d.name} disabled={!me.user.email_verified} onClick={() => void restore(d)}>Restore</button>{" "}
                <button className="danger small" aria-label={"remove " + d.name + " for good"} disabled={!me.user.email_verified} onClick={() => void purge(d)}>Remove now</button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function DatabasesPage() {
  useTitle("Databases");
  const me = useMe();
  const run = useAction();
  const ask = useConfirm();
  const dbs = useDatabases();
  const items = dbs.data?.items;

  const usage = useQuery({ queryKey: ["usage"], queryFn: () => api<Usage>("GET", "/usage").catch(() => null) });
  // Only owners and admins may read the log; for the others the card is left out.
  const recent = useQuery({
    queryKey: ["audit-log", me.org.id, 100], enabled: !!items?.length,
    queryFn: () => api<List<AuditEvent>>("GET", `/orgs/${me.org.id}/audit-log?page_size=100`).then((r) => r.items, () => null),
  });
  const daily = useQueries({
    queries: (items ?? []).slice(0, SPARK_CARDS).map((d) => ({
      queryKey: ["usage", d.id], queryFn: () => api<Usage>("GET", "/usage?database_id=" + d.id).catch(() => null),
    })),
  });

  if (dbs.isPending) return <Loading />;

  if (dbs.isError) return <LoadError error={dbs.error} />;
  const list = dbs.data.items;
  const mine = new Map((usage.data?.databases || []).map((x) => [x.database_id, x]));
  const total = (k: "document_count" | "size_bytes") => list.reduce((n, d) => n + (mine.get(d.id)?.[k] || 0), 0);

  const remove = async (d: Database) => {
    if (!(await ask(`Delete ${d.name}?`, "It stops serving now. Where this service keeps deleted databases, it can be restored from “Recently deleted” for a while; after that its data and backups are removed.", "Delete database"))) return;
    await run(async () => {
      const cur = await request<Database>("GET", "/databases/" + d.id);
      await api("DELETE", "/databases/" + d.id, undefined, { "If-Match": cur.headers.get("ETag") ?? "", ...idempotencyKey() });
    }, `Deleting ${d.name}…`);
  };

  const tile = ({ db: d, source }: Listed) => {
    const m = mine.get(d.id), days = daily[list.indexOf(d)]?.data;
    const facts = m?.document_count == null ? "Size is measured while it runs" : `${m.document_count} document${m.document_count === 1 ? "" : "s"} · ${human(m.size_bytes || 0)}`;
    return (
      <article className={d.branch ? "tile branch" : "tile"} key={d.id}>
        <div className="tile-head"><Link className="tile-name" to={databasePath(me.org.id, d.id)}>{d.name}</Link><Badge state={d.state} /></div>
        {d.branch && <div><BranchBadge /> <span className="muted">of {source ? <Link to={databasePath(me.org.id, source.id)}>{source.name}</Link> : "another database"}</span></div>}
        <div className="muted">{m?.document_count === 0 ? "No documents yet" : facts}</div>
        {d.serving && <div className="muted" title={SERVING_HINT[d.serving.state]}>{SERVING_LABEL[d.serving.state]}{d.serving.reclaimable_bytes ? ` · ${human(d.serving.reclaimable_bytes)} to reclaim` : ""}</div>}
        {days ? <Sparkline usage={days} /> : null}
        <div className="tile-foot">
          <span className="muted">{m?.queries || 0} queries this month</span>
          <button className="danger small" aria-label={"delete " + d.name} disabled={d.state === "deleting" || !me.user.email_verified} onClick={() => void remove(d)}>Delete</button>
        </div>
      </article>
    );
  };

  return (
    <div>
      <PageHead title="Databases">{list.length ? <CreateForm /> : null}</PageHead>
      <PageSub>Each database holds Markdown documents that you can query with SQL.</PageSub>
      <LimitNotices org={me.org} />
      {list.length ? (
        <div className="dash">
          <div className="card grid">
            <Stat label="Databases" value={me.org.usage.databases} of={me.org.limits.max_databases} />
            <Stat label="Documents" value={total("document_count")} />
            <Stat label="Queries this month" value={me.org.usage.queries_this_month} of={me.org.limits.max_queries_per_month} />
            <Stat label="Stored, with backups" value={human(me.org.usage.storage_bytes)} of={human(me.org.limits.max_storage_bytes)} />
          </div>
          <div className="tiles">{branchTree(list).map(tile)}</div>
          <div className="pair">
            {usage.data ? <div className="card"><h3>Queries per day, {usage.data.month}</h3><DayChart usage={usage.data} /></div> : null}
            {recent.data ? <ActivityCard events={recent.data} /> : null}
          </div>
          <StartCard />
        </div>
      ) : (
        <div className="card">
          <h3>Create your first database</h3>
          <ol className="steps">
            <li>Name a database and press Create. It is ready in a few seconds.</li>
            <li>Add your Markdown, or the sample documents.</li>
            <li>Query headings, code blocks and links with SQL.</li>
          </ol>
          <CreateForm />
        </div>
      )}
      <RecentlyDeleted />
    </div>
  );
}

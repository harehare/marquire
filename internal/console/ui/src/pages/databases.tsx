import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { api, idempotencyKey } from "../api/client";
import { MAX_LISTED, type Doc } from "../api/docs";
import { useDatabases } from "../api/hooks";
import type { AuditEvent, Database, List, Usage } from "../api/types";
import { useMe } from "../auth/session";
import { AlertNotices } from "../components/alerts";
import { DayChart, LimitNotices, Sparkline } from "../components/charts";
import { activityText } from "../lib/activity";
import { useConfirm } from "../components/dialog";
import { Badge, CopyButton, LoadError, Loading, PageHead, PageSub, Stat, useTitle, BranchBadge } from "../components/ui";
import { ago, DB_NAME_PATTERN, fmt, human, isNew, plural } from "../lib/format";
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

// Opens the database once it is asked for: its page says when it is ready, and what to do first.
function CreateForm() {
  const me = useMe();
  const navigate = useNavigate();
  const run = useAction();
  const [name, setName] = useState("");
  return (
    <form className="create" onSubmit={(ev) => {
      ev.preventDefault();

      void run(async () => {
        const { resource } = await api<{ resource: string }>("POST", "/databases", { name }, idempotencyKey());
        void navigate(databasePath(me.org.id, resource.replace("databases/", "")));
      });
    }}>
      <input placeholder="database name" required pattern={DB_NAME_PATTERN} aria-label="database name" value={name} onChange={(e) => setName(e.target.value)} />
      <button className="primary" disabled={!me.user.email_verified} type="submit">Create database</button>
    </form>
  );
}

// The latest changes, without the sign-ins that would otherwise be most of them.
function ActivityCard({ events, names }: { events: AuditEvent[]; names: Map<string, string> }) {
  const me = useMe();
  // Signing up makes a token and drops it once the console has a session.
  const dropped = new Set(events.filter((e) => e.action === "token.revoke").map((e) => e.target));
  const atSignup = new Set(events.filter((e) => e.action === "token.create" && e.detail?.startsWith("name default ") && dropped.has(e.target)).map((e) => e.target));
  const shown = events.filter((e) => !e.action.startsWith("session.") && !atSignup.has(e.target)).slice(0, 4);
  return (
    <div className="card">
      <h2 className="sub">Recent activity</h2>
      {shown.length ? (
        <ul className="plain recent">
          {shown.map((e, i) => <li key={i}><span title={e.action + " " + e.target}>{activityText(e.action)}<span className="mono muted"> {names.get(e.target.replace("databases/", ""))}</span></span><span className="muted" title={fmt(e.time)}>{ago(e.time)}</span></li>)}
        </ul>
      ) : <div className="muted">Nothing yet.</div>}
      <Link className="more" to={orgPath(me.org.id, "/settings/organization#activity")}>All activity</Link>
    </div>
  );
}

function StartCard() {
  const line = `curl -s ${location.origin}/v1/databases \\\n  -H "Authorization: Bearer $MARQUIRE_TOKEN"`;
  return (
    <div className="card connect">
      <h2 className="sub">Connect from code</h2>
      <pre className="mono" tabIndex={0}>{line}</pre>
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
      <h2 className="sub">Recently deleted</h2>
      <p className="muted">They still count against your storage until they are removed.</p>
      <table>
        <thead><tr><th>Name</th><th>Removed on</th><th><span className="visually-hidden">Actions</span></th></tr></thead>
        <tbody>
          {list.map((d) => (
            <tr key={d.id}>
              <td>{d.name}</td>
              <td>{d.purge_time ? fmt(d.purge_time) : ""}</td>
              <td className="actions">
                <button className="secondary small" aria-label={"restore " + d.name} disabled={!me.user.email_verified} onClick={() => void restore(d)}>Restore</button>{" "}
                <button className="danger small" aria-label={"Remove now: " + d.name} disabled={!me.user.email_verified} onClick={() => void purge(d)}>Remove now</button>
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
  const creates = me.role !== "member" || (me.org.member_access ?? "write") === "write";
  const qc = useQueryClient();
  const dbs = useDatabases();
  const items = dbs.data?.items;

  const usage = useQuery({ queryKey: ["usage"], queryFn: () => api<Usage>("GET", "/usage").catch(() => null),
    refetchInterval: (q) => (items?.some((d) => isNew(d) && q.state.data?.databases.find((x) => x.database_id === d.id)?.document_count == null) ? 10_000 : false) });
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
  // What a screen has read since the last measurement is newer than it.
  const documents = (id: string) => {
    const m = mine.get(id), read = qc.getQueryState<Doc[]>(["sql", id, "docs"]);
    return read?.data && read.data.length <= MAX_LISTED && read.dataUpdatedAt > Date.parse(m?.measured_time ?? "1970-01-01") ? read.data.length : m?.document_count;
  };
  const queried = !!usage.data?.totals.queries;
  const counts = list.map((d) => documents(d.id));

  const tile = ({ db: d, source }: Listed) => {
    const m = mine.get(d.id), days = daily[list.indexOf(d)]?.data;
    const n = documents(d.id);
    const facts = n == null ? (isNew(d) ? "New: measured within a minute" : "Not measured yet") : n === 0 ? "No documents yet" : plural(n, "document") + (m?.size_bytes ? " · " + human(m.size_bytes) : "");
    const reclaim = d.serving?.reclaimable_bytes ? ` · ${human(d.serving.reclaimable_bytes)} to reclaim` : "";
    const serving = d.state === "active" ? d.serving?.state : undefined;
    return (
      <article className={d.branch ? "tile branch" : "tile"} key={d.id}>
        <div className="tile-head">
          <Link className="tile-name" to={databasePath(me.org.id, d.id)}>{d.name}</Link>
          {serving ? <span title={SERVING_HINT[serving]}><Badge state={"serving-" + serving}>{SERVING_LABEL[serving]}</Badge></span> : <Badge state={d.state} />}
        </div>
        {d.access === "read" && <div className="muted">Read only</div>}
        {d.branch && <div className="tile-source"><BranchBadge /> <span className="muted">of {source ? <Link to={databasePath(me.org.id, source.id)}>{source.name}</Link> : "another database"}</span></div>}
        <div className="muted">{facts}{reclaim}</div>
        <div className="tile-foot muted">
          {days?.days.some((x) => x.queries) ? <Sparkline usage={days} /> : null}
          {m?.queries ? plural(m.queries, "query", "queries") : "No queries"} this month
        </div>
      </article>
    );
  };

  return (
    <div>
      <PageHead title="Databases">{list.length && creates ? <CreateForm /> : null}</PageHead>
      <PageSub>Each database holds Markdown documents that you can query with SQL.</PageSub>
      <LimitNotices org={me.org} />
      <AlertNotices />
      {list.length ? (
        <div className="dash">
          <div className="card grid">
            <Stat label="Databases" value={me.org.usage.databases} of={me.org.limits.max_databases} />
            <Stat label="Documents" value={counts.some((n) => n != null) ? counts.reduce<number>((n, c) => n + (c ?? 0), 0) : "—"} />
            <Stat label="Queries this month" value={me.org.usage.queries_this_month} of={me.org.limits.max_queries_per_month} />
            <Stat label="Stored, with backups" value={human(me.org.usage.storage_bytes)} of={human(me.org.limits.max_storage_bytes)} />
          </div>
          <div className="tiles">{branchTree(list).map(tile)}</div>
          <div className="pair">
            {!queried ? <StartCard /> : usage.data ? <div className="card"><h2 className="sub">Queries per day, {usage.data.month}</h2><DayChart usage={usage.data} /></div> : null}
            {recent.data ? <ActivityCard events={recent.data} names={new Map(list.map((d) => [d.id, d.name]))} /> : null}
          </div>
          {queried && <StartCard />}
        </div>
      ) : !creates ? (
        <div className="card">
          <h2 className="sub">No databases yet</h2>
          <p className="muted">You see the databases of {me.org.name} that an owner or admin gives you access to.</p>
        </div>
      ) : (
        <div className="card">
          <h2 className="sub">Create your first database</h2>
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

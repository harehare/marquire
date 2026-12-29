import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { Link, useParams } from "react-router";
import { api } from "../../api/client";
import { useDatabases } from "../../api/hooks";
import type { Database, Usage } from "../../api/types";
import { useMe } from "../../auth/session";
import { AlertNotices } from "../../components/alerts";
import { Badge, CopyButton, LoadError, Loading, Note, PageHead, Tabs, useHashTab, useTitle, BranchBadge } from "../../components/ui";
import { fmt, human, isNew, num } from "../../lib/format";
import { mayWrite } from "../../lib/roles";
import { databasePath } from "../../routes";
import { MAX_LISTED, useDocs } from "../../api/docs";
import { patchDatabase } from "./actions";
import { BranchesPanel } from "./branches-panel";
import { DATABASE_TABS } from "./tabs";
import { SettingsPanel } from "./settings-panel";
import { BackupsPanel } from "./backups-panel";
import { ChecksPanel } from "./checks-panel";
import { ConnectPanel } from "./connect-panel";
import { DocumentsPanel } from "./documents-panel";
import { FirstSteps } from "./first-steps";
import { InsightsPanel } from "./insights-panel";
import { SearchLog } from "./search-log";
import { MetricsCard } from "./metrics-panel";
import { OverviewPanel } from "./overview-panel";
import { QueryPanel } from "./query-panel";
import { SearchPanel } from "./search-panel";

type Tab = (typeof DATABASE_TABS)[number][0];

// Hidden sections keep what was typed.
function DatabaseView({ id }: { id: string }) {
  const me = useMe();
  const db = useQuery({
    queryKey: ["database", id], queryFn: () => api<Database>("GET", "/databases/" + id),
    refetchInterval: (q) => (q.state.data && (q.state.data.state === "creating" || q.state.data.state === "deleting") ? 1500 : false),
  });
  const use = useQuery({ queryKey: ["usage", id], queryFn: () => api<Usage>("GET", "/usage?database_id=" + id).catch(() => null), // size and count are a bonus
    refetchInterval: (q) => (db.data && isNew(db.data) && q.state.data?.databases?.[0]?.document_count == null ? 10_000 : false) });
  const [tab, setTab] = useHashTab<Tab>(DATABASE_TABS);
  const [filter, setFilter] = useState("");
  const [injected, setInjected] = useState<{ text: string; n: number } | null>(null);
  const [restoring, setRestoring] = useState<string | null>(null);
  const [steps, setSteps] = useState<"shown" | "hidden" | null>(null);
  useTitle(db.data?.name ?? "Database");
  const source = useDatabases().data?.items.find((x) => x.id === db.data?.branch?.database_id);
  // Opening the editor is a sign a query is coming: start the database now, so it is up by the time it is typed.
  const active = db.data?.state === "active";
  const docs = useDocs(id, false); // only what a tab has read already
  useEffect(() => { if (docs.data?.length === 0) setSteps("shown"); }, [docs.data]);
  useEffect(() => {
    if (active && (tab === "query" || tab === "search")) void api("POST", "/databases/" + id + "/wake").catch(() => undefined);
  }, [active, tab, id]);

  if (db.isPending) return <Loading />;

  if (db.isError) return <LoadError error={db.error} />;
  const d = db.data;
  const mine = use.data?.databases?.[0];
  // What the documents tab read is exact; the service's own count is up to a minute old, or not there yet.
  const documents = docs.data?.length ?? mine?.document_count;
  const empty = active && docs.data?.length === 0; // not the service's count, which is 0 until it is measured

  return (
    <div>
      <PageHead title={<span>{d.name} <Badge state={d.state} />{d.branch && <> <BranchBadge /></>}</span>} />
      {d.branch && (
        <div className="notice">
          This is a branch of <Link to={databasePath(me.org.id, d.branch.database_id)}>{source?.name ?? d.branch.database_id.slice(0, 8) + "…"}</Link>.
          Changes here do not reach it{d.branch.shares_pages ? " until you merge" : ""}. It is deleted by itself on {fmt(d.branch.expire_time)}.
        </div>
      )}
      {!mayWrite(d) && <div className="notice">You can read this database, not change it. An owner or admin of {me.org.name} can give you more.</div>}
      <AlertNotices database={d.id} />
      <div className="card grid meta">
        <div><div className="muted">ID</div><div className="idline"><code>{d.id}</code><CopyButton text={d.id} /></div></div>
        <div title={mine?.measured_time ? "As of " + fmt(mine.measured_time) : "Read from the running database about once a minute"}>
          <div className="muted">Size</div>{mine?.size_bytes == null ? "—" : human(mine.size_bytes)}
        </div>
        <div><div className="muted">Documents</div>{documents == null ? "—" : documents > MAX_LISTED ? `${num(MAX_LISTED)}+` : num(documents)}</div>
        <div><div className="muted">mq-db version</div><code>{d.mqdb_version}</code></div>
        <div><div className="muted">Created</div>{fmt(d.create_time)}</div>
        {d.restored_from && (
          <div><div className="muted">Restored from</div><code>{d.restored_from.backup_id.slice(0, 8)}…</code> of <Link to={databasePath(me.org.id, d.restored_from.database_id)}>{d.restored_from.database_id.slice(0, 8)}…</Link></div>
        )}
      </div>
      {active && mayWrite(d) && steps === "shown" && tab === "overview" && <FirstSteps d={d} documents={docs.data?.length ?? 0} onTab={setTab} onHide={() => setSteps("hidden")} onQuery={(q) => { setTab("query"); setInjected({ text: q, n: Date.now() }); }} />}
      <div>
        <Tabs tabs={DATABASE_TABS} tab={tab} onTab={setTab} />
        {empty && (tab === "query" || tab === "search") && <Note>This database has no documents yet. <button className="link" type="button" hidden={!mayWrite(d)} onClick={() => setTab("documents")}>Add documents</button></Note>}
        {DATABASE_TABS.map(([k]) => (
          <div key={k} className="tabpanel" role="tabpanel" id={"panel-" + k} aria-labelledby={"tab-" + k} hidden={tab !== k}>
            {k === "overview" && <>{active && !empty && <MetricsCard d={d} active={tab === k} />}<OverviewPanel d={d} active={tab === k} onTag={(t) => { setFilter("#" + t); setTab("documents"); }} /></>}
            {k === "query" && <QueryPanel d={d} active={tab === k} injected={injected} />}
            {k === "search" && <SearchPanel d={d} />}
            {k === "branches" && <BranchesPanel d={d} />}
            {k === "settings" && <SettingsPanel d={d} />}
            {k === "checks" && <ChecksPanel d={d} active={tab === k} />}
            {k === "insights" && <InsightsPanel d={d} active={tab === k} onQuery={(q) => { setTab("query"); setInjected({ text: q, n: Date.now() }); }} />}
            {k === "insights" && <SearchLog d={d} active={tab === k} save={(on) => patchDatabase(d.id, { config: { search_log: on } })} />}
            {k === "documents" && <DocumentsPanel d={d} active={tab === k} filter={filter} onFilter={setFilter} />}
            {k === "connect" && <ConnectPanel d={d} />}
            {k === "backups" && <BackupsPanel d={d} restoring={restoring} onRestore={setRestoring} />}
          </div>
        ))}
      </div>
    </div>
  );
}

export function DatabasePage() {
  const { id } = useParams();
  // Keyed by id: moving to another database starts with its own state.
  return <DatabaseView key={id} id={id!} />;
}


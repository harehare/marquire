import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { Link, useParams } from "react-router";
import { api } from "../../api/client";
import { useDatabases } from "../../api/hooks";
import type { Database, Usage } from "../../api/types";
import { useMe } from "../../auth/session";
import { Badge, CopyButton, LoadError, Loading, PageHead, Tabs, useHashTab, useTitle, BranchBadge } from "../../components/ui";
import { fmt, human, num } from "../../lib/format";
import { databasePath } from "../../routes";
import { MAX_LISTED, putDocument, useDocs } from "../../api/docs";
import { useQueryClient } from "@tanstack/react-query";
import { patchDatabase } from "./actions";
import { BranchesPanel } from "./branches-panel";
import { DATABASE_TABS } from "./tabs";
import { SettingsPanel } from "./settings-panel";
import { BackupsPanel } from "./backups-panel";
import { ConnectPanel } from "./connect-panel";
import { DocumentsPanel } from "./documents-panel";
import { InsightsPanel } from "./insights-panel";
import { SearchLog } from "./search-log";
import { MetricsCard } from "./metrics-panel";
import { OverviewPanel } from "./overview-panel";
import { QueryPanel } from "./query-panel";
import { SearchPanel } from "./search-panel";
import { useFlash } from "../../components/flash";

type Tab = (typeof DATABASE_TABS)[number][0];

const SAMPLE_DOCS: [string, string][] = [
  ["guides/getting-started.md", "---\ntitle: Getting started\ntags: [guide]\n---\n\n# Getting started\n\nUpload Markdown, then query it.\n\n## Install\n\n```sh\nmake build\n```\n\nSee [the reference](../reference/api.md).\n"],
  ["reference/api.md", "---\ntitle: API\ntags: [reference]\n---\n\n# API\n\n## Query\n\n```json\n{\"query\": \"SELECT path FROM documents\"}\n```\n\n## Errors\n\n| Status | Meaning |\n|---|---|\n| 403 | quota exceeded |\n"],
  ["notes/ideas.md", "---\ntitle: Ideas\ntags: [note]\n---\n\n# Ideas\n\n- search across headings\n- count code blocks by language\n\n```js\nconsole.log(\"hello\");\n```\n"],
];
const SAMPLE_QUERIES: [string, string][] = [
  ["All documents", "SELECT path, title FROM documents ORDER BY path"],
  ["Headings", "SELECT d.path, b.depth, b.content FROM blocks b JOIN documents d ON d.id = b.document_id WHERE b.block_type = 'heading' ORDER BY d.path, b.pre LIMIT 100"],
  ["Code blocks by language", "SELECT lang, COUNT(*) AS blocks FROM blocks WHERE block_type = 'code' GROUP BY lang ORDER BY blocks DESC"],
];

// Shown on a database that has nothing in it yet: where to put documents, and what to ask.
function FirstSteps({ d, added, onAdded, onTab, onQuery }: { d: Database; added: boolean; onAdded: () => void; onTab: (t: Tab) => void; onQuery: (q: string) => void }) {
  const me = useMe();
  const qc = useQueryClient();
  const { say } = useFlash();
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const addSamples = async () => {
    setBusy(true); setError(null);
    try {
      for (const [path, content] of SAMPLE_DOCS) await putDocument(d.id, path, content);
      onAdded();
      say("ok", `Added ${SAMPLE_DOCS.length} sample documents.`);
      await qc.invalidateQueries();
    } catch (e) { setError(e instanceof Error ? e.message : String(e)); }
    setBusy(false);
  };
  return (
    <div className="card first">
      <h3>{added ? "Now try a query" : "This database is empty"}</h3>
      <ol className="steps">
        <li>
          <div>Add documents.</div>
          <div className="toolbar">
            <button className={added ? "secondary" : "primary"} type="button" disabled={busy || !me.user.email_verified} onClick={() => void addSamples()}>{added ? "Add them again" : "Add sample documents"}</button>
            <button className="secondary" type="button" onClick={() => onTab("documents")}>Upload your own</button>
          </div>
        </li>
        <li>
          <div>Pick a query, then press Run.</div>
          <div className="toolbar wrap">{SAMPLE_QUERIES.map(([label, q]) => <button key={label} className="secondary" type="button" onClick={() => onQuery(q)}>{label}</button>)}</div>
        </li>
      </ol>
      <div>{error && <div className="notice error" role="alert">{error}</div>}</div>
    </div>
  );
}

// Hidden sections keep what was typed.
function DatabaseView({ id }: { id: string }) {
  const me = useMe();
  const db = useQuery({
    queryKey: ["database", id], queryFn: () => api<Database>("GET", "/databases/" + id),
    refetchInterval: (q) => (q.state.data && (q.state.data.state === "creating" || q.state.data.state === "deleting") ? 1500 : false),
  });
  const use = useQuery({ queryKey: ["usage", id], queryFn: () => api<Usage>("GET", "/usage?database_id=" + id).catch(() => null) }); // size and count are a bonus
  const [tab, setTab] = useHashTab<Tab>(DATABASE_TABS);
  const [filter, setFilter] = useState("");
  const [injected, setInjected] = useState<{ text: string; n: number } | null>(null);
  const [restoring, setRestoring] = useState<string | null>(null);
  const [sampled, setSampled] = useState(false);
  useTitle(db.data?.name ?? "Database");
  const source = useDatabases().data?.items.find((x) => x.id === db.data?.branch?.database_id);
  // Opening the editor is a sign a query is coming: start the database now, so it is up by the time it is typed.
  const active = db.data?.state === "active";
  const docs = useDocs(id, false); // only what a tab has read already
  useEffect(() => {
    if (active && (tab === "query" || tab === "search")) void api("POST", "/databases/" + id + "/wake").catch(() => undefined);
  }, [active, tab, id]);

  if (db.isPending) return <Loading />;

  if (db.isError) return <LoadError error={db.error} />;
  const d = db.data;
  const mine = use.data?.databases?.[0];
  // What the documents tab read is exact; the service's own count is up to a minute old, or not there yet.
  const documents = docs.data?.length ?? mine?.document_count;
  const empty = active && (sampled || documents === 0);

  return (
    <div>
      <PageHead title={<span>{d.name} <Badge state={d.state} />{d.branch && <> <BranchBadge /></>}</span>} />
      {d.branch && (
        <div className="notice">
          This is a branch of <Link to={databasePath(me.org.id, d.branch.database_id)}>{source?.name ?? d.branch.database_id.slice(0, 8) + "…"}</Link>.
          Changes here do not reach it{d.branch.shares_pages ? " until you merge" : ""}. It is deleted by itself on {fmt(d.branch.expire_time)}.
        </div>
      )}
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
      {empty && tab === "overview" && <FirstSteps d={d} added={sampled} onAdded={() => setSampled(true)} onTab={setTab} onQuery={(q) => { setTab("query"); setInjected({ text: q, n: Date.now() }); }} />}
      <div>
        <Tabs tabs={DATABASE_TABS} tab={tab} onTab={setTab} />
        {DATABASE_TABS.map(([k]) => (
          <div key={k} className="tabpanel" role="tabpanel" id={"panel-" + k} aria-labelledby={"tab-" + k} hidden={tab !== k}>
            {k === "overview" && <><MetricsCard id={d.id} active={tab === k && d.state === "active"} /><OverviewPanel d={d} active={tab === k} onTag={(t) => { setFilter("#" + t); setTab("documents"); }} /></>}
            {k === "query" && <QueryPanel d={d} active={tab === k} injected={injected} />}
            {k === "search" && <SearchPanel d={d} />}
            {k === "branches" && <BranchesPanel d={d} />}
            {k === "settings" && <SettingsPanel d={d} />}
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


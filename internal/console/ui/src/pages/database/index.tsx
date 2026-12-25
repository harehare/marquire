import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { api, idempotencyKey, request } from "../../api/client";
import { useDatabases } from "../../api/hooks";
import type { Database, Usage } from "../../api/types";
import { useMe } from "../../auth/session";
import { Badge, CopyButton, LoadError, Loading, PageHead, useTitle, BranchBadge } from "../../components/ui";
import { DB_NAME_PATTERN, fmt, human } from "../../lib/format";
import { databasePath, orgPath } from "../../routes";
import { putDocument } from "../../api/docs";
import { useQueryClient } from "@tanstack/react-query";
import { BackupsPanel } from "./backups-panel";
import { ConnectPanel } from "./connect-panel";
import { DocumentsPanel } from "./documents-panel";
import { MergePanel } from "./merge-panel";
import { InsightsPanel } from "./insights-panel";
import { SearchLog } from "./search-log";
import { MetricsCard } from "./metrics-panel";
import { OverviewPanel } from "./overview-panel";
import { QueryPanel } from "./query-panel";
import { SearchPanel } from "./search-panel";
import { useFlash } from "../../components/flash";
import { useAction } from "../../lib/hooks";

const TABS = [["overview", "Overview"], ["search", "Search"], ["query", "Query"], ["insights", "Insights"], ["documents", "Documents"], ["connect", "Connect"], ["backups", "Backups"]] as const;
type Tab = (typeof TABS)[number][0];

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

// A change to a database names the version it was made against, and carries a key so it runs once.
async function patchDatabase(id: string, patch: { config: Database["config"] }) {
  const cur = await request<Database>("GET", "/databases/" + id);
  return api("PATCH", "/databases/" + id, patch, { "If-Match": cur.headers.get("ETag") ?? "", ...idempotencyKey() });
}

// Whether a copy is kept off the database's host, and how fresh it is.
function Replication({ d }: { d: Database }) {
  const run = useAction();
  const on = !!d.config?.replicated;
  return (
    <div className="card">
      <p>{on
        ? <>Replicated. {d.replicated_time ? "Copied up to " + fmt(d.replicated_time) + "." : "Not copied yet."}</>
        : "Kept on its host only. Replication keeps a copy elsewhere, to rebuild the database from if the host is lost."}</p>
      <button className="secondary" type="button" disabled={d.state !== "active"}
        onClick={() => void run(() => patchDatabase(d.id, { config: { replicated: !on } }), on ? "Replication is being turned off." : "Replication is being turned on.")}>
        {on ? "Stop replicating" : "Replicate"}
      </button>
    </div>
  );
}

// A protected database takes no direct write: it changes by merging a branch into it.
function Protection({ d }: { d: Database }) {
  const run = useAction();
  const me = useMe();
  const on = !!d.config?.protected;
  return (
    <div className="card">
      <p>{on
        ? "Protected. Documents and SQL cannot change it, and it cannot be deleted. Make a branch, change that, and merge it."
        : "Open to writes. Protecting it refuses every direct write and deletion, so it only changes by merging a branch you have looked at."}</p>
      <button className="secondary" type="button" disabled={d.state !== "active" || !me.user.email_verified}
        onClick={() => void run(() => patchDatabase(d.id, { config: { protected: !on } }), on ? "Protection is being turned off." : "Protection is being turned on.")}>
        {on ? "Unprotect" : "Protect"}
      </button>
      <ReviewRequirement d={d} />
    </div>
  );
}

// A database that requires review takes a branch only once another member approved it.
function ReviewRequirement({ d }: { d: Database }) {
  const run = useAction();
  const me = useMe();
  const on = !!d.config?.require_review;
  const set = (config: { require_review: boolean; review_by_admins?: boolean }, ok: string) => void run(() => patchDatabase(d.id, { config }), ok);
  const can = d.state === "active" && me.user.email_verified && me.role !== "member";
  return (
    <>
      <p>{on
        ? `Review required: a branch is merged here once ${d.config?.review_by_admins ? "an owner or admin" : "another member"} has approved it, and nothing writes here directly.`
        : "Branches can be merged without review. Requiring it also refuses every direct write."}</p>
      <button className="secondary" type="button" disabled={!can} onClick={() => set({ require_review: !on, review_by_admins: false }, on ? "Review is no longer required." : "Review is being required.")}>
        {on ? "Stop requiring review" : "Require review"}
      </button>
      {on && <> <button className="secondary" type="button" disabled={!can} onClick={() => set({ require_review: true, review_by_admins: !d.config?.review_by_admins }, "Who can approve is being changed.")}>
        {d.config?.review_by_admins ? "Let any member approve" : "Only admins approve"}
      </button></>}
    </>
  );
}

function SemanticSearch({ d }: { d: Database }) {
  const run = useAction();
  const me = useMe();
  const on = !!d.config?.semantic_search;
  return (
    <div className="card">
      <p>{on
        ? "Search goes by meaning as well as by word. The text of the documents is sent to the embeddings API of this service."
        : "Search goes by word. Turning on search by meaning sends the text of the documents to the embeddings API of this service, and its vectors take storage."}</p>
      <button className="secondary" type="button" disabled={d.state !== "active" || !me.user.email_verified}
        onClick={() => void run(() => patchDatabase(d.id, { config: { semantic_search: !on } }), on ? "Search by meaning is being turned off." : "Search by meaning is being turned on.")}>
        {on ? "Search by word only" : "Search by meaning"}
      </button>
    </div>
  );
}

// How long the database waits without a query before it scales to zero. 0 keeps it running,
// which the plan limits; the service says no if the plan has none.
const IDLE_CHOICES: [string, string][] = [["", "Default (5 minutes)"], ["60", "1 minute"], ["900", "15 minutes"], ["3600", "1 hour"], ["0", "Always on"]];

function Scaling({ d }: { d: Database }) {
  const run = useAction();
  const now = d.config?.idle_after_s;
  const value = now === undefined || now === 300 ? "" : String(now);
  const choices = IDLE_CHOICES.some(([v]) => v === value) ? IDLE_CHOICES : [...IDLE_CHOICES, [value, `${value} seconds`] as [string, string]];
  return (
    <div className="card">
      <p>{now === 0
        ? "Always on: the database never scales to zero, so queries never wait for it to start."
        : "A database that gets no queries for a while is stopped and costs nothing; the next query starts it, which takes a moment."}</p>
      <label className="toolbar">Scale to zero after{" "}
        <select value={value} disabled={d.state !== "active"}
          onChange={(e) => void run(() => patchDatabase(d.id, { config: { idle_after_s: Number(e.target.value === "" ? 300 : e.target.value) } }), "Scaling is being changed.")}>
          {choices.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
        </select>
      </label>
    </div>
  );
}

const TTL_CHOICES: [number, string][] = [[3600, "1 hour"], [86400, "1 day"], [7 * 86400, "7 days"], [30 * 86400, "30 days"]];

// A branch is a copy to try things on: it takes the database as it is now and is deleted by itself.
function Branch({ d }: { d: Database }) {
  const run = useAction();
  const navigate = useNavigate();
  const me = useMe();
  const [name, setName] = useState("");
  const [ttl, setTtl] = useState(7 * 86400);
  return (
    <div>
      <h2>Branch</h2>
      <div className="card">
        <p className="muted">Copy {d.name} into a new database to try changes on, as it is now. {d.name} is not touched, and the branch deletes itself when its time is up.</p>
        <form className="row" onSubmit={async (ev) => {
          ev.preventDefault();

          if (await run(() => api("POST", `/databases/${d.id}/branches`, { name, ttl_seconds: ttl }, idempotencyKey()), "Branching started. The new database appears in the list while it is copied.")) navigate(orgPath(me.org.id, "/databases"));
        }}>
          <label>Name of the branch
            <input placeholder={d.name + "-preview"} required pattern={DB_NAME_PATTERN} aria-label="branch name" autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} />
          </label>
          <label>Keep it for
            <select aria-label="branch time to live" value={ttl} onChange={(e) => setTtl(Number(e.target.value))}>
              {TTL_CHOICES.map(([s, t]) => <option key={s} value={s}>{t}</option>)}
            </select>
          </label>
          <button className="primary" type="submit" disabled={d.state !== "active" || !me.user.email_verified}>Branch</button>
        </form>
      </div>
    </div>
  );
}

// Compacting reclaims the space that deleted and changed documents leave in the store. It stops the
// database while it runs, so it asks twice.
function Compact({ d }: { d: Database }) {
  const run = useAction();
  const [sure, setSure] = useState(false);
  return (
    <div>
      <h2>Compact</h2>
      <div className="card">
        <p className="muted">After deleting a lot, the store stays as big as it was. Compacting rewrites it without the unused space and takes a new backup of the result (it counts against this database's backups).
          {" "}{d.name} is stopped while this runs and answers queries again shortly after; the next query starts it.</p>
        {!sure
          ? <button className="secondary" type="button" disabled={d.state !== "active"} onClick={() => setSure(true)}>Compact…</button>
          : <div className="row">
              <button type="button" className="primary" onClick={async () => {
                if (await run(() => api("POST", `/databases/${d.id}/compact`, undefined, idempotencyKey()), "Compacting started. The database is stopped until it is done.")) setSure(false);
              }}>Stop {d.name} and compact it</button>
              <button className="secondary" type="button" onClick={() => setSure(false)}>Cancel</button>
            </div>}
      </div>
    </div>
  );
}

// A branch made at once reads most of its pages from its source: until it is detached it cannot be
// backed up or compacted and it expires. Detaching rewrites its store (it is stopped meanwhile),
// so it asks twice.
function Detach({ d }: { d: Database }) {
  const run = useAction();
  const [sure, setSure] = useState(false);
  return (
    <div>
      <h2>Make standalone</h2>
      <div className="card">
        <p className="muted">{d.name} is a branch that reads most of its pages from its source. That is why it was made at once, and why it cannot be backed up or compacted, and why its source cannot be compacted or deleted while it lives.
          {" "}Making it standalone copies those pages into it, gives it a backup, and keeps it: it no longer expires, and counts as a database, not a branch. It is stopped while this runs.</p>
        {!sure
          ? <button className="secondary" type="button" disabled={d.state !== "active"} onClick={() => setSure(true)}>Make standalone…</button>
          : <div className="row">
              <button type="button" className="primary" onClick={async () => {
                if (await run(() => api("POST", `/databases/${d.id}/detach`, undefined, idempotencyKey()), "Started. The branch is stopped until it is done.")) setSure(false);
              }}>Stop {d.name} and make it standalone</button>
              <button className="secondary" type="button" onClick={() => setSure(false)}>Cancel</button>
            </div>}
      </div>
    </div>
  );
}

// The page of one database: a summary above five sections, one at a time. The open one is kept in
// the address (#documents), so a reload and a link stay on it. Hidden sections keep what was typed.
function DatabaseView({ id }: { id: string }) {
  const me = useMe();
  const db = useQuery({
    queryKey: ["database", id], queryFn: () => api<Database>("GET", "/databases/" + id),
    refetchInterval: (q) => (q.state.data && (q.state.data.state === "creating" || q.state.data.state === "deleting") ? 1500 : false),
  });
  const use = useQuery({ queryKey: ["usage", id], queryFn: () => api<Usage>("GET", "/usage?database_id=" + id).catch(() => null) }); // size and count are a bonus
  const hash = location.hash.slice(1);
  const [tab, setTabState] = useState<Tab>(TABS.some(([k]) => k === hash) ? (hash as Tab) : "overview");
  const [filter, setFilter] = useState("");
  const [injected, setInjected] = useState<{ text: string; n: number } | null>(null);
  const [restoring, setRestoring] = useState<string | null>(null);
  const [sampled, setSampled] = useState(false);
  useTitle(db.data?.name ?? "Database");
  const source = useDatabases().data?.items.find((x) => x.id === db.data?.branch?.database_id);
  // Opening the editor is a sign a query is coming: start the database now, so it is up by the time it is typed.
  const active = db.data?.state === "active";
  useEffect(() => {
    if (active && (tab === "query" || tab === "search")) void api("POST", "/databases/" + id + "/wake").catch(() => undefined);
  }, [active, tab, id]);

  const setTab = (t: Tab) => {
    setTabState(t);
    history.replaceState(null, "", location.pathname + location.search + (t === "overview" ? "" : "#" + t));
  };

  if (db.isPending) return <Loading />;

  if (db.isError) return <LoadError error={db.error} />;
  const d = db.data;
  const mine = use.data?.databases?.[0];
  const empty = d.state === "active" && !((mine?.document_count ?? 0) > 0) && (!mine?.queries || sampled);

  const onKeys = (e: React.KeyboardEvent) => {
    const step = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;

    if (!step) return;
    e.preventDefault();
    const i = (TABS.findIndex(([k]) => k === tab) + step + TABS.length) % TABS.length;
    setTab(TABS[i][0]);
    document.getElementById("tab-" + TABS[i][0])?.focus();
  };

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
        <div><div className="muted">Documents</div>{String(mine?.document_count ?? "—")}</div>
        <div><div className="muted">mq-db version</div><code>{d.mqdb_version}</code></div>
        <div><div className="muted">Created</div>{fmt(d.create_time)}</div>
        {d.restored_from && (
          <div><div className="muted">Restored from</div><code>{d.restored_from.backup_id.slice(0, 8)}…</code> of <Link to={databasePath(me.org.id, d.restored_from.database_id)}>{d.restored_from.database_id.slice(0, 8)}…</Link></div>
        )}
      </div>
      {empty && <FirstSteps d={d} added={sampled} onAdded={() => setSampled(true)} onTab={setTab} onQuery={(q) => { setTab("query"); setInjected({ text: q, n: Date.now() }); }} />}
      <div>
        <div className="tabs page-tabs" role="tablist" onKeyDown={onKeys}>
          {TABS.map(([k, label]) => (
            <button key={k} type="button" role="tab" id={"tab-" + k} aria-controls={"panel-" + k} aria-selected={tab === k} tabIndex={tab === k ? 0 : -1} onClick={() => setTab(k)}>{label}</button>
          ))}
        </div>
        {TABS.map(([k]) => (
          <div key={k} className="tabpanel" role="tabpanel" id={"panel-" + k} aria-labelledby={"tab-" + k} hidden={tab !== k}>
            {k === "overview" && <><MetricsCard id={d.id} active={tab === k && d.state === "active"} /><OverviewPanel d={d} active={tab === k} onTag={(t) => { setFilter("#" + t); setTab("documents"); }} /></>}
            {k === "query" && <QueryPanel d={d} injected={injected} />}
            {k === "search" && <><SearchPanel d={d} /><SemanticSearch d={d} /></>}
            {k === "insights" && <InsightsPanel d={d} active={tab === k} onQuery={(q) => { setTab("query"); setInjected({ text: q, n: Date.now() }); }} />}
            {k === "insights" && <SearchLog d={d} active={tab === k} save={(on) => patchDatabase(d.id, { config: { search_log: on } })} />}
            {k === "documents" && <DocumentsPanel d={d} active={tab === k} filter={filter} onFilter={setFilter} />}
            {k === "connect" && <ConnectPanel d={d} />}
            {k === "backups" && <><Scaling d={d} /><Replication d={d} /><Protection d={d} /><Branch d={d} />{d.branch?.shares_pages ? <><MergePanel d={d} /><Detach d={d} /></> : <Compact d={d} />}<BackupsPanel d={d} restoring={restoring} onRestore={setRestoring} /></>}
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


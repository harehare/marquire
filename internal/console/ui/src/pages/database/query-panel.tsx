import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { api } from "../../api/client";
import { runQuery, failureText, type QueryResult } from "../../api/query";
import type { Database, SavedQuery } from "../../api/types";
import { useMe } from "../../auth/session";
import { useConfirm } from "../../components/dialog";
import { ResultTable } from "../../components/result-table";
import { SqlEditor, type SqlEditorHandle } from "../../components/sql-editor";
import { CopyButton, Note } from "../../components/ui";
import { useAction } from "../../lib/hooks";
import { SQL_BUILTIN_TABLES, type Schema } from "../../lib/sql";
import { mem } from "../../lib/storage";
import { SaveQueryDialog } from "./save-query";
import { SavedQueries, useSavedQueries } from "./saved-queries";
import { SchemaList } from "./schema-list";

const HISTORY_MAX = 20;
const CHANGES_TABLES = /\b(create|drop|alter)\b/i;

type Out = { kind: "running" } | { kind: "done"; result: QueryResult } | { kind: "unreachable"; message: string };

// The SQL editor and its results. History stays in this browser; saved queries are the service's.
export function QueryPanel({ d, active, injected }: { d: Database; active: boolean; injected: { text: string; n: number } | null }) {
  const me = useMe();
  const qc = useQueryClient();
  const ask = useConfirm();
  const act = useAction();
  const navigate = useNavigate();
  const wanted = useSearchParams()[0].get("saved");
  const off = d.state !== "active" || !me.user.email_verified;
  const hk = `marquire.history.${d.id}`;
  const editor = useRef<SqlEditorHandle>(null);
  const result = useRef<HTMLDivElement>(null);
  const [text, setText] = useState("");
  const [out, setOut] = useState<Out | null>(null);
  const [history, setHistory] = useState<{ text: string }[]>(() => mem.get(hk));
  const [tables, setTables] = useState<Schema>(SQL_BUILTIN_TABLES); // what completion offers
  const [running, setRunning] = useState(false);
  const [openId, setOpenId] = useState<string | null>(null);
  const [dialog, setDialog] = useState<"new" | "change" | null>(null);
  const saved = useSavedQueries(d.id, active);
  const open = saved.data?.find((q) => q.id === openId);

  const load = (q: string, from: string | null = null) => { setText(q); setOpenId(from); editor.current?.focus(); };
  const address = (id: string | null) => void navigate({ search: id ? "?saved=" + id : "", hash: "query" }, { replace: true });
  const openSaved = (q: SavedQuery) => { load(q.query, q.id); address(q.id); };
  const loadText = (q: string) => { load(q); address(null); };

  // A query handed over from elsewhere (the first steps on an empty database).
  useEffect(() => { if (injected) load(injected.text); }, [injected]);

  // A link to a saved query opens it. It is for the person to run.
  const linked = saved.data?.find((q) => q.id === wanted);
  useEffect(() => { if (linked && linked.id !== openId) load(linked.query, linked.id); }, [linked?.id]);

  const run = async () => {
    const q = editor.current?.selection() || text.trim(); // run only the selection, if there is one

    if (!q || off || running) return;
    const next = [{ text: q }, ...history.filter((e) => e.text !== q)].slice(0, HISTORY_MAX);
    mem.set(hk, next); setHistory(next);
    setRunning(true); setOut({ kind: "running" });
    try {
      const result = await runQuery(d.id, q);
      setOut({ kind: "done", result });

      if (result.ok && CHANGES_TABLES.test(q)) void qc.invalidateQueries({ queryKey: ["sql", d.id, "tables"] });
    } catch (e) { setOut({ kind: "unreachable", message: e instanceof Error ? e.message : String(e) }); }
    setRunning(false);
  };

  // On a narrow screen the result is below the lists, out of sight.
  useEffect(() => { if (out && out.kind !== "running") result.current?.scrollIntoView?.({ block: "nearest" }); }, [out]);

  const path = `/databases/${d.id}/queries/${openId}`;
  const remove = async (q: SavedQuery) => {
    const shared = q.visibility === "organization";

    if (!(await ask(`Delete ${q.name}?`, shared ? "It is gone for everyone in the organization." : "It is only yours, so nobody else loses it.", "Delete query"))) return;

    if (await act(() => api("DELETE", path), `Deleted ${q.name}.`)) { setOpenId(null); address(null); }
  };

  return (
    <div>
      {wanted && saved.data && !linked && <Note>The saved query this link leads to is not here: it was deleted, or it is not shared with you.</Note>}
      <div className="card query">
        <div>
          {off && <div className="muted gap-bottom">Queries are available when the database is active.</div>}
          {open && (
            <div className="saved-head">
              <div className="grow">
                <strong>{open.name}</strong>
                <span className="muted">{open.mine ? (open.visibility === "organization" ? `Shared with ${me.org.name}` : "Only you can see it") : `Shared by ${open.author ?? "a former member"}`}{text !== open.query && " · edited"}</span>
              </div>
              {open.visibility === "organization" && <CopyButton label="Copy link" text={() => `${location.origin}${location.pathname}?saved=${open.id}#query`} />}
              {open.mine && <button className="secondary small" type="button" disabled={off} onClick={() => setDialog("change")}>Name and sharing…</button>}
              {(open.mine || me.role !== "member") && <button className="danger small" type="button" disabled={off} onClick={() => void remove(open)}>Delete</button>}
            </div>
          )}
          <SqlEditor ref={editor} value={text} onChange={setText} tables={tables} onRun={() => void run()} />
          <div className="toolbar gap-top">
            <button className="primary" type="button" disabled={off || running || !text.trim()} onClick={() => void run()}>Run</button>
            <span className="muted grow" title="⌘/Ctrl+Enter runs the selected text, or the whole query. Ctrl+Space opens suggestions; Tab or Enter accepts one.">⌘/Ctrl+Enter</span>
            {open?.mine && <button className="secondary" type="button" disabled={off || !text.trim() || text === open.query} onClick={() => void act(() => api("PATCH", path, { query: text }), `Saved ${open.name}.`)}>Save changes</button>}
            <button className="secondary" type="button" disabled={off || !text.trim()} onClick={() => setDialog("new")}>{open ? "Save as new…" : "Save…"}</button>
          </div>
        </div>
        <div className="side">
          <SchemaList id={d.id} active={active && !off} onInsert={(t) => editor.current?.insert(t)} onColumns={(s) => setTables((x) => ({ ...x, ...s }))} />
          <SavedQueries id={d.id} active={active} off={off} current={openId ?? undefined} onOpen={openSaved} onLoad={loadText} />
          {history.length > 0 && (
            <div>
              <div className="side-top"><h2 className="sub">History</h2><button className="link" type="button" onClick={() => { mem.set(hk, []); setHistory([]); }}>Clear</button></div>
              <ul className="plain">{history.map((e) => <li key={e.text}><button className="link item" type="button" title={e.text} onClick={() => loadText(e.text)}>{e.text.replace(/\s+/g, " ").slice(0, 60)}</button></li>)}</ul>
            </div>
          )}
        </div>
      </div>
      <div className="card result" ref={result} hidden={!out}>
        {out?.kind === "running" && <div className="muted">Running…</div>}
        {out?.kind === "unreachable" && <div className="notice error" role="alert">Could not reach the service: {out.message}</div>}
        {out?.kind === "done" && <Done r={out.result} name={open?.name.replace(/[^\p{L}\p{N}_-]+/gu, "-") || d.name} />}
      </div>
      {dialog && <SaveQueryDialog id={d.id} text={text} saved={dialog === "change" ? open : undefined} onClose={() => setDialog(null)} onSaved={(q) => { setOpenId(q.id); address(q.id); }} />}
    </div>
  );
}

function Done({ r, name }: { r: QueryResult; name: string }) {
  const status = `${r.status} · ${r.ms} ms` + (r.cold ? " · cold start (the database was asleep and woke for this query)" : "");

  if (r.ok) return <ResultTable data={r.data} name={name} status={status} />;
  return (
    <>
      <div className="muted">{status}</div>
      <div className="notice error gap-top" role="alert">{failureText(r)}</div>
    </>
  );
}

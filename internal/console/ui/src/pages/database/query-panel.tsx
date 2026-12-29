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
import { mayWrite } from "../../lib/roles";
import { errorOffset, SQL_BUILTIN_TABLES, type Schema } from "../../lib/sql";
import { ago, millis } from "../../lib/format";
import { mem } from "../../lib/storage";
import { SaveQueryDialog } from "./save-query";
import { SavedQueries, useSavedQueries } from "./saved-queries";
import { SchemaList } from "./schema-list";

const HISTORY_MAX = 20;
const CHANGES_TABLES = /\b(create|drop|alter)\b/i;

interface Ran { text: string; at?: number; ok?: boolean; from?: string } // from: the saved query it is, if someone else's
type Out = { kind: "done"; result: QueryResult; guarded: boolean } | { kind: "unreachable"; message: string } | { kind: "cancelled" };

// The SQL editor and its results. History stays in this browser; saved queries are the service's.
export function QueryPanel({ d, active, injected }: { d: Database; active: boolean; injected: { text: string; n: number } | null }) {
  const me = useMe();
  const qc = useQueryClient();
  const ask = useConfirm();
  const act = useAction();
  const navigate = useNavigate();
  const wanted = useSearchParams()[0].get("saved");
  const off = d.state !== "active" || !me.user.email_verified;
  const fixed = off || !mayWrite(d); // saving a query is a write
  const hk = `marquire.history.${d.id}`;
  const editor = useRef<SqlEditorHandle>(null);
  const top = useRef<HTMLDivElement>(null);
  const abort = useRef<AbortController | null>(null);
  const dk = `marquire.draft.${d.id}`;
  const [draft] = useState(() => mem.get<{ text: string; id: string | null }>(dk)[0]); // what was being written before a reload
  const [text, setText] = useState(draft?.text ?? "");
  const latest = useRef(text);
  latest.current = text;
  const [out, setOut] = useState<Out | null>(null);
  const [history, setHistory] = useState<Ran[]>(() => mem.get(hk));
  const [tables, setTables] = useState<Schema>(SQL_BUILTIN_TABLES); // what completion offers
  const [running, setRunning] = useState(false);
  const [openId, setOpenId] = useState<string | null>(draft?.id ?? null);
  const [dialog, setDialog] = useState<"new" | "change" | null>(null);
  const saved = useSavedQueries(d.id, active);
  const open = saved.data?.find((q) => q.id === openId);
  // Someone else's text runs with this person's rights, so it only reads until they say otherwise.
  // One that is not known to be theirs (still loading, or gone) counts as someone else's.
  const foreign = openId !== null && !open?.mine;
  const [writes, setWrites] = useState(false);
  const guarded = foreign && !writes;

  const load = (q: string, from: string | null = null) => { setText(q); setOpenId(from); setWrites(false); editor.current?.focus(); };
  const address = (id: string | null) => void navigate({ search: id ? "?saved=" + id : "", hash: "query" }, { replace: true });
  const openSaved = (q: SavedQuery) => { load(q.query, q.id); address(q.id); };
  const loadText = (q: string, from?: string) => { load(q, from); address(null); };

  useEffect(() => { mem.set(dk, text ? [{ text, id: openId }] : []); }, [dk, text, openId]);

  // A query handed over from elsewhere (the first steps on an empty database).
  useEffect(() => { if (injected) load(injected.text); }, [injected]);

  // A link to a saved query opens it. It is for the person to run.
  const linked = saved.data?.find((q) => q.id === wanted);
  useEffect(() => { if (linked && linked.id !== openId) load(linked.query, linked.id); }, [linked?.id]);

  const run = async () => {
    const picked = editor.current?.selection();
    const q = picked?.text || text.trim(); // run only the selection, if there is one
    const from = picked?.text ? picked.start : text.indexOf(q);

    if (!q || off || running) return;
    const entry: Ran = { text: q, at: Date.now(), ...(foreign ? { from: openId } : {}) };
    const next = [entry, ...history.filter((e) => e.text !== q)].slice(0, HISTORY_MAX);
    const keep = (list: Ran[]) => { mem.set(hk, list); setHistory(list); };
    keep(next);
    const control = new AbortController();
    abort.current = control;
    setRunning(true); // the last result stays on screen until this one arrives, so nothing moves
    reveal();

    try {
      const result = await runQuery(d.id, q, control.signal, guarded);
      setOut({ kind: "done", result, guarded });
      keep(next.map((e) => (e === entry ? { ...e, ok: result.ok } : e)));
      const at = result.ok ? null : errorOffset(failureText(result), q);

      // Only while the text is still the one that ran: it must not move someone who is typing.
      if (at !== null && latest.current === text) editor.current?.caret(from + at);

      if (result.ok && CHANGES_TABLES.test(q)) void qc.invalidateQueries({ queryKey: ["sql", d.id, "tables"] });
    } catch (e) { setOut(control.signal.aborted ? { kind: "cancelled" } : { kind: "unreachable", message: e instanceof Error ? e.message : String(e) }); }
    setRunning(false);
  };

  // With the editor low on the screen there is no room for the result: bring the editor to the
  // top, under the header. Once there, running again does not move the page.
  const reveal = () => {
    const box = top.current?.getBoundingClientRect();

    if (box && box.top > window.innerHeight * 0.3) top.current?.scrollIntoView?.({ block: "start" });
  };

  const path = `/databases/${d.id}/queries/${openId}`;
  const remove = async (q: SavedQuery) => {
    const shared = q.visibility === "organization";

    if (!(await ask(`Delete ${q.name}?`, shared ? "It is gone for everyone in the organization." : "It is only yours, so nobody else loses it.", "Delete query"))) return;

    if (await act(() => api("DELETE", path), `Deleted ${q.name}.`)) { setOpenId(null); address(null); }
  };

  return (
    <div>
      {wanted && saved.data && !linked && <Note>The saved query this link leads to is not here: it was deleted, or it is not shared with you.</Note>}
      <div className="query-grid" ref={top}>
        <div className="query-main">
        <div className="card query">
          {off && <div className="muted gap-bottom">Queries are available when the database is active.</div>}
          {open && (
            <div className="saved-head">
              <div className="grow">
                <strong>{open.name}</strong>
                <span className="muted">{open.mine ? (open.visibility === "organization" ? `Shared with ${me.org.name}` : "Only you can see it") : `Shared by ${open.author ?? "a former member"}`}{text !== open.query && " · edited"}</span>
              </div>
              {open.visibility === "organization" && <CopyButton label="Copy link" text={() => `${location.origin}${location.pathname}?saved=${open.id}#query`} />}
              {open.mine && <button className="secondary small" type="button" disabled={fixed} onClick={() => setDialog("change")}>Name and sharing…</button>}
              {(open.mine || me.role !== "member") && <button className="danger small" type="button" disabled={fixed} onClick={() => void remove(open)}>Delete</button>}
            </div>
          )}
          <SqlEditor ref={editor} value={text} onChange={setText} tables={tables} onRun={() => void run()} />
          {foreign && <label className="check gap-top"><input type="checkbox" checked={writes} onChange={(e) => setWrites(e.target.checked)} />Let this query change data<span className="muted">It is someone else's, so it only reads unless you allow more.</span></label>}
          <div className="toolbar gap-top">
            <button className="primary" type="button" disabled={off || running || !text.trim()} onClick={() => void run()}>{running ? "Running…" : "Run"}</button>
            {running && <button className="secondary" type="button" onClick={() => abort.current?.abort()}>Cancel</button>}
            <span className="muted grow" title="⌘/Ctrl+Enter runs the selected text, or the whole query. Ctrl+Space opens suggestions; Tab or Enter accepts one.">⌘/Ctrl+Enter</span>
            {open?.mine && <button className="secondary" type="button" disabled={fixed || !text.trim() || text === open.query} onClick={() => void act(() => api("PATCH", path, { query: text }), `Saved ${open.name}.`)}>Save changes</button>}
            <button className="secondary" type="button" disabled={fixed || !text.trim()} onClick={() => setDialog("new")}>{open ? "Save as new…" : "Save…"}</button>
          </div>
        </div>
        <div className={"card result" + (running ? " busy" : "")} aria-busy={running}>
          {!out && <div className="muted">{running ? "Running…" : "Results appear here."}</div>}
          {out?.kind === "cancelled" && <div className="notice">Stopped waiting for the answer. A statement that changes data may still have run.</div>}
          {out?.kind === "unreachable" && <div className="notice error" role="alert">Could not reach the service: {out.message}</div>}
          {out?.kind === "done" && <Done r={out.result} guarded={out.guarded} name={open?.name.replace(/[^\p{L}\p{N}_-]+/gu, "-") || d.name} />}
        </div>
        </div>
        <div className="card side">
          <SchemaList id={d.id} active={active && !off} onInsert={(t) => editor.current?.insert(t)} onColumns={(s) => setTables((x) => ({ ...x, ...s }))} />
          <SavedQueries id={d.id} active={active} off={fixed} current={openId ?? undefined} onOpen={openSaved} onLoad={loadText} />
          {history.length > 0 && (
            <div>
              <div className="side-top"><h2 className="sub">History</h2><button className="link" type="button" onClick={() => { mem.set(hk, []); setHistory([]); }}>Clear</button></div>
              <ul className="plain">{history.map((e) => (
                <li key={e.text} className="ran">
                  <button className="link item" type="button" title={e.text} onClick={() => loadText(e.text, e.from)}>{e.text.replace(/\s+/g, " ").slice(0, 60)}</button>
                  {e.at && <span className="muted when">{ago(new Date(e.at).toISOString())}{e.ok === false && <span className="failed"> · failed</span>}</span>}
                </li>
              ))}</ul>
            </div>
          )}
        </div>
      </div>
      {dialog && <SaveQueryDialog id={d.id} text={text} saved={dialog === "change" ? open : undefined} onClose={() => setDialog(null)} onSaved={(q) => { setOpenId(q.id); address(q.id); }} />}
    </div>
  );
}

function Done({ r, name, guarded }: { r: QueryResult; name: string; guarded: boolean }) {
  const status = `${r.status} · ${r.ms} ms` + (r.dbMs === undefined ? "" : ` (database ${millis(r.dbMs)})`) + (r.cold ? " · cold start (the database was asleep and woke for this query)" : "");

  if (r.ok) return <ResultTable data={r.data} name={name} status={status} />;
  return (
    <>
      <div className="muted">{status}</div>
      <div className="notice error gap-top" role="alert">{failureText(r)}</div>
      {guarded && r.status === 403 && <div className="muted gap-top">It ran as read-only. If you trust it, tick “Let this query change data” and run it again.</div>}
    </>
  );
}

import { useEffect, useRef, useState } from "react";
import { runQuery, failureText, selectRows, type QueryResult } from "../../api/query";
import type { Database } from "../../api/types";
import { useMe } from "../../auth/session";
import { ResultTable } from "../../components/result-table";
import { SqlEditor, type SqlEditorHandle } from "../../components/sql-editor";
import { SQL_BUILTIN_TABLES, type Schema } from "../../lib/sql";
import { mem } from "../../lib/storage";

const HISTORY_MAX = 20, SAVED_MAX = 50;

interface Entry { name?: string; text: string }
type Out = { kind: "running" } | { kind: "done"; result: QueryResult } | { kind: "unreachable"; message: string };
type SchemaView = { kind: "none" } | { kind: "loading" } | { kind: "error"; message: string } | { kind: "loaded"; tables: string[]; cols: [string, string][][] };

function SideList({ title, items, onLoad, onRemove }: { title: string; items: Entry[]; onLoad: (e: Entry) => void; onRemove?: (i: number) => void }) {
  if (!items.length) return null;
  return (
    <div>
      <h3>{title}</h3>
      <ul className="plain">
        {items.map((e, i) => (
          <li key={i}>
            <button className="link item" type="button" title={e.text} onClick={() => onLoad(e)}>{e.name || e.text.replace(/\s+/g, " ").slice(0, 60)}</button>
            {onRemove && <button className="link x" type="button" aria-label="remove" onClick={() => onRemove(i)}>×</button>}
          </li>
        ))}
      </ul>
    </div>
  );
}

// The SQL editor and its results. History and saved queries stay in this browser.
export function QueryPanel({ d, injected }: { d: Database; injected: { text: string; n: number } | null }) {
  const me = useMe();
  const off = d.state !== "active" || !me.user.email_verified;
  const hk = `marquire.history.${d.id}`, sk = `marquire.saved.${d.id}`;
  const editor = useRef<SqlEditorHandle>(null);
  const [text, setText] = useState("");
  const [out, setOut] = useState<Out | null>(null);
  const [saveName, setSaveName] = useState("");
  const [history, setHistory] = useState<Entry[]>(() => mem.get<Entry>(hk));
  const [saved, setSaved] = useState<Entry[]>(() => mem.get<Entry>(sk));
  const [schema, setSchema] = useState<SchemaView>({ kind: "none" });
  const [running, setRunning] = useState(false);
  const tables: Schema = schema.kind === "loaded"
    ? Object.fromEntries(schema.tables.map((t, i) => [t.toLowerCase(), schema.cols[i]])) // what completion offers
    : SQL_BUILTIN_TABLES;

  // A query handed over from elsewhere (the first steps on an empty database).
  useEffect(() => {
    if (!injected) return;
    setText(injected.text);
    editor.current?.focus();
  }, [injected]);

  const load = (e: Entry) => { setText(e.text); editor.current?.focus(); };

  const showSchema = async () => {
    setSchema({ kind: "loading" });
    try {
      const names = (await selectRows(d.id, "SHOW TABLES")).map((r) => String(r[0]));
      const cols = await Promise.all(names.map(async (t) => (await selectRows(d.id, "DESCRIBE " + t)).map((c): [string, string] => [String(c[0]), String(c[1])])));
      setSchema({ kind: "loaded", tables: names, cols });
    } catch (e) { setSchema({ kind: "error", message: e instanceof Error ? e.message : String(e) }); }
  };

  const run = async () => {
    const q = editor.current?.selection() || text.trim(); // run only the selection, if there is one

    if (!q || off || running) return;
    const next = [{ text: q }, ...history.filter((e) => e.text !== q)].slice(0, HISTORY_MAX);
    mem.set(hk, next); setHistory(next);
    setRunning(true); setOut({ kind: "running" });
    try { setOut({ kind: "done", result: await runQuery(d.id, q) }); }
    catch (e) { setOut({ kind: "unreachable", message: e instanceof Error ? e.message : String(e) }); }
    setRunning(false);
  };

  const save = () => {
    const q = text.trim(), name = saveName.trim();

    if (!q || !name) return;
    const next = [{ name, text: q }, ...saved.filter((e) => e.name !== name)].slice(0, SAVED_MAX);
    mem.set(sk, next); setSaved(next); setSaveName("");
  };

  return (
    <div>
      <div className="card query">
        <div>
          {off && <div className="muted gap-bottom">Queries are available when the database is active.</div>}
          <div className="toolbar">
            <button className="primary" type="button" disabled={off || running || !text.trim()} onClick={() => void run()}>Run</button>
            <span className="muted grow" title="⌘/Ctrl+Enter runs the selected text, or the whole query. Ctrl+Space opens suggestions; Tab or Enter accepts one.">⌘/Ctrl+Enter</span>
            <input placeholder="Save as…" aria-label="name for the saved query" autoComplete="off" maxLength={60} value={saveName} onChange={(e) => setSaveName(e.target.value)}
              onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); save(); } }} />
            <button className="secondary" type="button" disabled={!text.trim() || !saveName.trim()} onClick={save}>Save</button>
          </div>
          <SqlEditor ref={editor} value={text} onChange={setText} tables={tables} onRun={() => void run()} />
        </div>
        <div className="side">
          <div>
            <h3>Schema</h3>
            <div>
              {schema.kind === "loading" && <div className="muted">Loading…</div>}
              {schema.kind === "error" && <div className="muted">Could not load the schema: {schema.message}</div>}
              {schema.kind === "loaded" && schema.tables.map((t, i) => (
                <details key={t}>
                  <summary>
                    <button className="link item" type="button" onClick={(ev) => { ev.preventDefault(); editor.current?.insert(t); }}>{t}</button>
                  </summary>
                  <ul className="plain cols">{schema.cols[i].map((c) => <li key={c[0]} className="mono">{c[0]} <span className="muted">{c[1]}</span></li>)}</ul>
                </details>
              ))}
            </div>
            <button className="secondary" type="button" disabled={off} onClick={() => void showSchema()}>{schema.kind === "loaded" ? "Reload" : "Load tables"}</button>
          </div>
          <SideList title="Saved" items={saved} onLoad={load} onRemove={(i) => { const l = saved.filter((_, j) => j !== i); mem.set(sk, l); setSaved(l); }} />
          <SideList title="History" items={history} onLoad={load} />
        </div>
      </div>
      <div className="card result" hidden={!out}>
        {out?.kind === "running" && <div className="muted">Running…</div>}
        {out?.kind === "unreachable" && <div className="notice error" role="alert">Could not reach the service: {out.message}</div>}
        {out?.kind === "done" && <Done r={out.result} name={d.name} />}
      </div>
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

import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api, describeError } from "../../api/client";
import type { List, SavedQuery } from "../../api/types";
import { cx, Note } from "../../components/ui";
import { useAction } from "../../lib/hooks";
import { mem } from "../../lib/storage";

export const useSavedQueries = (id: string, active: boolean) =>
  useQuery({ queryKey: ["saved", id], queryFn: async () => (await api<List<SavedQuery>>("GET", `/databases/${id}/queries`)).items, enabled: active });

interface Local { name?: string; text: string }

// Before the service kept them, saved queries lived in the browser. They go up only when asked to.
function LocalQueries({ id, off, onLoad }: { id: string; off: boolean; onLoad: (text: string) => void }) {
  const key = `marquire.saved.${id}`;
  const [items, setItems] = useState(() => mem.get<Local>(key));
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const run = useAction();

  const move = async () => {
    setBusy(true); setError(null);
    const left: Local[] = [];
    let why: string | null = null;

    for (const e of items) {
      try { await api("POST", `/databases/${id}/queries`, { name: e.name || e.text.slice(0, 60), query: e.text }); }
      catch (x) { left.push(e); why ??= `${e.name ?? "A query"} was not moved: ${describeError(x)}`; }
    }
    mem.set(key, left); setItems(left); setError(why); setBusy(false);
    await run(async () => undefined); // reads the list again
  };

  if (!items.length) return null;
  return (
    <div>
      <h2 className="sub">Saved in this browser</h2>
      <ul className="plain">{items.map((e, i) => <li key={i}><button className="link item" type="button" title={e.text} onClick={() => onLoad(e.text)}>{e.name || e.text.slice(0, 60)}</button></li>)}</ul>
      {error && <Note kind="error">{error}</Note>}
      <button className="secondary small" type="button" disabled={off || busy} onClick={() => void move()}>Move to my account</button>
    </div>
  );
}

export function SavedQueries({ id, active, off, current, onOpen, onLoad }: { id: string; active: boolean; off: boolean; current?: string; onOpen: (q: SavedQuery) => void; onLoad: (text: string) => void }) {
  const saved = useSavedQueries(id, active);
  const group = (title: string, items: SavedQuery[] = []) => items.length > 0 && (
    <div>
      <h2 className="sub">{title}</h2>
      <ul className="plain">
        {items.map((q) => (
          <li key={q.id}>
            <button className={cx("link item", q.id === current && "on")} type="button" aria-current={q.id === current ? "true" : undefined} title={(q.mine ? "" : `By ${q.author ?? "a former member"}\n`) + q.query} onClick={() => onOpen(q)}>{q.name}</button>
            {q.mine && q.visibility === "organization" && <span className="muted side-note">shared</span>}
          </li>
        ))}
      </ul>
    </div>
  );
  return (
    <>
      {saved.isError && <div><h2 className="sub">Saved</h2><div className="muted">Could not load the saved queries: {saved.error.message}</div></div>}
      {group("My queries", saved.data?.filter((q) => q.mine))}
      {group("Shared with me", saved.data?.filter((q) => !q.mine))}
      <LocalQueries id={id} off={off} onLoad={onLoad} />
    </>
  );
}

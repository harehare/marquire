import { useQuery } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { findBlocks, MAX_HITS } from "../../api/docs";
import type { Database } from "../../api/types";
import { useMe } from "../../auth/session";
import { Note } from "../../components/ui";
import { snippet } from "../../lib/search";
import { PreviewDialog } from "./preview";

// Full-text search of what the documents say, as `mq-db find` does it. It runs on Enter, not as
// one types: each search counts as a query.
export function SearchPanel({ d }: { d: Database }) {
  const me = useMe();
  const off = d.state !== "active" || !me.user.email_verified;
  const [typed, setTyped] = useState("");
  const [query, setQuery] = useState("");
  const [previewing, setPreviewing] = useState<string | null>(null);
  const hits = useQuery({ queryKey: ["sql", d.id, "find", query], queryFn: () => findBlocks(d.id, query), enabled: !off && !!query, staleTime: Infinity });

  const search = (e: FormEvent) => {
    e.preventDefault();
    const q = typed.trim();

    if (q === query && q) void hits.refetch();
    else setQuery(q);
  };

  return (
    <div className="card">
      <form className="toolbar" onSubmit={search}>
        <span className="grow">
          <input type="search" placeholder="Words to find in the documents" aria-label="search documents" autoComplete="off" value={typed} onChange={(e) => setTyped(e.target.value)} />
        </span>
        <button className="primary" type="submit" disabled={off || !typed.trim()}>Search</button>
      </form>
      <div className="gap-top">
        {off && <div className="muted">Search is available when the database is active.</div>}
        {!off && hits.isFetching && <div className="muted" role="status">Searching…</div>}
        {hits.isError && <Note kind="error">{hits.error.message}</Note>}
        {!off && query && hits.data && !hits.isFetching && (
          hits.data.length ? (
            <>
              <p className="muted">{hits.data.length === MAX_HITS ? `The ${MAX_HITS} best matches` : `${hits.data.length} ${hits.data.length === 1 ? "match" : "matches"}`}, best first.</p>
              <ul className="plain hits">
                {hits.data.map((h, i) => (
                  <li key={i}>
                    <button className="link" type="button" onClick={() => setPreviewing(h.path)}>{h.path}</button> <span className="badge chip">{h.type}</span>
                    <div>{snippet(h.content, query).map((s, j) => s.hit ? <mark key={j}>{s.text}</mark> : <span key={j}>{s.text}</span>)}</div>
                  </li>
                ))}
              </ul>
            </>
          ) : <div className="empty">Nothing matches.</div>
        )}
      </div>
      {previewing && <PreviewDialog id={d.id} path={previewing} onClose={() => setPreviewing(null)} />}
    </div>
  );
}

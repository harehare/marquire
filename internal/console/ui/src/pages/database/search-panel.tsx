import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { useLocation, useSearchParams } from "react-router";
import { findBlocks, MAX_HITS, type Hit } from "../../api/docs";
import type { Database } from "../../api/types";
import { useMe } from "../../auth/session";
import { CopyButton, Note } from "../../components/ui";
import { stamp } from "../../lib/format";
import { highlightMarkdown, hitsMarkdown, snippet } from "../../lib/search";
import { download } from "../../lib/table";
import { PreviewDialog } from "./preview";

// The matches as Markdown, to read, copy or keep.
function HitsMarkdown({ hits, name, query }: { hits: Hit[]; name: string; query: string }) {
  const text = hitsMarkdown(hits);
  return (
    <>
      <div className="toolbar">
        <CopyButton text={text} />
        <button className="secondary small" type="button" onClick={() => download(`${name}-search-${stamp()}.md`, "text/markdown;charset=utf-8", text)}>Download .md</button>
      </div>
      <pre className="mono cellfull" tabIndex={0} aria-label="Search results as Markdown">
        {highlightMarkdown(text, query).map((s, i) => {
          const piece = s.hit ? <mark>{s.text}</mark> : s.text;
          return <span key={i} className={s.kind === "text" ? undefined : "md-" + s.kind}>{piece}</span>;
        })}
      </pre>
    </>
  );
}

// Full-text search of what the documents say, as `mq-db find` does it. It runs on Enter, not as
// one types: each search counts as a query.
export function SearchPanel({ d }: { d: Database }) {
  const me = useMe();
  const off = d.state !== "active" || !me.user.email_verified;
  // From the search of every database, which asks for it to be run; a link only fills it in.
  const asked = useSearchParams()[0].get("q")?.trim() ?? "";
  const { state } = useLocation() as { state: { run?: boolean } | null };
  const [typed, setTyped] = useState(asked);
  const [query, setQuery] = useState(state?.run ? asked : "");
  const [markdown, setMarkdown] = useState(false);
  const [previewing, setPreviewing] = useState<Hit | null>(null);
  const hits = useQuery({ queryKey: ["sql", d.id, "find", query], queryFn: async () => ({ words: query, items: await findBlocks(d.id, query) }), enabled: !off && !!query, staleTime: Infinity,
    placeholderData: keepPreviousData }); // the last matches stay until the next ones arrive, so the page does not jump

  const found = hits.data;

  const search = (e: FormEvent) => {
    e.preventDefault();
    const q = typed.trim();

    if (q === query && q) void hits.refetch();
    else setQuery(q);
  };

  return (
    <div className={"card" + (query ? " search-results" : "")}>
      <form className="toolbar" onSubmit={search}>
        <span className="grow">
          <input type="search" placeholder="Words to find in the documents" aria-label="search documents" autoComplete="off" value={typed} onChange={(e) => setTyped(e.target.value)} />
        </span>
        <button className="primary" type="submit" disabled={off || !typed.trim()}>Search</button>
      </form>
      <div className="gap-top">
        {off && <div className="muted">Search is available when the database is active.</div>}
        {!off && hits.isFetching && !hits.data && <div className="muted" role="status">Searching…</div>}
        {hits.isError && <Note kind="error">{hits.error.message}</Note>}
        {!off && query && found && (
          <div className={hits.isFetching ? "busy" : undefined} aria-busy={hits.isFetching}>
            {found.items.length ? (
              <>
                <div className="toolbar">
                  <span className="muted grow">{hits.isFetching ? "Searching…" : <>{found.items.length === MAX_HITS ? `The ${MAX_HITS} best matches` : `${found.items.length} ${found.items.length === 1 ? "match" : "matches"}`}, best first.</>}</span>
                  <label className="check"><input type="checkbox" checked={markdown} onChange={(e) => setMarkdown(e.target.checked)} />Markdown</label>
                </div>
                {markdown ? <HitsMarkdown hits={found.items} name={d.name} query={found.words} /> : (
                  <ul className="plain hits">
                    {found.items.map((h, i) => (
                      <li key={i}>
                        <div className="hit-where"><button className="link" type="button" onClick={() => setPreviewing(h)}>{h.path}</button>{h.section && <span className="muted">{h.section}</span>}<span className="badge chip">{h.block_type}</span></div>
                        <div>{snippet(h.content, found.words).map((s, j) => s.hit ? <mark key={j}>{s.text}</mark> : <span key={j}>{s.text}</span>)}</div>
                      </li>
                    ))}
                  </ul>
                )}
              </>
            ) : <div className="empty">{hits.isFetching ? "Searching…" : "Nothing matches."}</div>}
          </div>
        )}
      </div>
      {previewing && <PreviewDialog id={d.id} path={previewing.path} at={{ pre: previewing.pre }} onClose={() => setPreviewing(null)} />}
    </div>
  );
}

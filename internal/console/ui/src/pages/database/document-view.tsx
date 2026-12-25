import { useQuery } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, type ReactNode } from "react";
import { backlinks, documentBlocks, MAX_LISTED, useDocs } from "../../api/docs";
import { Markdown } from "../../components/markdown";
import { Note } from "../../components/ui";

// A place in a document: a block a search found, or a heading a link names.
export interface Place { pre?: number; anchor?: string }

const MIN_OUTLINE = 3;

export function DocumentView({ id, path, at, onOpen, onTag, actions }: {
  id: string; path: string; at?: Place; onOpen: (path: string, at?: Place) => void; onTag?: (tag: string) => void; actions?: ReactNode;
}) {
  const body = useRef<HTMLDivElement>(null);
  const blocks = useQuery({ queryKey: ["sql", id, "document", path], queryFn: () => documentBlocks(id, path), staleTime: Infinity, gcTime: 0 });
  const from = useQuery({ queryKey: ["sql", id, "backlinks", path], queryFn: () => backlinks(id, path), staleTime: Infinity, gcTime: 0 }).data ?? [];
  const docs = useDocs(id, false).data; // if a tab has read it
  const known = useMemo(() => (docs && docs.length <= MAX_LISTED ? new Set(docs.map((d) => d.path)) : null), [docs]);
  const doc = docs?.find((d) => d.path === path);
  const headings = blocks.data?.filter((b) => b.type === "heading") ?? [];

  const show = (p: Place) => {
    const el = [...(body.current?.querySelectorAll<HTMLElement>("[data-pre]") ?? [])]
      .find((x) => (p.pre != null ? x.dataset.pre === String(p.pre) : x.dataset.slug === p.anchor));

    if (!el) return;
    body.current?.querySelector(".md-at")?.classList.remove("md-at");
    el.classList.add("md-at");
    el.scrollIntoView?.({ block: "center" });
  };
  useEffect(() => { if (blocks.data && (at?.pre != null || at?.anchor)) show(at); }, [blocks.data, at?.pre, at?.anchor]);

  return (
    <article aria-label={path}>
      <header className="doc-head">
        <div>
          <h2 className="sub mono">{path}</h2>
          <div className="muted doc-facts">
            {doc?.tags.map((t) => onTag ? <button key={t} className="badge chip" type="button" aria-label={"filter by " + t} onClick={() => onTag(t)}>{t}</button> : <span key={t} className="badge chip">{t}</span>)}
            {blocks.data && <span>{blocks.data.length} blocks</span>}
          </div>
        </div>
        {actions && <div className="doc-actions">{actions}</div>}
      </header>
      {headings.length >= MIN_OUTLINE && (
        <details className="outline">
          <summary>On this page</summary>
          <ul className="plain">{headings.map((h) => <li key={h.pre} className={"depth-" + Math.min(h.depth, 4)}><button className="link" type="button" onClick={() => show({ pre: h.pre })}>{h.content}</button></li>)}</ul>
        </details>
      )}
      <div className="md" ref={body}>
        {blocks.isPending && <div className="muted" role="status">Loading…</div>}
        {blocks.isError && <Note kind="error">{blocks.error.message}</Note>}
        {blocks.data && (blocks.data.length
          ? <Markdown blocks={blocks.data} path={path} known={known} onOpen={(p, anchor) => (p === path ? show({ anchor }) : onOpen(p, anchor ? { anchor } : undefined))} />
          : <div className="empty">There is no document here by this name, or it is empty.</div>)}
      </div>
      {from.length > 0 && (
        <footer className="doc-links">
          <h3>Linked from</h3>
          <ul className="plain">{from.map((p) => <li key={p}><button className="link mono" type="button" onClick={() => onOpen(p)}>{p}</button></li>)}</ul>
        </footer>
      )}
    </article>
  );
}

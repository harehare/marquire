import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { deleteDocument, MAX_LISTED, useDocs } from "../../api/docs";
import type { Database } from "../../api/types";
import { useMe } from "../../auth/session";
import { useConfirm } from "../../components/dialog";
import { Note, cx } from "../../components/ui";
import { num, plural } from "../../lib/format";
import { useAction } from "../../lib/hooks";
import { mayWrite } from "../../lib/roles";
import { AddDocuments } from "./add-documents";
import { DocumentTree } from "./document-tree";
import { DocumentView } from "./document-view";
import { DeletedDocuments, HistoryDialog } from "./history";
import { useOpenDocument } from "./open-document";

// The documents in their folders, and the open one beside them.
export function DocumentsPanel({ d, active, filter, onFilter }: { d: Database; active: boolean; filter: string; onFilter: (v: string) => void }) {
  const me = useMe();
  const qc = useQueryClient();
  const ask = useConfirm();
  const run = useAction();
  const off = d.state !== "active" || !me.user.email_verified;
  const docs = useDocs(d.id, active && !off);
  const { path, at, open } = useOpenDocument();
  const [adding, setAdding] = useState(false);
  const [history, setHistory] = useState(false);
  const kept = !!d.config?.document_history, may = mayWrite(d), writable = !off && may && !d.config?.protected && !d.config?.require_review;
  const reader = useRef<HTMLDivElement>(null);

  // On a narrow screen the document takes the place of the list, whose foot may be far below.
  useEffect(() => { if (active && path && (reader.current?.getBoundingClientRect().top ?? 0) < 0) reader.current?.scrollIntoView?.(); }, [active, path]);

  // The list, and the overview's counts, are read again.
  const changed = () => qc.invalidateQueries({ queryKey: ["sql", d.id] });
  // The first documents would otherwise close the form that says how adding them went.
  const added = () => { setAdding(true); return changed(); };

  const remove = async (p: string) => {
    if (!(await ask(`Delete ${p}?`, kept ? "It can be restored from “Deleted documents” for 30 days." : "The document is removed from this database.", "Delete document"))) return;

    if (await run(() => deleteDocument(d.id, p), `Deleted ${p}.`)) { open(null); await changed(); }
  };

  const all = docs.data;
  const want = filter.trim().toLowerCase();
  // "#name" is one tag exactly; anything else is looked for in the path, title and tags.
  const shown = (all ?? []).filter((x) => want.startsWith("#") ? x.tags.some((t) => t.toLowerCase() === want.slice(1)) : [x.path, x.title, ...x.tags].some((v) => v.toLowerCase().includes(want))).slice(0, MAX_LISTED);
  const empty = all?.length === 0;

  return (
    <div>
      <div className="toolbar docs-bar">
        <span className="grow">
          <input type="search" placeholder="Filter by path, title or #tag" aria-label="filter documents" autoComplete="off" value={filter} onChange={(e) => onFilter(e.target.value)} />
        </span>
        <button className="secondary" type="button" disabled={off} onClick={() => void changed()}>Refresh</button>
        {!empty && may && <button className={adding ? "secondary" : "primary"} type="button" aria-expanded={adding} disabled={off} onClick={() => setAdding(!adding)}>{adding ? "Done adding" : "Add documents"}</button>}
      </div>
      {!may && empty && <div className="empty">This database has no documents yet.</div>}
      {may && (adding || empty || off) && <AddDocuments d={d} off={off} docs={all} changed={added} onSaved={(p) => { setAdding(false); open(p); }} />}
      {docs.isError && <Note kind="error">{docs.error.message}</Note>}
      {docs.isFetching && !all && <div className="muted" role="status">Loading…</div>}
      {all && !empty && (
        <div className={cx("docs-split", path && "reading")}>
          <div className="card docs-list">
            <p className="muted docs-count">{want ? `${num(shown.length)} of ${plural(all.length, "document")}` : all.length > MAX_LISTED ? `The first ${num(MAX_LISTED)} documents. Search finds the others.` : plural(all.length, "document")}</p>
            {shown.length ? <DocumentTree docs={shown} filtering={!!want} current={path} onOpen={(p) => open(p)} /> : <div className="empty">No documents match the filter.</div>}
          </div>
          <div className="card docs-reader" ref={reader}>
            {path ? (
              <>
                <button className="link docs-back" type="button" onClick={() => open(null)}>← All documents</button>
                <DocumentView key={path} id={d.id} path={path} at={at} onOpen={open} onTag={(t) => onFilter("#" + t)}
                  actions={<>{kept && <button className="secondary small" type="button" disabled={off} onClick={() => setHistory(true)}>History</button>}{may && <button className="danger small" type="button" disabled={off} aria-label={"delete " + path} onClick={() => void remove(path)}>Delete</button>}</>} />
                {history && <HistoryDialog id={d.id} path={path} can={writable} onRestored={() => void changed()} onClose={() => setHistory(false)} />}
              </>
            ) : <div className="empty">Choose a document to read it.</div>}
          </div>
        </div>
      )}
      {kept && !off && all && <DeletedDocuments id={d.id} can={writable} onRestored={(p) => { open(p); void changed(); }} />}
    </div>
  );
}

import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { readVersion, restoreDocument, useDeletedDocuments, useVersions, type Version } from "../../api/history";
import { Modal } from "../../components/dialog";
import { Note } from "../../components/ui";
import { fmt, human } from "../../lib/format";
import { diffLines, hunks } from "../../lib/docdiff";
import { useAction } from "../../lib/hooks";

const MADE: Record<Version["kind"], string> = { write: "Written", restore: "Restored", delete: "Deleted", found: "Before history was kept" };
const lines = (s: string) => (s ? s.replace(/\n$/, "").split("\n") : []);

// What a version changed from the one before it.
function Changed({ id, path, v, before }: { id: string; path: string; v: Version; before?: Version }) {
  const q = useQuery({
    queryKey: ["sql", id, "version", path, v.version], staleTime: Infinity, gcTime: 0, retry: false,
    queryFn: async () => diffLines(lines(await readVersion(id, path, before)), lines(await readVersion(id, path, v))),
  });

  if (q.isPending) return <p className="muted" role="status">Reading the versions…</p>;

  if (q.isError) return <Note kind="error">{q.error.message}</Note>;
  const shown = hunks(q.data);

  if (!shown.length) return <p className="muted">The text is the same.</p>;
  return (
    <pre className="mono patch" tabIndex={0} aria-label={`changes of ${fmt(v.time)}`}>
      {shown.map((l, i) => l ? <span key={i} className={l.op === "+" ? "add" : l.op === "-" ? "del" : undefined}>{l.op + l.text + "\n"}</span> : <span key={i} className="muted">{"…\n"}</span>)}
    </pre>
  );
}

// The versions of a document. onRestored is told once one was put back.
export function HistoryDialog({ id, path, can, onRestored, onClose }: { id: string; path: string; can: boolean; onRestored: () => void; onClose: () => void }) {
  const versions = useVersions(id, path);
  const run = useAction();
  const [open, setOpen] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const restore = async (v: Version) => {
    setBusy(true);

    if (await run(() => restoreDocument(id, path, v.version), `Restored ${path} as of ${fmt(v.time)}.`)) { onRestored(); onClose(); }
    setBusy(false);
  };
  return (
    <Modal wide label={`History of ${path}`} onClose={onClose}>
      <div className="doc-scroll diff">
        {versions.isPending && <p className="muted" role="status">Loading…</p>}
        {versions.isError && <Note kind="error">{versions.error.message}</Note>}
        {versions.data?.length === 0 && <div className="empty">No versions yet. One is kept at the next change.</div>}
        <ul className="plain">
          {versions.data?.map((v, i, all) => (
            <li key={v.version}>
              <span>{fmt(v.time)}</span> <span className="muted">{MADE[v.kind]}{v.kind !== "delete" && `, ${human(v.size)}`}{i === 0 && " (newest)"}</span>{" "}
              {v.kind !== "found" && <button className="link" type="button" aria-expanded={open === v.version} onClick={() => setOpen(open === v.version ? null : v.version)}>{open === v.version ? "Hide changes" : "Show changes"}</button>}{" "}
              {i > 0 && v.kind !== "delete" && <button className="secondary small" type="button" disabled={!can || busy} aria-label={`restore the version of ${fmt(v.time)}`} onClick={() => void restore(v)}>Restore</button>}
              {open === v.version && <Changed id={id} path={path} v={v} before={all[i + 1]} />}
            </li>
          ))}
        </ul>
      </div>
      <p className="muted">The newest 20 versions are kept, each for 30 days after it was replaced. What a merge changes is not recorded.</p>
      <div className="toolbar end"><button className="primary" type="button" onClick={onClose}>Close</button></div>
    </Modal>
  );
}

// Read only once opened: it counts as a query.
export function DeletedDocuments({ id, can, onRestored }: { id: string; can: boolean; onRestored: (path: string) => void }) {
  const [open, setOpen] = useState(false);
  const run = useAction();
  const deleted = useDeletedDocuments(id, open);
  return (
    <details className="outline" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>Deleted documents</summary>
      {deleted.isError && <Note kind="error">{deleted.error.message}</Note>}
      {deleted.isFetching && !deleted.data && <p className="muted" role="status">Loading…</p>}
      {deleted.data?.length === 0 && <p className="muted">Nothing was deleted in the last 30 days.</p>}
      <ul className="plain">
        {deleted.data?.map((d) => (
          <li key={d.path}>
            <span className="mono">{d.path}</span> <span className="muted">{fmt(d.delete_time)}</span>{" "}
            <button className="secondary small" type="button" disabled={!can} aria-label={"restore " + d.path}
              onClick={async () => { if (await run(() => restoreDocument(id, d.path), `Restored ${d.path}.`)) onRestored(d.path); }}>Restore</button>
          </li>
        ))}
      </ul>
    </details>
  );
}

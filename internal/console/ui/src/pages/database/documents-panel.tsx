import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState, type DragEvent, type KeyboardEvent, type ReactNode } from "react";
import { deleteDocument, importArchive, isArchive, MAX_ARCHIVE_BYTES, MAX_DOC_BYTES, MAX_LISTED, putDocument, useDocs } from "../../api/docs";
import type { Database } from "../../api/types";
import { useMe } from "../../auth/session";
import { useConfirm } from "../../components/dialog";
import { Note, Table, cx } from "../../components/ui";
import { human } from "../../lib/format";
import { PreviewDialog } from "./preview";

interface Message { kind: "ok" | "error"; text: string }

const isDoc = (f: File) => /\.(md|markdown|txt)$/i.test(f.name) || isArchive(f);
const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));

// What the database holds: a filterable list, an upload drop zone and a box to write one.
export function DocumentsPanel({ d, active, filter, onFilter }: { d: Database; active: boolean; filter: string; onFilter: (v: string) => void }) {
  const me = useMe();
  const qc = useQueryClient();
  const ask = useConfirm();
  const off = d.state !== "active" || !me.user.email_verified;
  const docs = useDocs(d.id, active && !off);
  const [log, setLog] = useState<Message[]>([]);
  const [picked, setPicked] = useState<File[]>([]);
  const [over, setOver] = useState(false);
  const [strip, setStrip] = useState(false);
  const [path, setPath] = useState("");
  const [text, setText] = useState("");
  const [uploading, setUploading] = useState(false);
  const [previewing, setPreviewing] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);

  // Documents changed: read the list (and the overview's counts) again.
  const changed = () => qc.invalidateQueries({ queryKey: ["sql", d.id] });

  const add = (files: Iterable<File>) => {
    const all = [...files], ok = all.filter(isDoc);
    setPicked((cur) => [...cur, ...ok.filter((f) => !cur.some((p) => p.name === f.name && p.size === f.size))]);
    const skipped = all.length - ok.length;
    setLog(skipped ? [{ kind: "error", text: `Skipped ${skipped} ${skipped === 1 ? "file, which is" : "files, which are"} not .md, .markdown, .txt, .zip or .tar.gz.` }] : []);
  };
  const choose = () => { if (!off) input.current?.click(); };
  const zoneKeys = (e: KeyboardEvent) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); choose(); } };
  const drop = (e: DragEvent) => { e.preventDefault(); setOver(false); if (!off) add(e.dataTransfer.files); };

  async function put(items: [string, string][]) {
    const msgs: Message[] = [];
    let done = 0;

    for (const [p, content] of items) {
      try {
        if (new Blob([content]).size > MAX_DOC_BYTES) throw new Error("larger than 900 KB");
        await putDocument(d.id, p, content); done++;
      } catch (e) { msgs.push({ kind: "error", text: `${p}: ${errText(e)}` }); }
    }
    setLog([...(done ? [{ kind: "ok" as const, text: `Saved ${done} document${done === 1 ? "" : "s"}.` }] : []), ...msgs]);

    if (done) await changed();
  }

  async function unpack(f: File) {
    const msgs: Message[] = [];
    try {
      if (f.size > MAX_ARCHIVE_BYTES) throw new Error("larger than 32 MB");
      const r = await importArchive(d.id, f, strip);
      const more = [r.skipped_count && `${r.skipped_count} skipped`, r.failed_count && `${r.failed_count} failed`, r.ignored && `${r.ignored} other files ignored`].filter(Boolean).join(", ");
      msgs.push({ kind: r.skipped_count || r.failed_count || r.truncated ? "error" : "ok",
        text: `${f.name}: imported ${r.imported} document${r.imported === 1 ? "" : "s"}${more ? " (" + more + ")" : ""}.` + (r.truncated ? " Stopped at the limit of 5000 files or 128 MB unpacked: import the rest separately." : "") });

      for (const x of [...(r.skipped || []), ...(r.failed || [])].slice(0, 20)) msgs.push({ kind: "error", text: `${x.path}: ${x.reason}` });

      if (r.imported) await changed();
    } catch (e) { msgs.push({ kind: "error", text: `${f.name}: ${errText(e)}` }); }
    setLog((cur) => [...cur, ...msgs]);
  }

  const upload = async () => {
    if (!picked.length) return;
    setUploading(true);
    const sent = picked;
    setPicked([]);
    const files = sent.filter((f) => !isArchive(f));

    if (files.length) await put(await Promise.all(files.map(async (f): Promise<[string, string]> => [f.webkitRelativePath || f.name, await f.text()])));
    else setLog([]);

    for (const f of sent.filter(isArchive)) await unpack(f);
    setUploading(false);
  };

  const save = async () => {
    if (!path.trim() || !text) return;
    setUploading(true);
    await put([[path.trim(), text]]);
    setUploading(false);
  };

  const remove = async (p: string) => {
    if (!(await ask(`Delete ${p}?`, "The document is removed from this database.", "Delete document"))) return;
    try { await deleteDocument(d.id, p); } catch (e) { setLog([{ kind: "error", text: errText(e) }]); }
    await changed();
  };

  const all = docs.data;
  const want = filter.trim().toLowerCase();
  // "#name" is one tag exactly; anything else is looked for in the path, title and tags.
  const shown = (all ?? []).filter((x) => want.startsWith("#") ? x.tags.some((t) => t.toLowerCase() === want.slice(1)) : [x.path, x.title, ...x.tags].some((v) => v.toLowerCase().includes(want)));

  let list: ReactNode = null;

  if (docs.isFetching && !all) list = <div className="muted">Loading…</div>;
  else if (docs.isError) list = <Note kind="error">{errText(docs.error)}</Note>;
  else if (all) {
    list = (
      <>
        {all.length > MAX_LISTED && <p className="muted">Only the first {MAX_LISTED} documents are listed. Use Query to find the others.</p>}
        {shown.length ? (
          <div className="scroll">
            <Table className="docs" head={["Document", "Tags", "Blocks", "Code", ""]}>
              {shown.slice(0, MAX_LISTED).map((x) => (
                <tr key={x.path}>
                  <td>
                    <button className="link" type="button" onClick={() => setPreviewing(x.path)}>{x.path}</button>
                    {x.title ? <div className="muted doc-title">{x.title}</div> : null}
                  </td>
                  <td>{x.tags.map((t) => <span key={t} className="badge chip">{t}</span>)}</td>
                  <td className="mono">{x.blocks}</td>
                  <td className="mono muted">{x.langs.join(", ")}</td>
                  <td className="actions"><button className="danger small" type="button" disabled={off} aria-label={"delete " + x.path} onClick={() => void remove(x.path)}>Delete</button></td>
                </tr>
              ))}
            </Table>
          </div>
        ) : <div className="empty">{all.length ? "No documents match the filter." : "No documents yet. Add some below."}</div>}
      </>
    );
  }

  return (
    <div>
      <div className="card">
        <div className="toolbar">
          <span className="grow">
            <input type="search" placeholder="Filter by path, title or #tag" aria-label="filter documents" autoComplete="off" value={filter} onChange={(e) => onFilter(e.target.value)} />
          </span>
          <button className="secondary" type="button" disabled={off} onClick={() => void changed()}>Refresh</button>
        </div>
        <div className="gap-top">{list}</div>
      </div>
      <div className="card">
        {off && <div className="muted gap-bottom">Documents can be added when the database is active.</div>}
        <h3>Upload Markdown files</h3>
        <div className={cx("dropzone", off && "off", over && "over")} role="button" tabIndex={off ? -1 : 0} aria-disabled={off} aria-label="Choose Markdown files or an archive to upload"
          onClick={choose} onKeyDown={zoneKeys} onDragOver={(e) => { e.preventDefault(); if (!off) setOver(true); }} onDragLeave={() => setOver(false)} onDrop={drop}>
          <div className="dz-title">Drop Markdown files or a .zip / .tar.gz archive here</div>
          <div className="muted">or <span className="dz-link">choose files</span> · .md, .markdown, .txt up to 900 KB each · archives up to 32 MB</div>
        </div>
        <input ref={input} type="file" multiple accept=".md,.markdown,.txt,.zip,.tar.gz,.tgz,text/markdown,text/plain" className="visually-hidden" tabIndex={-1} aria-hidden="true"
          onChange={(e) => { add(e.target.files ?? []); e.target.value = ""; }} />
        {picked.length > 0 && (
          <ul className="plain files">
            {picked.map((f, i) => (
              <li key={i}>
                <span className="mono name">{f.webkitRelativePath || f.name}</span><span className="muted">{human(f.size)}</span>
                <button className="link x" type="button" aria-label={"remove " + f.name} onClick={() => setPicked(picked.filter((_, j) => j !== i))}>×</button>
              </li>
            ))}
          </ul>
        )}
        <div className="toolbar gap-top">
          <button className="primary" type="button" disabled={off || !picked.length || uploading} onClick={() => void upload()}>{picked.length > 1 ? `Upload ${picked.length} files` : "Upload"}</button>
          <label className="inline muted">
            <input type="checkbox" aria-label="remove the outer folder from paths in archives" checked={strip} onChange={(e) => setStrip(e.target.checked)} /> Remove the outer folder from paths in archives (GitHub's zip downloads have one)
          </label>
        </div>
        {log.length > 0 && <div className="gap-top">{log.map((m, i) => <Note key={i} kind={m.kind}>{m.text}</Note>)}</div>}
        <div className="divider" />
        <div className="stack">
          <label>Or write one here<input placeholder="notes/today.md" aria-label="document path" autoComplete="off" value={path} onChange={(e) => setPath(e.target.value)} /></label>
          <textarea rows={5} spellCheck={false} className="mono" aria-label="Markdown" placeholder={"# A title\n\nSome text"} value={text} onChange={(e) => setText(e.target.value)} />
          <div className="toolbar"><button className="primary" type="button" disabled={off || uploading || !path.trim() || !text.trim()} onClick={() => void save()}>Save document</button></div>
        </div>
      </div>
      {previewing && <PreviewDialog id={d.id} path={previewing} onClose={() => setPreviewing(null)} />}
    </div>
  );
}

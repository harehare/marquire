import { useRef, useState, type DragEvent, type KeyboardEvent } from "react";
import { importArchive, isArchive, MAX_ARCHIVE_BYTES, MAX_DOC_BYTES, putDocument, type Doc } from "../../api/docs";
import type { Database } from "../../api/types";
import { Note, cx } from "../../components/ui";
import { human } from "../../lib/format";

interface Message { kind: "ok" | "error"; text: string }

const isDoc = (f: File) => /\.(md|markdown|txt)$/i.test(f.name) || isArchive(f);
const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));

// An upload drop zone, and a box to write one document.
export function AddDocuments({ d, off, docs, changed, onSaved }: { d: Database; off: boolean; docs?: Doc[]; changed: () => Promise<void>; onSaved: (path: string) => void }) {
  const [log, setLog] = useState<Message[]>([]);
  const [picked, setPicked] = useState<File[]>([]);
  const [over, setOver] = useState(false);
  const [strip, setStrip] = useState(false);
  const [path, setPath] = useState("");
  const [text, setText] = useState("");
  const [uploading, setUploading] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const replaces = docs?.some((x) => x.path === path.trim());

  const add = (files: Iterable<File>) => {
    const all = [...files], ok = all.filter(isDoc);
    setPicked((cur) => [...cur, ...ok.filter((f) => !cur.some((p) => p.name === f.name && p.size === f.size))]);
    const skipped = all.length - ok.length;
    setLog(skipped ? [{ kind: "error", text: `Skipped ${skipped} ${skipped === 1 ? "file, which is" : "files, which are"} not .md, .markdown, .txt, .zip or .tar.gz.` }] : []);
  };
  const choose = () => { if (!off) input.current?.click(); };
  const zoneKeys = (e: KeyboardEvent) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); choose(); } };
  const dragOver = (e: DragEvent) => {
    e.preventDefault();

    if (!off) setOver(true);
  };
  const drop = (e: DragEvent) => {
    e.preventDefault();
    setOver(false);

    if (!off) add(e.dataTransfer.files);
  };

  async function put(items: [string, string][]): Promise<number> {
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
    return done;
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
    const saved = await put([[path.trim(), text]]);
    setUploading(false);

    if (saved) { setText(""); setPath(""); onSaved(path.trim()); }
  };

  return (
    <div className="card">
      {off && <div className="muted gap-bottom">Documents can be added when the database is active.</div>}
      <h2 className="sub">Upload Markdown files</h2>
      <div className={cx("dropzone", off && "off", over && "over")} role="button" tabIndex={off ? -1 : 0} aria-disabled={off} aria-label="Choose Markdown files or an archive to upload"
        onClick={choose} onKeyDown={zoneKeys} onDragOver={dragOver} onDragLeave={() => setOver(false)} onDrop={drop}>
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
        <div className="toolbar"><button className="primary" type="button" disabled={off || uploading || !path.trim() || !text.trim()} onClick={() => void save()}>{replaces ? "Replace document" : "Save document"}</button>{replaces && <span className="muted">There is a document at this path. Saving replaces all of it.</span>}</div>
      </div>
    </div>
  );
}

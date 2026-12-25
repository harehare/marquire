import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { MAX_LISTED, useBlockCounts, useDocs } from "../../api/docs";
import type { Database } from "../../api/types";
import { Note } from "../../components/ui";
import { PreviewDialog } from "./preview";
import { useState } from "react";

const BLOCK_NAMES: Record<string, string> = { heading: "Headings", paragraph: "Paragraphs", list: "List items", code: "Code blocks", table_cell: "Table cells", blockquote: "Quotes", yaml: "Front matter", html: "HTML" };

// Rows of [label, count] as horizontal bars, the largest first.
function Bars({ rows, onPick }: { rows: [string, number][]; onPick?: (label: string) => void }) {
  const sorted = [...rows].sort((a, b) => b[1] - a[1]).slice(0, 8);
  const max = Math.max(1, ...sorted.map((r) => r[1]));
  return (
    <div className="bars">
      {sorted.map(([label, n]) => (
        <div className="bar-row" key={label}>
          {onPick ? <button className="link bar-label" type="button" title={label} onClick={() => onPick(label)}>{label}</button> : <span className="bar-label" title={label}>{label}</span>}
          <span className="bar-track"><i style={{ width: `${(n / max) * 100}%` }} /></span>
          <span className="mono bar-n">{n}</span>
        </div>
      ))}
    </div>
  );
}

const Panel = ({ title, children }: { title: string; children: ReactNode }) => <div className="card"><h2 className="sub">{title}</h2>{children}</div>;
const Stat = ({ label, v }: { label: string; v: ReactNode }) => <div><div className="muted">{label}</div><div className="stat">{v}</div></div>;

// What is in the database: block kinds, code languages, tags and the largest documents.
export function OverviewPanel({ d, active, onTag }: { d: Database; active: boolean; onTag: (tag: string) => void }) {
  const qc = useQueryClient();
  const on = active && d.state === "active";
  const docsQ = useDocs(d.id, on);
  const blocksQ = useBlockCounts(d.id, on);
  const [previewing, setPreviewing] = useState<string | null>(null);

  if (d.state === "creating") return <div className="card muted" role="status">Creating the database. It takes a few seconds.</div>;

  if (d.state !== "active") return <div className="card muted">The overview is available when the database is active.</div>;

  if (docsQ.isError || blocksQ.isError) return <Note kind="error">{(docsQ.error ?? blocksQ.error)!.message}</Note>;

  if (!docsQ.data || !blocksQ.data) return on ? <div className="card muted" role="status">Reading the database…</div> : null;

  if (!docsQ.data.length) return null; // the first steps are shown instead
  const docs = docsQ.data, blocks = blocksQ.data;
  const count = (type: string) => blocks.filter((b) => b[0] === type).reduce((n, b) => n + Number(b[2]), 0);
  const kinds = new Map<string, number>(), langs = new Map<string, number>(), tags = new Map<string, number>();
  const add = (m: Map<string, number>, k: string, n: number) => m.set(k, (m.get(k) || 0) + n);

  for (const [type, lang, n] of blocks) {
    if (type === "table_align") continue;
    add(kinds, BLOCK_NAMES[String(type)] || String(type), Number(n));

    if (type === "code") add(langs, lang ? String(lang) : "no language", Number(n));
  }

  for (const x of docs) for (const t of x.tags) add(tags, t, 1);
  const none = (text: string) => <div className="muted">{text}</div>;
  return (
    <div>
      <div className="card grid">
        <Stat label="Documents" v={docs.length > MAX_LISTED ? MAX_LISTED + "+" : docs.length} />
        <Stat label="Headings" v={count("heading")} />
        <Stat label="Code blocks" v={count("code")} />
        <Stat label="Tags" v={tags.size} />
      </div>
      <div className="overview">
        <Panel title="What the documents are made of">{kinds.size ? <Bars rows={[...kinds]} /> : none("Nothing.")}</Panel>
        <Panel title="Code by language">{langs.size ? <Bars rows={[...langs]} /> : none("No code blocks.")}</Panel>
        <Panel title="Tags">{tags.size ? <Bars rows={[...tags]} onPick={onTag} /> : none("No tags. Add tags to a document's front matter.")}</Panel>
        <Panel title="Largest documents"><Bars rows={docs.map((x): [string, number] => [x.path, x.blocks])} onPick={setPreviewing} /></Panel>
      </div>
      <div className="toolbar">
        <button className="secondary" type="button" onClick={() => void qc.invalidateQueries({ queryKey: ["sql", d.id] })}>Refresh</button>
        <span className="muted">Read from the database; each refresh counts as two queries.</span>
      </div>
      {previewing && <PreviewDialog id={d.id} path={previewing} onClose={() => setPreviewing(null)} />}
    </div>
  );
}

import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { documentBlocks } from "../../api/docs";
import { Modal } from "../../components/dialog";
import { Note } from "../../components/ui";

// Blocks as returned by (block_type, content, depth, lang), laid out for reading. Table cells carry no
// row number, so the cells of a table are shown on one line.
function previewBlocks(rows: unknown[][]): ReactNode[] {
  const out: ReactNode[] = [];
  let cells: ReactNode[] | null = null;

  for (const [type, c, depth, lang] of rows) {
    const content = String(c ?? "");

    if (type === "table_align") continue;

    if (type === "table_cell") {
      if (!cells) { const mine: ReactNode[] = cells = []; out.push(<div key={out.length} className="pv-table mono">{mine}</div>); }
      cells.push(<span key={cells.length}>{content}</span>);
      continue;
    }
    cells = null;
    const key = out.length;

    if (type === "heading") out.push(<div key={key} className={"pv-h pv-h" + Math.min(Math.max(Number(depth) || 1, 1), 3)}>{content}</div>);
    else if (type === "code") out.push(<div key={key}>{lang ? <div className="muted pv-lang">{String(lang)}</div> : null}<pre className="mono">{content}</pre></div>);
    else if (type === "yaml" || type === "toml" || type === "html" || type === "math") out.push(<pre key={key} className="mono">{content}</pre>);
    else if (type === "list") out.push(<div key={key} className="pv-li">{content}</div>);
    else if (type === "blockquote") out.push(<blockquote key={key}>{content}</blockquote>);
    else if (type === "horizontal_rule") out.push(<hr key={key} />);
    else if (content) out.push(<p key={key}>{content}</p>);
  }
  return out;
}

export function PreviewDialog({ id, path, onClose }: { id: string; path: string; onClose: () => void }) {
  const blocks = useQuery({ queryKey: ["sql", id, "preview", path], queryFn: () => documentBlocks(id, path), staleTime: Infinity, gcTime: 0 });
  return (
    <Modal wide label={path} onClose={onClose}>
      <h3 className="mono">{path}</h3>
      <p className="muted">A preview built from the stored blocks. It is not the source file: link addresses, emphasis and some layout are not kept.</p>
      <div className="preview">
        {blocks.isPending && <div className="muted">Loading…</div>}
        {blocks.isError && <Note kind="error">{blocks.error.message}</Note>}
        {blocks.data && (blocks.data.length ? previewBlocks(blocks.data) : <div className="empty">Nothing to show.</div>)}
      </div>
      <div className="toolbar end"><button className="primary" type="button" onClick={onClose}>Close</button></div>
    </Modal>
  );
}

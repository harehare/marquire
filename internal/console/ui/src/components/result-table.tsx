import { useMemo, useState } from "react";
import { cellText, download, extractTable, toCsv, toMarkdown, toObjects, toTsv } from "../lib/table";
import { stamp } from "../lib/format";
import { Modal } from "./dialog";
import { CopyButton } from "./ui";

export const MAX_ROWS = 500;

// The full value of one cell, for when the table has cut it short.
function CellDialog({ column, value, onClose }: { column: string; value: unknown; onClose: () => void }) {
  let text = cellText(value);
  try { const j = JSON.parse(text); if (j && typeof j === "object") text = JSON.stringify(j, null, 2); } catch { /* plain text */ }
  return (
    <Modal wide labelledBy="cell-title" onClose={onClose}>
      <h3 id="cell-title">{column}</h3>
      <pre className="mono cellfull" tabIndex={0}>{text}</pre>
      <div className="toolbar end">
        <CopyButton text={text} className="secondary" />
        <button className="primary" type="button" onClick={onClose}>Close</button>
      </div>
    </Modal>
  );
}

// One row of status above the table (what ran, how long), then the table: compact rows, long
// values cut with a click to read them whole, a Wrap switch, numbers on the right, sortable columns.
export function ResultTable({ data, name = "result", status }: { data: unknown; name?: string; status?: string }) {
  const t = useMemo(() => extractTable(data), [data]);
  const [sort, setSort] = useState({ col: -1, dir: 1 });
  const [wrap, setWrap] = useState(false);
  const [viewing, setViewing] = useState<{ column: string; value: unknown } | null>(null);
  const stat = (extra = "") => <span className="muted grow">{status}{extra}</span>;

  if (t && t.rows.length === 0) return <div><div className="toolbar">{stat(" · 0 rows")}</div><div className="empty">No rows.</div></div>;

  if (!t) return <div><div className="toolbar">{stat()}</div><pre className="mono scroll" tabIndex={0}>{JSON.stringify(data, null, 2)}</pre></div>;
  const { cols, rows } = t;
  const isNum = cols.map((_, i) => rows.every((r) => r[i] == null || typeof r[i] === "number"));
  let list = rows;

  if (sort.col >= 0) {
    const c = sort.col;
    list = [...rows].sort((a, b) => {
      const x = a[c], y = b[c];

      if (x == null || y == null) return Number(x == null) - Number(y == null); // nulls last
      return (isNum[c] ? (x as number) - (y as number) : cellText(x).localeCompare(cellText(y), undefined, { numeric: true })) * sort.dir;
    });
  }
  const shown = { cols, rows: list }; // what leaves the screen keeps the order on it
  const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;
  return (
    <div>
      <div className="toolbar">
        {stat(` · ${plural(rows.length, "row")}` + (rows.length > MAX_ROWS ? `, showing ${MAX_ROWS}` : "") + ` · ${plural(cols.length, "column")}`)}
        <label className="check"><input type="checkbox" checked={wrap} onChange={(e) => setWrap(e.target.checked)} />Wrap long text</label>
        <CopyButton text={() => toTsv(shown)} className="secondary" />
        <CopyButton text={() => toMarkdown(shown)} className="secondary" label="Copy as Markdown" />
        <button className="secondary" type="button" onClick={() => download(`${name}-${stamp()}.csv`, "text/csv;charset=utf-8", toCsv(shown))}>CSV</button>
        <button className="secondary" type="button" onClick={() => download(`${name}-${stamp()}.json`, "application/json", JSON.stringify(toObjects(shown), null, 2))}>JSON</button>
      </div>
      <div className={"scroll" + (wrap ? " wrap" : "")} tabIndex={0} role="region" aria-label="Query result">
        <table className="grid-table">
          <thead>
            <tr>
              {cols.map((c, i) => (
                <th key={i} className={isNum[i] ? "num" : undefined} aria-sort={sort.col === i ? (sort.dir > 0 ? "ascending" : "descending") : "none"}>
                  <button className="thbtn" type="button" title={"Sort by " + c}
                    onClick={() => setSort(sort.col === i && sort.dir > 0 ? { col: i, dir: -1 } : { col: i, dir: 1 })}>
                    {c}<span className="sortmark" aria-hidden="true">{sort.col === i ? (sort.dir > 0 ? " ▲" : " ▼") : ""}</span>
                  </button>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {list.slice(0, MAX_ROWS).map((r, ri) => (
              <tr key={ri}>
                {r.map((v, i) => {
                  if (v == null) return <td key={i} className="null">NULL</td>;
                  const text = cellText(v);
                  return <td key={i} className={"mono cell" + (isNum[i] ? " num" : "")} title={text.length > 40 ? "Click to read all of it" : undefined}
                    onClick={() => setViewing({ column: cols[i], value: v })}>{text}</td>;
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {rows.length > MAX_ROWS && <p className="muted gap-top">Only the first {MAX_ROWS} rows are shown here, a copy or a download holds all of them.</p>}
      {viewing && <CellDialog column={viewing.column} value={viewing.value} onClose={() => setViewing(null)} />}
    </div>
  );
}

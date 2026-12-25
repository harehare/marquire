import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../../api/client";
import type { Database, InsightReport } from "../../api/types";
import { LoadError, Table } from "../../components/ui";
import { human, millis } from "../../lib/format";

const SORTS: [string, string][] = [["total_time", "Total time"], ["count", "Most run"], ["max_time", "Slowest"], ["errors", "Most errors"], ["bytes_out", "Most data returned"]];
const RANGES: [number, string][] = [[1, "Today"], [7, "Last 7 days"], [30, "Last 30 days"]];

const day = (back: number) => new Date(Date.now() - back * 86400000).toISOString().slice(0, 10);

// What the database was asked, by the shape of the statement: the same query with different
// values is one row, and the values are not kept.
export function InsightsPanel({ d, active, onQuery }: { d: Database; active: boolean; onQuery: (q: string) => void }) {
  const [sort, setSort] = useState("total_time");
  const [days, setDays] = useState(7);
  const q = useQuery({
    queryKey: ["insights", d.id, sort, days], enabled: active, refetchInterval: active ? 30000 : false,
    queryFn: () => api<InsightReport>("GET", `/databases/${d.id}/insights?sort=${sort}&from=${day(days - 1)}&to=${day(0)}&limit=100`),
  });

  if (q.isError) return <LoadError error={q.error} />;
  const items = q.data?.items;
  return (
    <div>
      <div className="toolbar">
        <label>Order by
          <select aria-label="order by" value={sort} onChange={(e) => setSort(e.target.value)}>
            {SORTS.map(([k, t]) => <option key={k} value={k}>{t}</option>)}
          </select>
        </label>
        <label>Period
          <select aria-label="period" value={days} onChange={(e) => setDays(Number(e.target.value))}>
            {RANGES.map(([k, t]) => <option key={k} value={k}>{t}</option>)}
          </select>
        </label>
      </div>
      {items && items.length === 0 && <p className="muted">No statements in this period. Queries show here within a minute of running; values in them are never kept.</p>}
      {items && items.length > 0 && (
        <Table className="grid-table insights" head={["Statement", "Runs", "Errors", "Total", "Average", "Slowest", "Returned", ""]} numeric={[1, 2, 3, 4, 5, 6]}>
          {items.map((x) => (
            <tr key={x.shape_id}>
              <td className="statement"><code title={x.shape}>{x.shape.length > 140 ? x.shape.slice(0, 140) + "…" : x.shape}</code></td>
              <td className="num">{x.queries.toLocaleString()}</td>
              <td className={x.errors > 0 ? "num errors" : "num none"}>{x.errors > 0 ? x.errors.toLocaleString() : "—"}</td>
              <td className="num">{millis(x.total_ms)}</td>
              <td className="num">{millis(x.avg_ms)}</td>
              <td className="num">{millis(x.max_ms)}</td>
              <td className="num">{human(x.bytes_out)}</td>
              <td>{x.shape !== "other" && <button className="secondary small" type="button" onClick={() => onQuery(x.shape)}>Edit in Query</button>}</td>
            </tr>
          ))}
        </Table>
      )}
      <p className="muted gap-top">Statements are grouped by shape: <code>?</code> stands for a value. Up to 200 shapes a day are kept for each database, and the rest are counted as <code>other</code>. Figures are kept for {q.data?.retention_days ?? 30} days.</p>
    </div>
  );
}

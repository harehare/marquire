import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../../api/client";
import type { Database, MetricsRange, MetricsReport } from "../../api/types";
import { LineChart, NoCgroup } from "../../components/line-chart";
import { human, isNew } from "../../lib/format";

const RANGES: MetricsRange[] = ["1h", "24h", "7d"];
const cores = (n: number) => (n < 0.1 ? n.toFixed(3) : n.toFixed(2)) + " cores";

// What the database used: CPU, memory and the size of its store. The readings come from the
// service, so looking does not wake the database or count as a query.
export function MetricsCard({ d: { id, create_time }, active }: { d: Database; active: boolean }) {
  const [range, setRange] = useState<MetricsRange>("24h");
  const q = useQuery({ queryKey: ["metrics", id, range], enabled: active, refetchInterval: (q) => (q.state.data?.points.length ? 60_000 : 15_000), queryFn: () => api<MetricsReport>("GET", `/databases/${id}/metrics?range=${range}`) });
  const m = q.data;
  const pick = <K extends "memory_bytes" | "cpu_cores" | "store_bytes">(k: K) => (m?.points ?? []).flatMap((p) => (p[k] == null ? [] : [{ time: Date.parse(p.time), value: p[k] as number }]));
  const gapMs = (m?.step_seconds ?? 60) * 2500; // more than two steps of nothing
  const hasUse = !!m?.points.some((p) => p.memory_bytes != null || p.cpu_cores != null);
  return (
    <div className="card metrics">
      <div className="toolbar">
        <h2 className="sub grow">Usage</h2>
        <div role="group" aria-label="range" className="seg">
          {RANGES.map((r) => <button key={r} type="button" className={r === range ? "on" : ""} aria-pressed={r === range} onClick={() => setRange(r)}>{r}</button>)}
        </div>
      </div>
      {q.isError ? <div className="muted">{q.error.message}</div> : !m ? <div className="muted" role="status">Reading…</div> : !m.points.length ? (
        <div className="muted">{isNew({ create_time }) ? "The first reading comes within a minute or two." : "No readings in this range: the database was stopped."}</div>
      ) : (
        <>
          {!hasUse && m.points.length > 0 && <NoCgroup />}
          <div className="metric-grid">
            <LineChart title="CPU" series={pick("cpu_cores")} gapMs={gapMs} limit={m.cpu_limit} format={cores} />
            <LineChart title="Memory" series={pick("memory_bytes")} gapMs={gapMs} limit={m.memory_limit_bytes} format={human} />
            <LineChart title="Store size" series={pick("store_bytes")} gapMs={gapMs} format={human} />
          </div>
          <div className="muted">A gap means the database was stopped. Readings are kept for 7 days.</div>
        </>
      )}
    </div>
  );
}

import { Note } from "./ui";

export interface Series { time: number; value: number }

// A line over time, with a dashed line for a limit. A gap longer than gapMs (the database was
// stopped, so nothing was read) breaks the line instead of joining the two ends.
export function LineChart({ title, series, gapMs, limit, format, color = "bar" }: {
  title: string; series: Series[]; gapMs: number; limit?: number; format: (n: number) => string; color?: "bar" | "err";
}) {
  const W = 360, H = 110, padL = 6, padT = 16, padB = 6;

  if (!series.length) return <div className="metric"><h3 className="chart-title">{title}</h3><div className="muted">No readings in this range.</div></div>;
  const t0 = series[0].time, t1 = Math.max(series[series.length - 1].time, t0 + 1);
  const top = Math.max(1e-9, limit ?? 0, ...series.map((p) => p.value)) * 1.1;
  const x = (t: number) => padL + ((t - t0) / (t1 - t0)) * (W - padL * 2);
  const y = (v: number) => H - padB - (v / top) * (H - padT - padB);
  const runs: Series[][] = [];

  for (const p of series) {
    const run = runs[runs.length - 1];

    if (run && p.time - run[run.length - 1].time <= gapMs) run.push(p);
    else runs.push([p]);
  }
  const last = series[series.length - 1].value;
  return (
    <div className="metric">
      <h3 className="chart-title">{title} <span className="mono muted">{format(last)}</span></h3>
      <svg viewBox={`0 0 ${W} ${H}`} className="chart line" role="img" aria-label={`${title}, now ${format(last)}`}>
        <line x1={padL} x2={W - padL} y1={H - padB} y2={H - padB} className="axis" />
        {limit ? <><line x1={padL} x2={W - padL} y1={y(limit)} y2={y(limit)} className="limit" /><text x={W - padL} y={y(limit) - 3} textAnchor="end" className="tick">limit {format(limit)}</text></> : null}
        {runs.map((r, i) => r.length === 1
          ? <circle key={i} cx={x(r[0].time)} cy={y(r[0].value)} r={1.5} className={"dot " + color} />
          : <polyline key={i} className={"series " + color} points={r.map((p) => `${x(p.time).toFixed(1)},${y(p.value).toFixed(1)}`).join(" ")} />)}
        <text x={padL} y={10} className="tick">{format(top / 1.1)} max</text>
      </svg>
    </div>
  );
}

export const NoCgroup = () => <Note>Memory and CPU are not measured on this host. The size of the store is.</Note>;

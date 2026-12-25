import type { Usage } from "../api/types";
import { Note } from "./ui";
import { human, num } from "../lib/format";
import type { Org } from "../api/types";

const daysIn = (month: string) => { const [y, m] = month.split("-").map(Number); return new Date(Date.UTC(y, m, 0)).getUTCDate(); };
const dayKey = (month: string, i: number) => `${month}-${String(i + 1).padStart(2, "0")}`;

// Queries per day of the month, small enough for a card. The figures are on Usage.
export function Sparkline({ usage: u }: { usage: Usage }) {
  const n = daysIn(u.month);
  const by = new Map(u.days.map((d) => [d.day, d.queries]));
  const counts = Array.from({ length: n }, (_, i) => by.get(dayKey(u.month, i)) || 0);
  const max = Math.max(1, ...counts), W = n * 10, H = 40;
  return (
    <svg className="spark" viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" role="img" aria-label={`queries per day in ${u.month}`}>
      {counts.map((c, i) => {
        const hgt = c ? Math.max(3, (c / max) * H) : 1;
        return <rect key={i} className={c ? "bar" : "none"} x={i * 10 + 1} y={H - hgt} width={8} height={hgt} />;
      })}
    </svg>
  );
}

// Queries per day of the month, errors stacked in red. Each bar carries its numbers as a tooltip.
export function DayChart({ usage: u }: { usage: Usage }) {
  const n = daysIn(u.month);
  const by = new Map(u.days.map((d) => [d.day, d]));
  const W = 720, H = 140, padL = 8, padB = 22, padT = 18, bw = (W - padL) / n;
  const rows = Array.from({ length: n }, (_, i) => by.get(dayKey(u.month, i)) || { queries: 0, errors: 0 });
  const max = Math.max(0, ...rows.map((r) => r.queries));

  if (!max) return <div className="muted">No queries yet this month.</div>;
  const y0 = H - padB, scale = (y0 - padT) / max;
  return (
    <svg viewBox={`0 0 ${W} ${H}`} className="chart" role="img" aria-label={`Queries per day, ${u.month}`}>
      <text x={padL} y={11} className="tick">{num(max)} max per day</text>
      <line x1={padL} x2={W} y1={y0} y2={y0} className="axis" />
      {rows.map((r, i) => {
        const x = padL + i * bw + 1, w = Math.max(1, bw - 2), hq = r.queries * scale, he = Math.min(hq, r.errors * scale);
        return (
          <g key={i}>
            <title>{`${dayKey(u.month, i)}: ${r.queries} queries` + (r.errors ? `, ${r.errors} failed` : "")}</title>
            <rect x={padL + i * bw} y={padT} width={bw} height={y0 - padT} className="hit" />
            <rect x={x} y={y0 - hq} width={w} height={hq} className="bar" />
            {he > 0 && <rect x={x} y={y0 - he} width={w} height={he} className="bar err" />}
          </g>
        );
      })}
      {[0, 6, 13, 20, n - 1].filter((i) => i < n).map((i) => (
        <text key={i} x={padL + i * bw + bw / 2} y={H - 6} className="tick" textAnchor="middle">{i + 1}</text>
      ))}
    </svg>
  );
}

// What is close to or over a plan limit, as notices for the top of a page.
export function LimitNotices({ org: o }: { org: Org }) {
  const checks: [string, number, number, string, ((n: number) => string)?][] = [
    ["Queries this month", o.usage.queries_this_month, o.limits.max_queries_per_month, "Over the allowance, queries are refused until next month (UTC)."],
    ["Storage", o.usage.storage_bytes, o.limits.max_storage_bytes, "At the limit, writes, new backups and restores are refused. Delete a database or a backup.", human],
    ["Databases", o.usage.databases, o.limits.max_databases, "Delete one or change plan to add more."],
    ["Tokens", o.usage.tokens, o.limits.max_tokens, "Revoke tokens you no longer use."],
    ["Members", o.usage.members, o.limits.max_members, ""],
  ];
  return (
    <>
      {checks.map(([label, used, max, what, show = num]) => {
        if (!max) return null;

        if (used >= max) return <Note key={label} kind="error">{`${label}: at the limit (${show(used)} of ${show(max)}). ${what}`}</Note>;

        if (used >= max * 0.8) return <Note key={label}>{`${label}: ${show(used)} of ${show(max)} used. ${what}`}</Note>;
        return null;
      })}
    </>
  );
}

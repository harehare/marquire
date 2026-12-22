import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";

export const cx = (...c: (string | false | null | undefined)[]) => c.filter(Boolean).join(" ") || undefined;

export const Badge = ({ state, children }: { state?: string; children?: ReactNode }) => <span className={cx("badge", state)}>{children ?? state}</span>;

export const PageHead = ({ title, children }: { title: ReactNode; children?: ReactNode }) => (
  <div className="page-head"><h1>{title}</h1><div className="page-actions">{children}</div></div>
);
export const BranchIcon = () => (
  <svg className="branch-icon" viewBox="0 0 12 12" aria-hidden="true"><path d="M3 1v10M9 1v2c0 3-6 2-6 5" /></svg>
);
export const BranchBadge = () => <span className="badge branch"><BranchIcon />branch</span>;

export const PageSub = ({ children }: { children: ReactNode }) => <p className="page-sub">{children}</p>;

export const Loading = () => <p className="muted loading" role="status">Loading…</p>;

export function LoadError({ error }: { error: unknown }) {
  return (
    <>
      <div className="notice error" role="alert">{error instanceof Error ? error.message : String(error)}</div>
      <p className="muted">Could not load this page.</p>
    </>
  );
}

export const Stat = ({ label, value, of }: { label: string; value: ReactNode; of?: ReactNode }) => (
  <div><div className="muted">{label}</div><div className="stat">{value}{of != null ? <small> / {of}</small> : null}</div></div>
);

export const Meter = ({ label, used, max, show = String }: { label: string; used: number; max: number; show?: (n: number) => string }) => (
  <div>
    <div className="muted">{label}</div>
    <div className="stat">{show(used)}<small> / {show(max)}</small></div>
    <div className="meter"><i style={{ width: `${Math.min(100, (used / max) * 100)}%` }} /></div>
  </div>
);

export const Note = ({ kind, children }: { kind?: "ok" | "error"; children: ReactNode }) => (
  <div className={cx("notice", kind)} role={kind === "error" ? "alert" : kind ? "status" : undefined}>{children}</div>
);

export function CopyButton({ text, className = "secondary small", label = "Copy" }: { text: string; className?: string; label?: string }) {
  const [state, setState] = useState<string | null>(null);
  const timer = useRef<number>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const copy = async () => {
    try { await navigator.clipboard.writeText(text); setState("Copied"); } catch { setState("Select and copy"); } // the clipboard needs https or localhost
    clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setState(null), 1500);
  };
  return <button className={className} type="button" onClick={copy}>{state ?? label}</button>;
}

// On a narrow screen a table with headings is shown as one block per row (see table.rows in
// app.css), so each cell carries the name of its column.
export function Table({ head, numeric, className, children }: { head?: string[]; numeric?: number[]; className?: string; children: ReactNode }) {
  const ref = useRef<HTMLTableElement>(null);
  useLayoutEffect(() => {
    const t = ref.current;

    if (!t || !head) return;
    const heads = [...t.querySelectorAll("thead th")].map((th) => th.textContent || "");

    for (const tr of t.querySelectorAll("tbody tr")) [...(tr as HTMLTableRowElement).cells].forEach((c, i) => { c.dataset.label = heads[i] || ""; });
  });
  return (
    <table ref={ref} className={cx(className, head && "rows")}>
      {head && <thead><tr>{head.map((x, i) => <th key={i} className={numeric?.includes(i) ? "num" : undefined}>{x}</th>)}</tr></thead>}
      <tbody>{children}</tbody>
    </table>
  );
}

export function useTitle(title: string) {
  useEffect(() => { document.title = title + " · Marquire"; }, [title]);
}

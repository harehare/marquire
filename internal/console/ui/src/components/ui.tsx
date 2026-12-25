import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router";
import { num } from "../lib/format";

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
    <div className="notice error" role="alert">Could not load this: {error instanceof Error ? error.message : String(error)}</div>
  );
}

const shown = (v: ReactNode) => (typeof v === "number" ? num(v) : v);

export const Stat = ({ label, value, of }: { label: string; value: ReactNode; of?: ReactNode }) => (
  <div><div className="muted">{label}</div><div className="stat"><span className="figure">{shown(value)}</span>{of != null ? <small> / {shown(of)}</small> : null}</div></div>
);

export const Meter = ({ label, used, max, show = num }: { label: string; used: number; max: number; show?: (n: number) => string }) => (
  <div>
    <div className="muted">{label}</div>
    <div className="stat"><span className="figure">{show(used)}</span><small> / {show(max)}</small></div>
    <div className="meter"><i style={{ width: `${Math.min(100, (used / max) * 100)}%` }} /></div>
  </div>
);

// One setting: what it is and does on the left, the control on the right.
export const Setting = ({ title, on, control, children }: { title: string; on?: boolean; control: ReactNode; children: ReactNode }) => (
  <div className="setting">
    <div><h3>{title}{on && <> <span className="badge active">on</span></>}</h3><div className="muted">{children}</div></div>
    <div className="setting-control">{control}</div>
  </div>
);

type TabList<T extends string> = readonly (readonly [T, string])[];

// The open tab lives in the address (#documents), so a reload or a link stays on it. The first has none.
export function useHashTab<T extends string>(tabs: TabList<T>): [T, (t: T) => void] {
  const { hash, search } = useLocation();
  const navigate = useNavigate();
  const first = tabs[0][0];
  return [tabs.find(([k]) => k === hash.slice(1))?.[0] ?? first, (t) => void navigate({ search, hash: t === first ? "" : t }, { replace: true })];
}

export function Tabs<T extends string>({ tabs, tab, onTab }: { tabs: TabList<T>; tab: T; onTab: (t: T) => void }) {
  const bar = useRef<HTMLDivElement>(null);
  // On a narrow screen the bar scrolls: keep the open tab in sight.
  useEffect(() => {
    const el = bar.current, on = el?.querySelector<HTMLElement>("[aria-selected=true]");

    if (el && on) el.scrollLeft = on.offsetLeft - (el.clientWidth - on.offsetWidth) / 2;
  }, [tab]);

  const onKeys = (e: KeyboardEvent) => {
    const step = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;

    if (!step) return;
    e.preventDefault();
    const [next] = tabs[(tabs.findIndex(([k]) => k === tab) + step + tabs.length) % tabs.length];
    onTab(next);
    document.getElementById("tab-" + next)?.focus();
  };
  return (
    <div ref={bar} className="tabs page-tabs" role="tablist" onKeyDown={onKeys}>
      {tabs.map(([k, label]) => (
        <button key={k} type="button" role="tab" id={"tab-" + k} aria-controls={"panel-" + k} aria-selected={tab === k} tabIndex={tab === k ? 0 : -1} onClick={() => onTab(k)}>{label}</button>
      ))}
    </div>
  );
}

export const Note = ({ kind, children }: { kind?: "ok" | "error"; children: ReactNode }) => (
  <div className={cx("notice", kind)} role={kind === "error" ? "alert" : kind ? "status" : undefined}>{children}</div>
);

export function CopyButton({ text, className = "secondary small", label = "Copy" }: { text: string | (() => string); className?: string; label?: string }) {
  const [state, setState] = useState<string | null>(null);
  const timer = useRef<number>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const copy = async () => {
    try { await navigator.clipboard.writeText(typeof text === "string" ? text : text()); setState("Copied"); } catch { setState("Select and copy"); } // the clipboard needs https or localhost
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
    const heads = [...t.querySelectorAll<HTMLElement>("thead th")].map((th) => th.dataset.label ?? (th.textContent || ""));

    for (const tr of t.querySelectorAll("tbody tr")) [...(tr as HTMLTableRowElement).cells].forEach((c, i) => { c.dataset.label = heads[i] || ""; });
  });
  return (
    <table ref={ref} className={cx(className, head && "rows")}>
      {head && <thead><tr>{head.map((x, i) => <th key={i} className={numeric?.includes(i) ? "num" : undefined} data-label={x === "" ? "" : undefined}>{x === "" ? <span className="visually-hidden">Actions</span> : x}</th>)}</tr></thead>}
      <tbody>{children}</tbody>
    </table>
  );
}

export function useTitle(title: string) {
  useEffect(() => { document.title = title + " · Marquire"; }, [title]);
}

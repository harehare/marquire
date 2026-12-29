import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../../api/client";
import { useDatabases } from "../../api/hooks";
import type { Check, CheckEvery, Database, List } from "../../api/types";
import { useMe } from "../../auth/session";
import { Badge, LoadError, Table } from "../../components/ui";
import { ago, fmt, num, plural } from "../../lib/format";
import { useAction } from "../../lib/hooks";
import { mayWrite } from "../../lib/roles";
import { databasePath } from "../../routes";
import { Link } from "react-router";
import { useOpenDocument } from "./open-document";
import { useSavedQueries } from "./saved-queries";

// Those that come with the service, in the order they are shown.
const BUILTIN: [string, string, string][] = [
  ["broken-links", "Broken links", "Links to documents that are not in the database"],
  ["unlinked", "Documents nothing links to", "Except an index or a README"],
  ["no-heading", "Documents without a heading", "Searches cannot say which section a match is in"],
  ["no-tags", "Documents without tags", "In their front matter"],
];
const EVERY: [CheckEvery, string][] = [["day", "Every day"], ["week", "Every week"], ["manual", "When asked"]];

const cell = (v: unknown) => (typeof v === "string" ? v : v == null ? "" : JSON.stringify(v));

function Result({ c }: { c?: Check }) {
  if (!c) return <span className="muted">Off</span>;

  if (c.state === "never_run") return <span className="muted">Not run yet</span>;
  return (
    <span title={c.run_time && fmt(c.run_time)}>
      {c.state === "passed" ? <Badge state="succeeded">Nothing found</Badge> : c.state === "found" ? <Badge state="degraded">{num(c.found)} found</Badge> : <Badge state="failed">Could not run</Badge>}
      {c.run_time && <span className="muted"> {ago(c.run_time)}</span>}
    </span>
  );
}

// What a check found, its path first: a path opens the document.
function Found({ c }: { c: Check }) {
  const { open } = useOpenDocument();
  const columns = [...new Set(c.rows.flatMap((r) => Object.keys(r)))].sort((a, b) => Number(b === "path") - Number(a === "path"));
  return (
    <div className="card" role="region" aria-label={"Found by " + c.name}>
      <h2 className="sub">{c.name}</h2>
      {c.detail && <p className="errors">{c.detail}</p>}
      {c.rows.length > 0 && (
        <Table className="grid-table" head={columns}>
          {c.rows.map((r, i) => (
            <tr key={i}>
              {columns.map((k) => <td key={k}>{k === "path" && typeof r[k] === "string" ? <button className="link mono" type="button" onClick={() => open(r[k] as string)}>{r[k]}</button> : cell(r[k])}</td>)}
            </tr>
          ))}
        </Table>
      )}
      {c.found > c.rows.length && <p className="muted">The first {num(c.rows.length)} of {num(c.found)}.</p>}
    </div>
  );
}

// Queries whose answer should be empty, run on a schedule or when asked.
export function ChecksPanel({ d, active }: { d: Database; active: boolean }) {
  const me = useMe();
  const run = useAction();
  const source = useDatabases().data?.items.find((x) => x.id === d.branch?.database_id);
  const [here, setHere] = useState<Check[] | null>(null); // of a branch, which keeps none
  const [busy, setBusy] = useState(false);
  const q = useQuery({
    queryKey: ["checks", d.id], enabled: active, queryFn: () => api<List<Check>>("GET", `/databases/${d.id}/checks`).then((r) => r.items),
    refetchInterval: (s) => (active && !d.branch && s.state.data?.some((c) => c.state === "never_run" && c.every !== "manual") ? 5_000 : false),
  });
  const saved = useSavedQueries(d.id, active && !d.branch);

  if (q.isError) return <LoadError error={q.error} />;

  if (!q.data) return null;
  const checks = here ?? q.data;
  const can = d.state === "active" && me.user.email_verified && mayWrite(d);
  const builtin = new Set(BUILTIN.map(([id]) => id));
  const rows = [
    ...BUILTIN.filter(([id]) => !d.branch || checks.some((c) => c.id === id)).map(([id, name, what]) => ({ id, name, what, c: checks.find((c) => c.id === id) })),
    ...checks.filter((c) => !builtin.has(c.id)).map((c) => ({ id: c.id, name: c.name, what: "A saved query", c })),
  ];
  const more = saved.data?.filter((s) => s.visibility === "organization" && !checks.some((c) => c.id === s.id)) ?? [];
  const bad = checks.filter((c) => c.state === "found" || c.state === "failed");

  const set = (id: string, name: string, every: string) => run(
    () => every === "" ? api("DELETE", `/databases/${d.id}/checks/${id}`) : api("PUT", `/databases/${d.id}/checks/${id}`, { every }),
    every === "" ? `${name} is no longer checked.` : every === "manual" ? `${name} is checked when you ask.` : `${name}: the first run is within a minute.`);
  const runAll = async () => {
    setBusy(true);
    await run(async () => {
      const found = (await api<List<Check>>("POST", `/databases/${d.id}/checks/run`)).items;

      if (d.branch) setHere(found);
    });
    setBusy(false);
  };

  return (
    <div>
      <p className="muted">
        A check is a query that should find nothing. {d.branch
          ? <>This branch has the checks of <Link to={databasePath(me.org.id, d.branch.database_id) + "#checks"}>{source?.name ?? "its source"}</Link>. Run them before you merge; what they find here is not kept.</>
          : "When one finds something, owners and admins get a mail, and another when it is over. Each run starts the database and counts as a few queries."}
      </p>
      {rows.length > 0 && (
        <div className="card">
          <Table head={d.branch ? ["Check", "Result"] : ["Check", "Runs", "Result"]}>
            {rows.map(({ id, name, what, c }) => (
              <tr key={id}>
                <td>{name}<div className="muted">{what}</div></td>
                {!d.branch && <td>
                  <select aria-label={"when to run: " + name} value={c?.every ?? ""} disabled={!can} onChange={(e) => void set(id, name, e.target.value)}>
                    <option value="">Off</option>
                    {EVERY.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
                  </select>
                </td>}
                <td><Result c={c} /></td>
              </tr>
            ))}
          </Table>
          <div className="toolbar wrap gap-top">
            <button className="primary" type="button" disabled={!can || busy || !checks.length} onClick={() => void runAll()}>{busy ? "Running…" : checks.length > 1 ? `Run ${plural(checks.length, "check")} now` : "Run now"}</button>
            {!d.branch && more.length > 0 && (
              <select aria-label="add a saved query as a check" value="" disabled={!can} onChange={(e) => void set(e.target.value, more.find((s) => s.id === e.target.value)!.name, "day")}>
                <option value="">Add a saved query…</option>
                {more.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
              </select>
            )}
          </div>
          {!d.branch && <p className="muted gap-top">A query that is saved and shared with the organization can be a check too: write one that finds what should not be there.</p>}
        </div>
      )}
      {!rows.length && <div className="empty">There are no checks to run. Set them up on the database this branch was made from.</div>}
      {bad.map((c) => <Found key={c.id} c={c} />)}
    </div>
  );
}

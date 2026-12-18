import { useQuery } from "@tanstack/react-query";
import { api } from "../api/client";
import { useDatabases } from "../api/hooks";
import type { Usage } from "../api/types";
import { useMe } from "../auth/session";
import { DayChart, LimitNotices } from "../components/charts";
import { LoadError, Loading, PageHead, PageSub, Stat, Table, useTitle } from "../components/ui";
import { hours, human } from "../lib/format";

export function UsagePage() {
  useTitle("Usage");
  const me = useMe();
  const usage = useQuery({ queryKey: ["usage"], queryFn: () => api<Usage>("GET", "/usage") });
  const dbs = useDatabases();

  if (usage.isError) return <LoadError error={usage.error} />;

  if (usage.isPending || dbs.isPending) return <Loading />;
  const u = usage.data, t = u.totals;
  const names = new Map(dbs.data?.items.map((d) => [d.id, d.name]));
  return (
    <div>
      <PageHead title="Usage" />
      <PageSub>Queries, data and size across your databases this month.</PageSub>
      <LimitNotices org={me.org} />
      <div>
        <h2>{u.month}</h2>
        {u.forecast?.reaches_limit_on && <div className="notice" role="status">At the pace so far, this month's {u.queries_limit.toLocaleString()} queries run out on <strong>{u.forecast.reaches_limit_on}</strong> (UTC). A quiet stretch moves that later; a burst, earlier.</div>}
        <div className="card"><DayChart usage={u} /><p className="muted gap-top">Queries per day (UTC). Red is the share that failed.</p></div>
        <div className="card grid">
          <Stat label="Queries" value={t.queries} of={u.queries_limit} />
          {u.forecast && <Stat label="Projected this month" value={u.forecast.projected_queries} />}
          <Stat label="Errors" value={t.errors} />
          <Stat label="Data returned" value={human(t.bytes_out)} />
          <Stat label="Running time" value={hours(t.running_seconds)} />
          <Stat label="Cold starts" value={t.cold_starts ?? 0} />
        </div>
        {u.databases.length ? (
          <div className="card">
            <Table head={["Database", "Size", "Documents", "Queries", "Errors", "Data", "Running", "Cold starts"]}>
              {u.databases.map((d) => (
                <tr key={d.database_id}>
                  <td>{names.get(d.database_id) || <span className="muted">{d.database_id.slice(0, 8)}… (deleted)</span>}</td>
                  <td className="mono">{d.size_bytes == null ? "—" : human(d.size_bytes)}</td>
                  <td className="mono">{d.document_count ?? "—"}</td>
                  <td className="mono">{d.queries}</td>
                  <td className="mono">{d.errors}</td>
                  <td className="mono">{human(d.bytes_out)}</td>
                  <td className="mono">{hours(d.running_seconds)}</td>
                  <td className="mono">{d.cold_starts ?? 0}</td>
                </tr>
              ))}
            </Table>
            <p className="muted">Sizes are read from running databases about once a minute; a database that has not run since it was created shows a dash. Counts reach this page within about a minute. Running time is what a database was up, so an always-on one counts all month, and a cold start is a query that waited for its database to start. Queries over the monthly allowance are refused until the next month (UTC){u.queries_refused_above && u.queries_refused_above > u.queries_limit ? `, after the ${u.queries_refused_above - u.queries_limit} your plan lets pass it` : ""}.</p>
          </div>
        ) : <div className="card empty">No queries yet this month.</div>}
      </div>
    </div>
  );
}

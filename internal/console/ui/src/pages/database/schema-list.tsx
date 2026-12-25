import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { selectObjects, selectRows } from "../../api/query";
import type { Schema } from "../../lib/sql";

// The tables are read once (one query of the allowance); the columns of one when it is opened.
export function SchemaList({ id, active, onInsert, onColumns }: { id: string; active: boolean; onInsert: (text: string) => void; onColumns: (s: Schema) => void }) {
  const [cols, setCols] = useState<Record<string, [string, string][] | string>>({});
  const tables = useQuery({
    queryKey: ["sql", id, "tables"], enabled: active, staleTime: Infinity, retry: false,
    queryFn: async () => {
      const list = (await selectObjects(id, "SHOW TABLES")).map((r) => ({ name: String(r.table ?? Object.values(r)[0]), builtIn: r.kind === "built-in" }));
      setCols({});
      return list.sort((a, b) => Number(a.builtIn) - Number(b.builtIn) || a.name.localeCompare(b.name));
    },
  });

  // mq-db takes the name of a table here only without quotes.
  const describe = async (t: string) => {
    if (Array.isArray(cols[t])) return;

    try {
      const c = (await selectRows(id, "DESCRIBE " + t)).map((r): [string, string] => [String(r[0]), String(r[1])]);
      setCols((x) => ({ ...x, [t]: c }));
      onColumns({ [t.toLowerCase()]: c });
    } catch (e) { setCols((x) => ({ ...x, [t]: e instanceof Error ? e.message : String(e) })); }
  };

  return (
    <div>
      <div className="side-top"><h2 className="sub">Tables</h2><button className="link" type="button" disabled={!active || tables.isFetching} onClick={() => void tables.refetch()}>Refresh</button></div>
      {tables.isFetching && !tables.data && <div className="muted" role="status">Loading…</div>}
      {tables.isError && <div className="muted">Could not load the tables: {tables.error.message}</div>}
      {tables.data?.map(({ name: t }) => {
        const c = cols[t];
        return (
          <div key={t} className="schema-table">
          <details onToggle={(e) => { if (e.currentTarget.open) void describe(t); }}>
            <summary><span className="visually-hidden">columns of {t}</span></summary>
            {Array.isArray(c)
              ? <ul className="plain cols">{c.map(([n, type]) => <li key={n}><button className="link item" type="button" title={"Insert " + n} onClick={() => onInsert(n)}>{n}</button> <span className="muted">{type}</span></li>)}</ul>
              : <div className="muted cols">{c ?? "Loading…"}</div>}
          </details>
          {/* Beside the summary, not in it: a button inside a button cannot be reached. */}
          <button className="link item" type="button" title={"Insert " + t} onClick={() => onInsert(t)}>{t}</button>
          </div>
        );
      })}
    </div>
  );
}

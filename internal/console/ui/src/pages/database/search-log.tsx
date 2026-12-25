import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../../api/client";
import type { Database, SearchReport } from "../../api/types";
import { useMe } from "../../auth/session";
import { LoadError, Table } from "../../components/ui";
import { useAction } from "../../lib/hooks";

// What people and assistants searched for, and what found nothing: what the documents lack. It
// is kept only where an administrator turned it on.
export function SearchLog({ d, active, save }: { d: Database; active: boolean; save: (on: boolean) => Promise<unknown> }) {
  const run = useAction();
  const me = useMe();
  const on = !!d.config?.search_log;
  const [empty, setEmpty] = useState(false);
  const q = useQuery({
    queryKey: ["searches", d.id, empty], enabled: active && on, refetchInterval: active && on ? 30000 : false,
    queryFn: () => api<SearchReport>("GET", `/databases/${d.id}/searches?empty=${empty}&limit=100`),
  });
  const items = q.data?.items;
  return (
    <section aria-label="Searches">
      <h2>Searches</h2>
      <p className="muted">{on
        ? "What is searched for here is kept for 30 days, without who searched. Turning this off deletes it."
        : "What is searched for is not kept. Keeping it shows which searches find nothing, so you know what to write."}
        {me.role === "member" && " An owner or admin turns this on or off."}</p>
      <div className="toolbar">
        <button className="secondary" type="button" disabled={d.state !== "active" || !me.user.email_verified || me.role === "member"}
          onClick={() => void run(() => save(!on), on ? "Searches are no longer kept." : "Searches are being kept.")}>
          {on ? "Stop and delete" : "Keep searches"}
        </button>
        {on && <label className="check"><input type="checkbox" checked={empty} onChange={(e) => setEmpty(e.target.checked)} />Found nothing</label>}
      </div>
      {on && q.isError && <LoadError error={q.error} />}
      {on && items && items.length === 0 && <p className="muted">No such searches in the last 7 days. They show here within a minute.</p>}
      {on && items && items.length > 0 && (
        <Table className="grid-table" head={["Search", "Times", "Found nothing"]} numeric={[1, 2]}>
          {items.map((x) => (
            <tr key={x.query}>
              <td>{x.query}</td>
              <td className="num">{x.searches.toLocaleString()}</td>
              <td className={x.empty > 0 ? "num errors" : "num none"}>{x.empty > 0 ? x.empty.toLocaleString() : "—"}</td>
            </tr>
          ))}
        </Table>
      )}
    </section>
  );
}

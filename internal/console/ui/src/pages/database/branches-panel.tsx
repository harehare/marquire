import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { api, idempotencyKey } from "../../api/client";
import { useDatabases } from "../../api/hooks";
import type { Database } from "../../api/types";
import { useMe } from "../../auth/session";
import { Badge, Table } from "../../components/ui";
import { DB_NAME_PATTERN, fmt } from "../../lib/format";
import { useAction } from "../../lib/hooks";
import { mayWrite } from "../../lib/roles";
import { databasePath, orgPath } from "../../routes";
import { MergePanel } from "./merge-panel";

const TTL_CHOICES: [number, string][] = [[3600, "1 hour"], [86400, "1 day"], [7 * 86400, "7 days"], [30 * 86400, "30 days"]];

// A branch is a copy to try things on: it takes the database as it is now and is deleted by itself.
function NewBranch({ d }: { d: Database }) {
  const run = useAction();
  const navigate = useNavigate();
  const me = useMe();
  const [name, setName] = useState("");
  const [ttl, setTtl] = useState(7 * 86400);
  return (
    <div>
      <h2>New branch</h2>
      <div className="card">
        <p className="muted">Copy {d.name} into a new database to try changes on, as it is now. {d.name} is not touched, and the branch deletes itself when its time is up.</p>
        <form className="row" onSubmit={async (ev) => {
          ev.preventDefault();

          if (await run(() => api("POST", `/databases/${d.id}/branches`, { name, ttl_seconds: ttl }, idempotencyKey()), "Branching started. The new database appears in the list while it is copied.")) navigate(orgPath(me.org.id, "/databases"));
        }}>
          <label>Name of the branch
            <input placeholder={d.name + "-preview"} required pattern={DB_NAME_PATTERN} aria-label="branch name" autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} />
          </label>
          <label>Keep it for
            <select aria-label="branch time to live" value={ttl} onChange={(e) => setTtl(Number(e.target.value))}>
              {TTL_CHOICES.map(([s, t]) => <option key={s} value={s}>{t}</option>)}
            </select>
          </label>
          <button className="primary" type="submit" disabled={d.state !== "active" || !me.user.email_verified || !mayWrite(d)}>Create branch</button>
        </form>
      </div>
    </div>
  );
}

export function BranchesPanel({ d }: { d: Database }) {
  const me = useMe();
  const list = useDatabases().data?.items.filter((x) => x.branch?.database_id === d.id) ?? [];
  return (
    <>
      {d.branch?.shares_pages && <MergePanel d={d} />}
      {list.length > 0 && (
        <div>
          <h2>Branches of {d.name}</h2>
          <div className="card">
            <Table head={["Name", "State", "Deleted on"]}>
              {list.map((b) => (
                <tr key={b.id}>
                  <td className="mono"><Link to={databasePath(me.org.id, b.id) + "#branches"}>{b.name}</Link></td>
                  <td><Badge state={b.state} /></td>
                  <td>{fmt(b.branch?.expire_time)}</td>
                </tr>
              ))}
            </Table>
          </div>
        </div>
      )}
      <NewBranch d={d} />
    </>
  );
}

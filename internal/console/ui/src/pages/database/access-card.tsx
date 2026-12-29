import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";
import { api } from "../../api/client";
import { useDatabases } from "../../api/hooks";
import type { Access, Database, List, MemberDatabaseAccess } from "../../api/types";
import { useMe } from "../../auth/session";
import { LoadError, Table } from "../../components/ui";
import { useAction } from "../../lib/hooks";
import { ACCESS } from "../../lib/roles";
import { databasePath, orgPath } from "../../routes";

const CHOICES = Object.entries(ACCESS) as [Access, string][];

// What each member may do with the database, for owners and admins. A branch has its source's.
export function MembersAccess({ d }: { d: Database }) {
  const me = useMe();
  const run = useAction();
  const source = useDatabases().data?.items.find((x) => x.id === d.branch?.database_id);
  const list = useQuery({ queryKey: ["access", d.id], queryFn: () => api<List<MemberDatabaseAccess>>("GET", `/databases/${d.id}/access`) });
  const usual = me.org.member_access ?? "write";
  const members = list.data?.items.filter((m) => m.role === "member") ?? [];

  const set = (m: MemberDatabaseAccess, to: string) => run(
    () => to === "" ? api("DELETE", `/databases/${d.id}/access/${m.user_id}`) : api("PUT", `/databases/${d.id}/access/${m.user_id}`, { access: to }),
    `${m.email}: ${ACCESS[(to || usual) as Access].toLowerCase()}.`);
  return (
    <>
      <h2>Access of members</h2>
      <div className="card">
        <p className="muted">
          Owners and admins read and change every database. Members have the <Link to={orgPath(me.org.id, "/settings/organization")}>organization's default</Link>, unless you choose otherwise here.
          {d.branch ? <> A branch follows the database it was made from: change it on <Link to={databasePath(me.org.id, d.branch.database_id) + "#settings"}>{source?.name ?? "its source"}</Link>.</> : " Branches follow this database."}
        </p>
        {list.isError && <LoadError error={list.error} />}
        {list.data && (members.length ? (
          <Table head={["Member", "Access"]}>
            {members.map((m) => (
              <tr key={m.user_id}>
                <td>{m.email}</td>
                <td>
                  <select aria-label={"access of " + m.email} value={m.own ? m.access : ""} disabled={!!d.branch || !me.user.email_verified} onChange={(e) => void set(m, e.target.value)}>
                    <option value="">Default ({ACCESS[usual].toLowerCase()})</option>
                    {CHOICES.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
                  </select>
                </td>
              </tr>
            ))}
          </Table>
        ) : <div className="empty">Everyone here is an owner or admin.</div>)}
      </div>
    </>
  );
}

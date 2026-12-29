import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";
import { api } from "../api/client";
import type { Alert, List } from "../api/types";
import { useMe } from "../auth/session";
import { fmt } from "../lib/format";
import { databasePath } from "../routes";
import { Note } from "./ui";

// The problems databases have now: every one, or those of one database. Storage running out is said
// by LimitNotices, from fresher figures.
export function AlertNotices({ database }: { database?: string }) {
  const me = useMe();
  const q = useQuery({ queryKey: ["alerts", me.org.id], refetchInterval: 60_000, queryFn: () => api<List<Alert>>("GET", "/alerts").then((r) => r.items, () => []) });
  return (
    <>
      {q.data?.filter((a) => a.database_id && (!database || a.database_id === database)).map((a) => (
        <Note key={a.kind + a.database_id + a.detail} kind="error">
          <strong>{a.title}.</strong> {a.detail} <span className="muted">Since {fmt(a.open_time)}.</span>
          {!database && <> <Link to={databasePath(me.org.id, a.database_id!) + (a.kind.startsWith("backup.") ? "#backups" : a.kind === "check.found" ? "#checks" : "")}>Open</Link></>}
        </Note>
      ))}
    </>
  );
}

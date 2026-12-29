import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useNavigate } from "react-router";
import { api, ApiError, idempotencyKey } from "../../api/client";
import type { Backup, BackupExport, BackupPolicy, Database, List } from "../../api/types";
import { sessionHeader } from "../../api/client";
import { useMe } from "../../auth/session";
import { useConfirm } from "../../components/dialog";
import { useFlash } from "../../components/flash";
import { Badge, LoadError, Table } from "../../components/ui";
import { DB_NAME_PATTERN, fmt, human } from "../../lib/format";
import { download } from "../../lib/table";
import { useAction } from "../../lib/hooks";
import { mayWrite } from "../../lib/roles";
import { orgPath } from "../../routes";

const INTERVALS: [number, string][] = [[3600, "every hour"], [6 * 3600, "every 6 hours"], [12 * 3600, "every 12 hours"], [86400, "every day"], [7 * 86400, "every week"]];

function PolicyCard({ d, pol }: { d: Database; pol: BackupPolicy }) {
  const me = useMe();
  const run = useAction();
  const [enabled, setEnabled] = useState(pol.enabled);
  const [every, setEvery] = useState(Number(pol.interval_seconds));
  const [keep, setKeep] = useState(String(pol.retain));
  const canAdmin = ["owner", "admin"].includes(me.role);
  return (
    <div>
      <h2>Scheduled backups</h2>
      <div className="card">
        <form className="row" onSubmit={(ev) => {
          ev.preventDefault();
          void run(() => api("PUT", `/databases/${d.id}/backup-policy`, { enabled, interval_seconds: every, retain: Number(keep) }), enabled ? "Scheduled backups are on." : "Scheduled backups are off.");
        }}>
          <label className="checks"><input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} />Take backups on a schedule</label>
          <label>How often
            <select aria-label="interval" value={every} onChange={(e) => setEvery(Number(e.target.value))}>
              {INTERVALS.map(([s, t]) => <option key={s} value={s}>{t}</option>)}
              {!INTERVALS.some(([s]) => s === every) && <option value={every}>every {every}s</option>}
            </select>
          </label>
          <label>Scheduled backups to keep<input type="number" min="1" required aria-label="scheduled backups to keep" value={keep} onChange={(e) => setKeep(e.target.value)} /></label>
          <button className="primary" type="submit" disabled={!canAdmin || !me.user.email_verified}>Save</button>
        </form>
        <p className="muted">Only inside your organization's maintenance window, if you set one. Manual backups are never removed by this.{pol.update_time ? ` Saved ${fmt(pol.update_time)}.` : ""}</p>
      </div>
    </div>
  );
}

function RestoreCard({ d, backup, onDone }: { d: Database; backup: string; onDone: () => void }) {
  const run = useAction();
  const navigate = useNavigate();
  const me = useMe();
  const [name, setName] = useState("");
  return (
    <div>
      <h2>Restore to a new database</h2>
      <div className="card">
        <p className="muted">{`Backup ${backup.slice(0, 8)}… becomes a new database. ${d.name} is not changed.`}</p>
        <form className="row" onSubmit={async (ev) => {
          ev.preventDefault();

          if (await run(() => api("POST", `/databases/${d.id}/restore`, { backup_id: backup, name }, idempotencyKey()), "Restore started. The new database appears in the list while it is created.")) navigate(orgPath(me.org.id, "/databases"));
        }}>
          <label>Name of the new database
            <input placeholder={d.name + "-restored"} required pattern={DB_NAME_PATTERN} aria-label="new database name" autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} />
          </label>
          <button className="primary" type="submit">Restore</button>
          <button className="secondary" type="button" onClick={onDone}>Cancel</button>
        </form>
      </div>
    </div>
  );
}

// Asks the agent for a copy of the backup, waits for it, and saves it. The file is fetched as
// this tab's session, so it cannot be a plain link.
async function downloadBackup(b: Backup) {
  let ex = await api<BackupExport>("POST", `/backups/${b.id}/export`);

  for (let i = 0; ex.state === "pending" && i < 600; i++) {
    await new Promise((r) => setTimeout(r, 1000));
    ex = await api<BackupExport>("GET", `/backups/${b.id}/export`);
  }

  if (ex.state !== "ready") throw new ApiError({ title: "Export failed", detail: ex.message || "The agent did not finish in time." }, 0);
  const res = await fetch(`/v1/backups/${b.id}/download`, { headers: sessionHeader() });

  if (!res.ok) throw new ApiError({ title: "Download failed" }, res.status);
  download(`backup-${b.id}.tar.gz`, "application/gzip", await res.blob(), 60000);
}

export function BackupsPanel({ d, restoring, onRestore }: { d: Database; restoring: string | null; onRestore: (backup: string | null) => void }) {
  const me = useMe();
  const run = useAction();
  const { say } = useFlash();
  const ask = useConfirm();
  const barred = !me.user.email_verified || !mayWrite(d);
  const pending = (list?: Backup[]) => list?.some((b) => b.state === "pending");
  const backups = useQuery({
    queryKey: ["backups", d.id], queryFn: () => api<List<Backup>>("GET", `/databases/${d.id}/backups?page_size=100`),
    refetchInterval: (q) => (pending(q.state.data?.items) ? 1500 : false),
  });
  const policy = useQuery({ queryKey: ["backup-policy", d.id], queryFn: () => api<BackupPolicy>("GET", `/databases/${d.id}/backup-policy`) });

  if (backups.isError) return <LoadError error={backups.error} />;

  if (policy.isError) return <LoadError error={policy.error} />;

  if (!backups.data || !policy.data) return null;
  const items = backups.data.items;
  return (
    <>
      <PolicyCard d={d} pol={policy.data} />
      {restoring && <RestoreCard d={d} backup={restoring} onDone={() => onRestore(null)} />}
      <h2>Backups</h2>
      <div className="card">
        <button className="primary" disabled={d.state !== "active" || barred} onClick={() => void run(() => api("POST", `/databases/${d.id}/backups`, {}, idempotencyKey()), "Backup started.")}>Back up now</button>
        {items.length ? (
          <Table className="gap-top" head={["Created", "State", "Size", ""]}>
            {items.map((b) => (
              <tr key={b.id}>
                <td>{fmt(b.create_time)}</td>
                <td><Badge state={b.state} /></td>
                <td>{b.bytes == null ? "—" : human(b.bytes)}</td>
                <td className="actions">
                  {b.state === "available" && <button className="secondary small" disabled={barred} onClick={() => onRestore(b.id)}>Restore</button>}{" "}
                  {b.state === "available" && (
                    <button className="secondary small" onClick={() => void run(async () => {
                      say("ok", "Preparing the download. Large backups take a while.");
                      await downloadBackup(b);
                      say("ok", "Downloaded. Unpack it and restore with mq-db restore --from <folder> --output store.mq-db.");
                    })}>Download</button>
                  )}{" "}
                  <button className="danger small" disabled={!mayWrite(d)} onClick={async () => {
                    if (await ask("Delete this backup?", `The backup of ${fmt(b.create_time)} is removed. This cannot be undone.`, "Delete backup")) await run(() => api("DELETE", "/backups/" + b.id), "Backup deleted.");
                  }}>Delete</button>
                </td>
              </tr>
            ))}
          </Table>
        ) : <div className="empty">No backups yet. Take one now, or on a schedule.</div>}
      </div>
    </>
  );
}

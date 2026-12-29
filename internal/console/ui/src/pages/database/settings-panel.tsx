import { useState } from "react";
import { useNavigate } from "react-router";
import { api, idempotencyKey } from "../../api/client";
import { clearHistory } from "../../api/history";
import type { Database } from "../../api/types";
import { useMe } from "../../auth/session";
import { useConfirm } from "../../components/dialog";
import { Setting } from "../../components/ui";
import { fmt } from "../../lib/format";
import { useAction } from "../../lib/hooks";
import { mayWrite } from "../../lib/roles";
import { orgPath } from "../../routes";
import { MembersAccess } from "./access-card";
import { deleteDatabase, patchDatabase } from "./actions";

type Config = NonNullable<Database["config"]>;

function useConfig(d: Database) {
  const run = useAction();
  const me = useMe();
  return { can: d.state === "active" && me.user.email_verified && mayWrite(d), admin: me.role !== "member", set: (config: Config, ok: string) => void run(() => patchDatabase(d.id, { config }), ok) };
}

// 0 keeps it running, which the plan limits.
const IDLE_CHOICES: [string, string][] = [["", "Default (5 minutes)"], ["60", "1 minute"], ["900", "15 minutes"], ["3600", "1 hour"], ["0", "Always on"]];

function Scaling({ d }: { d: Database }) {
  const { can, set } = useConfig(d);
  const now = d.config?.idle_after_s;
  const value = now === undefined || now === 300 ? "" : String(now);
  const choices = IDLE_CHOICES.some(([v]) => v === value) ? IDLE_CHOICES : [...IDLE_CHOICES, [value, `${value} seconds`] as [string, string]];
  return (
    <Setting title="Scale to zero" control={
      <select aria-label="scale to zero after" value={value} disabled={!can}
        onChange={(e) => set({ idle_after_s: Number(e.target.value === "" ? 300 : e.target.value) }, "Scaling is being changed.")}>
        {choices.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
      </select>}>
      {now === 0
        ? "Always on: the database never scales to zero, so queries never wait for it to start."
        : "A database that gets no queries for a while is stopped and costs nothing; the next query starts it, which takes a moment."}
    </Setting>
  );
}

function Replication({ d }: { d: Database }) {
  const { can, set } = useConfig(d);
  const on = !!d.config?.replicated;
  return (
    <Setting title="Replication" on={on} control={
      <button className="secondary" type="button" disabled={!can} onClick={() => set({ replicated: !on }, on ? "Replication is being turned off." : "Replication is being turned on.")}>{on ? "Stop replicating" : "Replicate"}</button>}>
      {on
        ? <>Replicated. {d.replicated_time ? "Copied up to " + fmt(d.replicated_time) + "." : "Not copied yet."}</>
        : "Kept on its host only. Replication keeps a copy elsewhere, to rebuild the database from if the host is lost."}
    </Setting>
  );
}

function SemanticSearch({ d }: { d: Database }) {
  const { can, admin, set } = useConfig(d);
  const on = !!d.config?.semantic_search;
  return (
    <Setting title="Search by meaning" on={on} control={
      <button className="secondary" type="button" disabled={!can || !admin} onClick={() => set({ semantic_search: !on }, on ? "Search by meaning is being turned off." : "Search by meaning is being turned on.")}>{on ? "Search by word only" : "Search by meaning"}</button>}>
      {on
        ? "Search goes by meaning as well as by word. The text of the documents is sent to the embeddings API of this service."
        : "Search goes by word. Turning on search by meaning sends the text of the documents to the embeddings API of this service, and its vectors take storage."}
    </Setting>
  );
}

function DocumentHistory({ d }: { d: Database }) {
  const { can, admin, set } = useConfig(d);
  const run = useAction();
  const ask = useConfirm();
  const on = !!d.config?.document_history;
  const forget = async () => {
    if (await ask("Delete the history?", `Every earlier version of the documents of ${d.name} is deleted for good, and deleted documents can no longer be restored. The documents themselves stay.`, "Delete history")) await run(() => clearHistory(d.id), "The history is deleted.");
  };
  return (
    <Setting title="Document history" on={on} control={<>
      <button className="secondary" type="button" disabled={!can || !admin} onClick={() => set({ document_history: !on }, on ? "History is no longer kept." : "History is being kept from now on.")}>{on ? "Stop keeping history" : "Keep history"}</button>
      <button className="danger" type="button" disabled={!can || !admin} onClick={() => void forget()}>Delete history…</button>
    </>}>
      {on
        ? "The newest 20 versions of each document are kept, each for 30 days after it was replaced, in this database. "
        : "Only the current documents are kept. Keeping history lets you put back one that was overwritten or deleted; it takes storage, and writes take about twice as long. "}
      If you change this database by merging branches, leave it off: some merges can then no longer be undone.
    </Setting>
  );
}

function Protection({ d }: { d: Database }) {
  const { can, admin, set } = useConfig(d);
  const on = !!d.config?.protected;
  return (
    <Setting title="Protection" on={on} control={
      <button className="secondary" type="button" disabled={!can || !admin} onClick={() => set({ protected: !on }, on ? "Protection is being turned off." : "Protection is being turned on.")}>{on ? "Unprotect" : "Protect"}</button>}>
      {on
        ? "Protected. Documents and SQL cannot change it, and it cannot be deleted. Make a branch, change that, and merge it."
        : "Open to writes. Protecting it refuses every direct write and deletion, so it only changes by merging a branch you have looked at."}
    </Setting>
  );
}

function ReviewRequirement({ d }: { d: Database }) {
  const { can, admin, set } = useConfig(d);
  const on = !!d.config?.require_review, admins = !!d.config?.review_by_admins;
  return (
    <Setting title="Review" on={on} control={<>
      <button className="secondary" type="button" disabled={!can || !admin} onClick={() => set({ require_review: !on, review_by_admins: false }, on ? "Review is no longer required." : "Review is being required.")}>{on ? "Stop requiring review" : "Require review"}</button>
      {on && <button className="secondary" type="button" disabled={!can || !admin} onClick={() => set({ require_review: true, review_by_admins: !admins }, "Who can approve is being changed.")}>{admins ? "Let any member approve" : "Only admins approve"}</button>}
    </>}>
      {on
        ? `A branch is merged here once ${admins ? "an owner or admin" : "another member"} has approved it, and nothing writes here directly.`
        : "Branches can be merged without review. Requiring it also refuses every direct write."}
    </Setting>
  );
}

// Both stop the database while they run, so they ask twice.
function Compact({ d }: { d: Database }) {
  const run = useAction();
  const [sure, setSure] = useState(false);
  return (
    <Setting title="Compact" control={!sure
      ? <button className="secondary" type="button" disabled={d.state !== "active" || !mayWrite(d)} onClick={() => setSure(true)}>Compact…</button>
      : <>
          <button type="button" className="primary" onClick={async () => {
            if (await run(() => api("POST", `/databases/${d.id}/compact`, undefined, idempotencyKey()), "Compacting started. The database is stopped until it is done.")) setSure(false);
          }}>Stop {d.name} and compact it</button>
          <button className="secondary" type="button" onClick={() => setSure(false)}>Cancel</button>
        </>}>
      After deleting a lot, the store stays as big as it was. Compacting rewrites it without the unused space and takes a new backup, which counts against this database's backups.
      {" "}{d.name} is stopped while this runs; the next query starts it.
    </Setting>
  );
}

function Detach({ d }: { d: Database }) {
  const run = useAction();
  const [sure, setSure] = useState(false);
  return (
    <Setting title="Make standalone" control={!sure
      ? <button className="secondary" type="button" disabled={d.state !== "active" || !mayWrite(d)} onClick={() => setSure(true)}>Make standalone…</button>
      : <>
          <button type="button" className="primary" onClick={async () => {
            if (await run(() => api("POST", `/databases/${d.id}/detach`, undefined, idempotencyKey()), "Started. The branch is stopped until it is done.")) setSure(false);
          }}>Stop {d.name} and make it standalone</button>
          <button className="secondary" type="button" onClick={() => setSure(false)}>Cancel</button>
        </>}>
      {d.name} reads most of its pages from its source, so it cannot be backed up or compacted, and its source cannot be compacted or deleted while it lives.
      {" "}Making it standalone copies those pages, takes a backup and keeps it: it no longer expires, and counts as a database. It is stopped while this runs.
    </Setting>
  );
}

function Delete({ d }: { d: Database }) {
  const run = useAction();
  const ask = useConfirm();
  const me = useMe();
  const navigate = useNavigate();
  const locked = !!d.config?.protected || !!d.config?.require_review;
  const remove = async () => {
    if (!(await ask(`Delete ${d.name}?`, "It stops serving now. Where this service keeps deleted databases, it can be restored from “Recently deleted” for a while; after that its data and backups are removed.", "Delete database"))) return;

    if (await run(() => deleteDatabase(d.id), `Deleting ${d.name}…`)) navigate(orgPath(me.org.id, "/databases"));
  };
  return (
    <Setting title="Delete" control={<button className="danger" type="button" aria-label={"Delete database " + d.name} disabled={d.state === "deleting" || locked || !me.user.email_verified || !mayWrite(d)} onClick={() => void remove()}>Delete database</button>}>
      {locked ? "Turn off protection and review first." : "It stops serving at once. Where this service keeps deleted databases, it can be brought back for a while from the list of databases."}
    </Setting>
  );
}

export function SettingsPanel({ d }: { d: Database }) {
  const { admin } = useConfig(d);
  return (
    <>
      {!admin && <p className="muted">Search by meaning, document history, protection and review are changed by an owner or admin.</p>}
      <h2>Serving</h2>
      <div className="card settings"><Scaling d={d} /><Replication d={d} /><SemanticSearch d={d} /><DocumentHistory d={d} /></div>
      <h2>Who may change it</h2>
      <div className="card settings"><Protection d={d} /><ReviewRequirement d={d} /></div>
      {admin && <MembersAccess d={d} />}
      <h2>Maintenance</h2>
      <div className="card settings">{d.branch?.shares_pages ? <Detach d={d} /> : <Compact d={d} />}<Delete d={d} /></div>
    </>
  );
}

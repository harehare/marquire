import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api, idempotencyKey } from "../../api/client";
import type { Database } from "../../api/types";
import { useAction } from "../../lib/hooks";
import { mayWrite } from "../../lib/roles";
import { useMe } from "../../auth/session";
import { diffDatabases, diffIsEmpty, type Diff } from "../../lib/diff";
import { diffDocument, hunks } from "../../lib/docdiff";
import { ReviewPanel, useReview } from "./review-panel";

interface Operation { id: string; state: string; error?: { detail?: string } }

// Asks for an operation and waits for it, so that what went wrong (a merge that conflicts lists the
// documents) is shown, not just that it was started.
async function run(path: string, body?: unknown): Promise<void> {
  let op = await api<Operation>("POST", path, body, idempotencyKey());
  const give_up = Date.now() + 5 * 60_000;

  while (op.state !== "succeeded") {
    if (op.state === "failed" || op.state === "cancelled") throw new Error(op.error?.detail || `The operation ${op.state}.`);

    if (Date.now() > give_up) throw new Error("This is taking long. It goes on in the background; look at the branch's page again later.");
    await new Promise((r) => setTimeout(r, 700));
    op = await api<Operation>("GET", `/operations/${op.id}`);
  }
}

const SHOWN = 12; // paths listed under each heading

// One document's changes, read when they are asked for.
function Changes({ source, branch, path }: { source: string; branch: string; path: string }) {
  const q = useQuery({ queryKey: ["document-diff", source, branch, path], queryFn: () => diffDocument(source, branch, path), staleTime: 0, gcTime: 0, retry: false });

  if (q.isPending) return <p className="muted" role="status">Reading the document…</p>;

  if (q.isError) return <p className="muted">Could not read the document ({q.error.message}).</p>;
  const lines = [...hunks(q.data.lines), ...q.data.links];

  if (!lines.length) return <p className="muted">It differs in something that is not shown as text.</p>;
  return (
    <pre className="mono patch" tabIndex={0} aria-label={`changes in ${path}`}>
      {lines.map((l, i) => l ? <span key={i} className={l.op === "+" ? "add" : l.op === "-" ? "del" : undefined}>{l.op + l.text + "\n"}</span> : <span key={i} className="muted">{"…\n"}</span>)}
    </pre>
  );
}

type Row = Diff["added"][number];

function Paths({ sign, rows, what, source, branch }: { sign: string; rows: Row[]; what: (r: Row) => string; source: string; branch: string }) {
  const [open, setOpen] = useState<string[]>([]);
  return (
    <>
      {rows.slice(0, SHOWN).map((r) => {
        const shown = open.includes(r.path);
        return (
          <li key={sign + r.path}>
            <span className="mono">{sign} {r.path}</span> <span className="muted">{what(r)}</span>{" "}
            <button type="button" className="link" aria-expanded={shown} aria-label={`${shown ? "hide" : "show"} changes in ${r.path}`}
              onClick={() => setOpen(shown ? open.filter((p) => p !== r.path) : [...open, r.path])}>{shown ? "Hide changes" : "Show changes"}</button>
            {shown && <Changes source={source} branch={branch} path={r.path} />}
          </li>
        );
      })}
      {rows.length > SHOWN && <li className="muted">… and {rows.length - SHOWN} more</li>}
    </>
  );
}

// What differs between the source and the branch, read just before the person decides. A merge
// publishes the branch's side of it; a reset throws it away (and takes what the source changed since).
function Preview({ source, branch, verb, revision = 0 }: { source: string; branch: string; verb: string; revision?: number }) {
  const q = useQuery({ queryKey: ["branch-diff", source, branch, revision], queryFn: () => diffDatabases(source, branch), staleTime: 0, gcTime: 0, retry: false });

  if (q.isPending) return <p className="muted" role="status">Comparing the documents…</p>;

  if (q.isError) return <p className="muted">Could not compare the documents ({q.error.message}); you can still go on.</p>;
  const d = q.data;

  if (diffIsEmpty(d)) return <p className="muted">The source and the branch hold the same documents, so {verb} changes nothing in them.</p>;
  return (
    <div className="diff" aria-label="what differs">
      <p className="muted">{d.added.length} only in the branch, {d.removed.length} only in the source, {d.changed.length} differ, {d.unchanged} the same. Documents only; it counts as two queries.</p>
      <ul className="plain">
        <Paths source={source} branch={branch} sign="+" rows={d.added} what={(r) => `${r.after} blocks`} />
        <Paths source={source} branch={branch} sign="-" rows={d.removed} what={(r) => `${r.before} blocks`} />
        <Paths source={source} branch={branch} sign="~" rows={d.changed} what={(r) => `${r.changed} of ${Math.max(r.before, r.after)} blocks differ`} />
      </ul>
    </div>
  );
}

// Publishing a branch's changes on the database it was made from, and taking the branch back to it.
// Only a branch that shares its source's pages can: a detached one has nothing to merge by.
export function MergePanel({ d }: { d: Database }) {
  const act = useAction();
  const me = useMe();
  const [asking, setAsking] = useState<"" | "merge" | "reset" | "fork" | "revert">("");
  const can = d.state === "active" && me.user.email_verified && mayWrite(d);
  const review = useReview(d.id).data;
  const source = useQuery({
    queryKey: ["database", d.branch?.database_id], enabled: !!d.branch, retry: false,
    queryFn: () => api<Database>("GET", `/databases/${d.branch!.database_id}`),
  }).data;
  // A source that requires review takes an unapproved branch only past it, by an owner or admin.
  const gated = !!source?.config?.require_review && !review?.approved;
  const bypass = gated && me.role !== "member";
  const go = async (path: string, body: unknown, ok: string) => {
    if (await act(() => run(path, body), ok)) setAsking("");
  };
  return (
    <div>
      <h2>Merge and reset</h2>
      {d.branch && <ReviewPanel d={d} preview={(revision) => <Preview source={d.branch!.database_id} branch={d.id} verb="merging" revision={revision} />} />}
      <div className="card">
        <p className="muted">
          <b>Merge</b> publishes what {d.name} changed on the database it was made from, by document path: what the source changed on its own is kept.
          If the same document was changed differently on both sides, nothing is merged and the documents are listed.
          <b> Reset</b> throws {d.name}'s changes away and takes it back to its source. The source and {d.name} are stopped while a merge runs, and {d.name} while a reset does.
        </p>
        {asking === ""
          ? <div className="toolbar wrap">
              <button className="primary" type="button" disabled={!can} onClick={() => setAsking("merge")}>Merge into source…</button>
              <button className="secondary" type="button" disabled={!can} onClick={() => setAsking("reset")}>Reset to source…</button>
              <button className="secondary" type="button" disabled={!can} onClick={() => setAsking("fork")}>Reset to where it was cut…</button>
              <button className="secondary" type="button" disabled={!can} onClick={() => setAsking("revert")}>Undo last merge…</button>
            </div>
          : <div>
            {asking === "revert" && <p className="muted">Takes back what {d.name}'s newest merge changed on the source, and keeps what the source changed since. If a document the merge changed was changed again, nothing is undone.</p>}
            {d.branch && asking !== "revert" && <Preview source={d.branch.database_id} branch={d.id} verb={asking === "merge" ? "merging" : "resetting"} />}
            <div className="row">
              {asking === "merge" && gated && <span className="muted">{source?.name} requires review: this branch is not approved.</span>}
              {asking === "merge" && (!gated || bypass) && <button type="button" className="primary" onClick={() => void go(`/databases/${d.id}/merge`, bypass ? { bypass_review: true } : undefined, "Merged. The branch is as it was: reset it to take what the source holds now.")}>{bypass ? "Merge without review" : "Stop both and merge"}</button>}
              {asking === "reset" && <button type="button" className="primary" onClick={() => void go(`/databases/${d.id}/reset`, { to_fork: false }, "The branch is back to its source.")}>Discard {d.name}'s changes</button>}
              {asking === "fork" && <button type="button" className="primary" onClick={() => void go(`/databases/${d.id}/reset`, { to_fork: true }, "The branch is back to where it was cut.")}>Discard {d.name}'s changes</button>}
              {asking === "revert" && <button type="button" className="primary" onClick={() => void go(`/databases/${d.id}/revert-merge`, undefined, "The merge is undone on the source.")}>Stop both and undo the merge</button>}
              <button className="secondary" type="button" onClick={() => setAsking("")}>Cancel</button>
            </div></div>}
      </div>
    </div>
  );
}

import { useState } from "react";
import { api, idempotencyKey } from "../../api/client";
import type { Database } from "../../api/types";
import { useAction } from "../../lib/hooks";
import { useMe } from "../../auth/session";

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

// Publishing a branch's changes on the database it was made from, and taking the branch back to it.
// Only a branch that shares its source's pages can: one made from a copy has nothing to merge by.
export function MergePanel({ d }: { d: Database }) {
  const act = useAction();
  const me = useMe();
  const [asking, setAsking] = useState<"" | "merge" | "reset" | "fork">("");
  const can = d.state === "active" && me.user.email_verified;
  const go = async (path: string, body: unknown, ok: string) => {
    if (await act(() => run(path, body), ok)) setAsking("");
  };
  return (
    <div>
      <h2>Merge and reset</h2>
      <div className="card">
        <p className="muted">
          <b>Merge</b> publishes what {d.name} changed on the database it was made from, by document path: what the source changed on its own is kept.
          If the same document was changed differently on both sides, nothing is merged and the documents are listed.
          <b> Reset</b> throws {d.name}'s changes away and takes it back to its source. The source and {d.name} are stopped while a merge runs, and {d.name} while a reset does.
        </p>
        {asking === ""
          ? <div className="toolbar wrap">
              <button className="primary" type="button" disabled={!can} onClick={() => setAsking("merge")}>Merge into source…</button>
              <button type="button" disabled={!can} onClick={() => setAsking("reset")}>Reset to source…</button>
              <button type="button" disabled={!can} onClick={() => setAsking("fork")}>Reset to where it was cut…</button>
            </div>
          : <div className="row">
              {asking === "merge" && <button type="button" className="primary" onClick={() => void go(`/databases/${d.id}/merge`, undefined, "Merged. The branch is as it was: reset it to take what the source holds now.")}>Stop both and merge</button>}
              {asking === "reset" && <button type="button" className="primary" onClick={() => void go(`/databases/${d.id}/reset`, { to_fork: false }, "The branch is back to its source.")}>Discard {d.name}'s changes</button>}
              {asking === "fork" && <button type="button" className="primary" onClick={() => void go(`/databases/${d.id}/reset`, { to_fork: true }, "The branch is back to where it was cut.")}>Discard {d.name}'s changes</button>}
              <button type="button" onClick={() => setAsking("")}>Cancel</button>
            </div>}
      </div>
    </div>
  );
}

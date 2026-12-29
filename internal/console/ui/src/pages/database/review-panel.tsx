import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../../api/client";
import type { Database } from "../../api/types";
import { useAction } from "../../lib/hooks";
import { mayWrite } from "../../lib/roles";
import { useMe } from "../../auth/session";

export interface Review { branch_id: string; title: string; requested_by: string; revision: number; approved: boolean; approved_by?: string; changed_by: string[]; merging: boolean }

// The branch's open review, if there is one. Asked for as a list, which is empty where there is none.
export function useReview(branch: string) {
  return useQuery({
    queryKey: ["review", branch], staleTime: 0, retry: false,
    queryFn: async () => (await api<{ items: Review[] }>("GET", "/reviews")).items.find((r) => r.branch_id === branch) ?? null,
  });
}

// Asking for a branch to be looked at, and approving it. The approval names the revision the
// reviewer was shown, so a write made while they looked is not approved unseen.
export function ReviewPanel({ d, preview }: { d: Database; preview: (revision: number) => React.ReactNode }) {
  const act = useAction();
  const me = useMe();
  const client = useQueryClient();
  const q = useReview(d.id);
  const can = d.state === "active" && me.user.email_verified && mayWrite(d);
  const go = async (method: "POST" | "DELETE", path: string, body: unknown, ok: string) => {
    await act(() => api(method, `/databases/${d.id}/review${path}`, body), ok);
    await client.invalidateQueries({ queryKey: ["review", d.id] });
  };
  const r = q.data;
  const own = !!r && (r.requested_by === me.user.email || r.changed_by.includes(me.user.email));

  if (q.isPending || q.isError) return null;
  return (
    <div className="card" aria-label="review">
      {r
        ? <>
          <p>{r.approved ? <><b>Approved</b> by {r.approved_by}.</> : <><b>Waiting for review.</b></>} Asked for by {r.requested_by}{r.title && `: ${r.title}`}.
            {" "}While this is open, SQL on {d.name} can only read, and changing a document takes the approval back.</p>
          {r.changed_by.length > 0 && <p className="muted">Changed by {r.changed_by.join(", ")}.</p>}
          {!r.approved && own && <p className="muted">Someone who neither asked for it nor changed {d.name} has to approve it.</p>}
          {!r.approved && !own && <>
            {preview(r.revision)}
            <button type="button" className="primary" disabled={!can} onClick={() => void go("POST", "/approve", { revision: r.revision }, "Approved.")}>Approve what is shown</button>{" "}
          </>}
          <button type="button" className="secondary" disabled={!can} onClick={() => void go("DELETE", "", undefined, "The review is closed.")}>Close review</button>
        </>
        : <>
          <p className="muted">Ask another member to look at {d.name} before it is merged. A source can require it.</p>
          <button type="button" className="secondary" disabled={!can} onClick={() => void go("POST", "", {}, "Review asked for.")}>Request review</button>
        </>}
    </div>
  );
}

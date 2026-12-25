import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { api } from "../api/client";
import type { InvitationPreview, OrgSummary } from "../api/types";
import { useMe, useSession } from "../auth/session";
import { Loading, Note, PageHead, useTitle } from "../components/ui";
import { fmt } from "../lib/format";
import { useAction } from "../lib/hooks";
import { returnTo } from "../lib/return-to";
import { aRole, ROLE_HELP } from "../lib/roles";
import { orgPath } from "../routes";

export const useInvitation = (token: string) => useQuery({
  queryKey: ["invitation", token], enabled: !!token, retry: false, staleTime: Infinity,
  queryFn: () => api<InvitationPreview>("POST", "/invitations/preview", { token }),
});

// Where the link in an invitation mail leads: /invite#TOKEN.
export function InvitePage() {
  useTitle("Invitation");
  const me = useMe();
  const run = useAction();
  const navigate = useNavigate();
  const { switchOrg, logout } = useSession();
  const token = useLocation().hash.slice(1);
  const [typed, setTyped] = useState("");
  const inv = useInvitation(token);

  if (!token || inv.isError) {
    return (
      <div>
        <PageHead title="Join an organization" />
        {inv.isError && <Note kind="error">{inv.error.message}. If it is too old, ask for a new one.</Note>}
        <div className="card">
          <form className="row" onSubmit={(ev) => { ev.preventDefault(); navigate("/invite#" + encodeURIComponent(typed.trim()), { replace: true }); }}>
            <label>Invitation token<input required autoComplete="off" spellCheck={false} aria-label="invitation token" value={typed} onChange={(e) => setTyped(e.target.value)} /></label>
            <button className="primary" type="submit">Continue</button>
          </form>
        </div>
      </div>
    );
  }

  if (!inv.data) return <Loading />;
  const i = inv.data;
  const other = i.email !== me.user.email;
  const join = () => run(async () => {
    const o = await api<OrgSummary>("POST", "/invitations/accept", { token });
    await switchOrg(o);
    navigate(orgPath(o.id, "/databases"), { replace: true });
  }, `You joined ${i.org_name}.`);
  return (
    <div>
      <PageHead title={`Join ${i.org_name}`} />
      <div className="card">
        <p>{i.invited_by ? <><strong>{i.invited_by}</strong> invited you</> : "You are invited"} to <strong>{i.org_name}</strong> as {aRole(i.role)}.</p>
        <p className="muted">{ROLE_HELP[i.role]}</p>
        <p className="muted">Open until {fmt(i.expire_time)}. Your other organizations stay as they are.</p>
        {other && <Note kind="error">This invitation was sent to {i.email}. You are signed in as {me.user.email}.</Note>}
        {!other && !me.user.email_verified && <Note>Confirm your email above first.</Note>}
        <div className="toolbar gap-top">
          {other
            ? <button className="primary" type="button" onClick={() => { returnTo.remember("/invite#" + token); void logout(); }}>Use another account</button>
            : <button className="primary" type="button" disabled={!me.user.email_verified} onClick={() => void join()}>Join {i.org_name}</button>}
          <Link className="btn secondary" to="/databases">Not now</Link>
        </div>
      </div>
    </div>
  );
}

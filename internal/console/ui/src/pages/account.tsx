import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api/client";
import type { Grant, Identity, List, Notifications, OrgSummary, Session } from "../api/types";
import { useMe, useSession } from "../auth/session";
import { useConfirm } from "../components/dialog";
import { useFlash } from "../components/flash";
import { QrImage } from "../components/qr";
import { Badge, LoadError, Loading, PageHead, PageSub, Table, useTitle } from "../components/ui";
import { device, fmt, plural } from "../lib/format";
import { useAction } from "../lib/hooks";

function PasswordCard() {
  const run = useAction();
  const [cur, setCur] = useState("");
  const [next, setNext] = useState("");
  return (
    <div className="card">
      <form className="row" onSubmit={async (ev) => {
        ev.preventDefault();

        if (await run(() => api("POST", "/me/password", { current_password: cur, new_password: next }), "Password changed. Your other sessions were signed out.")) { setCur(""); setNext(""); }
      }}>
        <label>Current password<input type="password" required autoComplete="current-password" value={cur} onChange={(e) => setCur(e.target.value)} /></label>
        <label>New password (12 characters or more)<input type="password" required minLength={12} autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} /></label>
        <button className="secondary" type="submit">Change password</button>
      </form>
    </div>
  );
}

// An invitation mail holds a token. Accepting it needs a confirmed address, the one invited.
function JoinCard() {
  const me = useMe();
  const run = useAction();
  const { switchOrg } = useSession();
  const [token, setToken] = useState("");
  return (
    <div className="card">
      <form className="row" onSubmit={(ev) => {
        ev.preventDefault();
        void run(async () => {
          const o = await api<OrgSummary>("POST", "/invitations/accept", { token: token.trim() });
          await switchOrg(o);
        });
      }}>
        <label>Invitation token<input required autoComplete="off" spellCheck={false} aria-label="invitation token" value={token} onChange={(e) => setToken(e.target.value)} /></label>
        <button className="primary" disabled={!me.user.email_verified} type="submit">Join</button>
      </form>
    </div>
  );
}

const TOPICS: [keyof Notifications, string, string][] = [
  ["usage", "Usage", "Queries or storage near or at the limit of the plan"],
  ["backups", "Backups", "A backup that failed or was skipped, and when backups work again"],
  ["databases", "Databases", "A database that cannot start or runs again, and the end of a compaction or a detach"],
];

function NotificationsCard() {
  const run = useAction();
  const q = useQuery({ queryKey: ["notifications"], queryFn: () => api<Notifications>("GET", "/me/notifications") });

  if (q.isError) return <LoadError error={q.error} />;

  if (!q.data) return <Loading />;
  const now = q.data;
  return (
    <div className="card">
      <p className="muted">Sent to you for the organizations you own or administer. Mail about your account, such as a new sign-in, is always sent.</p>
      {TOPICS.map(([k, label, what]) => (
        <label className="check gap-top" key={k}>
          <input type="checkbox" checked={now[k]} onChange={(e) => void run(() => api("PUT", "/me/notifications", { ...now, [k]: e.target.checked }), e.target.checked ? `You get mail about ${label.toLowerCase()}.` : `No more mail about ${label.toLowerCase()}.`)} />
          <span>{label}<span className="muted"> · {what}</span></span>
        </label>
      ))}
    </div>
  );
}

// Deleting the account cannot be undone, so the address has to be typed again. The server asks
// for the password (and an MFA code) whatever this form sends.
function DeleteAccountCard() {
  const me = useMe();
  const run = useAction();
  const { logout } = useSession();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  return (
    <div className="card">
      <p className="muted">Removes your account, your tokens and sessions, and the organizations only you belong to, including their backups. Delete their databases first. This cannot be undone.</p>
      <form className="row" onSubmit={(ev) => {
        ev.preventDefault();
        const body: Record<string, string> = { confirm_email: email.trim() };

        if (password) body.password = password;

        if (me.mfa_enabled) body.code = code.trim();
        void run(async () => { await api("POST", "/me/delete", body); await logout(); }, "Your account was deleted.");
      }}>
        <label>Type your email address<input type="email" required autoComplete="off" value={email} onChange={(e) => setEmail(e.target.value)} /></label>
        <label>Password (leave empty if you only sign in with a provider)<input type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} /></label>
        {me.mfa_enabled && <label>Authentication code<input required autoComplete="one-time-code" value={code} onChange={(e) => setCode(e.target.value)} /></label>}
        <button className="danger" type="submit">Delete account</button>
      </form>
    </div>
  );
}

// Where this account is signed in. Anything unfamiliar can be ended here.
function SessionsCard({ items }: { items: Session[] }) {
  const run = useAction();
  const { say } = useFlash();
  const ask = useConfirm();
  const others = items.filter((s) => !s.current);
  return (
    <div className="card">
      <p className="muted">Browsers and tools signed in to your account. If you do not recognize one, sign it out and change your password.</p>
      {items.length ? (
        <Table head={["Device", "Address", "Signed in", "Last used", ""]}>
          {items.map((s) => (
            <tr key={s.id}>
              <td title={s.user_agent}>{device(s.user_agent)}{s.current ? <>{" "}<span className="badge active">this session</span></> : null}</td>
              <td className="mono">{s.last_used_ip || s.ip || "—"}</td>
              <td className="muted">{fmt(s.create_time)}</td>
              <td className="muted">{fmt(s.last_used_time)}</td>
              <td className="actions">
                {s.current ? null : (
                  <button className="danger" onClick={async () => {
                    if (!(await ask("Sign out this session?", `${device(s.user_agent)} is signed out at once.`, "Sign out"))) return;
                    await run(() => api("DELETE", "/sessions/" + s.id), "Session signed out.");
                  }}>Sign out</button>
                )}
              </td>
            </tr>
          ))}
        </Table>
      ) : <div className="empty">No sessions.</div>}
      {others.length > 0 && (
        <div className="toolbar gap-top">
          <button className="secondary" onClick={async () => {
            if (!(await ask("Sign out every other session?", `${plural(others.length, "session")} will be signed out. This one stays. API tokens are not affected.`, "Sign out others"))) return;
            await run(async () => {
              const r = await api<{ revoked: number }>("POST", "/sessions/revoke-others");
              say("ok", `${plural(r.revoked, "session")} signed out.`);
            });
          }}>Sign out all other sessions</button>
        </div>
      )}
    </div>
  );
}

// Applications allowed to use the documents, such as an assistant connected over MCP.
function GrantsCard({ items }: { items: Grant[] }) {
  const run = useAction();
  const ask = useConfirm();

  if (!items.length) return <div className="card"><div className="empty">No applications are connected.</div></div>;
  return (
    <div className="card">
      <Table head={["Application", "Access", "Databases", "Allowed", "Last used", ""]}>
        {items.map((g) => (
          <tr key={g.id}>
            <td>{g.client_name}</td>
            <td className="muted">{g.scopes.includes("db:write") ? "read and write" : "read"}</td>
            <td className="muted">{g.database_ids.length ? plural(g.database_ids.length, "database") : "all"}</td>
            <td className="muted">{fmt(g.create_time)}</td>
            <td className="muted">{fmt(g.last_use_time)}</td>
            <td className="actions">
              <button className="danger" onClick={async () => {
                if (!(await ask("Disconnect this application?", `${g.client_name} loses access at once.`, "Disconnect"))) return;
                await run(() => api("DELETE", "/grants/" + g.id), "Application disconnected.");
              }}>Disconnect</button>
            </td>
          </tr>
        ))}
      </Table>
    </div>
  );
}

// The providers this account can sign in with, and links for the ones it cannot yet.
function ProvidersCard({ identities }: { identities: Identity[] }) {
  const me = useMe();
  const run = useAction();
  const ask = useConfirm();
  const { providers } = useSession();
  const by = new Map(identities.map((i) => [i.provider, i]));
  // The organization's own provider is listed beside the shared ones when it has one.
  const list = me.sso_configured ? [...providers, { id: "oidc:" + me.org.id, name: `Single sign-on (${me.org.name})` }] : providers;
  const route = (id: string) => id.startsWith("oidc:") ? `/sso/${id.slice(5)}` : `/oauth/${id}`;
  return (
    <div className="card">
      <p className="muted">Sign in with an account you already have. Your password keeps working{me.sso_required ? ", except in organizations that require single sign-on" : ""}.</p>
      <table>
        <tbody>
          {list.map((p) => {
            const i = by.get(p.id);
            return (
              <tr key={p.id}>
                <td>{p.name}</td>
                <td className="muted">{i ? `Linked${i.email ? " as " + i.email : ""}` : "Not linked"}</td>
                <td className="actions">
                  {i ? (
                    <button className="danger" onClick={async () => {
                      if (!(await ask(`Unlink ${p.name}?`, `You can no longer sign in with ${p.name}.`, "Unlink"))) return;
                      await run(() => api("DELETE", `${route(p.id)}/link`), `${p.name} unlinked.`);
                    }}>Unlink</button>
                  ) : (
                    <button className="secondary" disabled={!me.user.email_verified} onClick={() => void run(async () => { location.assign((await api<{ url: string }>("POST", `${route(p.id)}/link`)).url); })}>Link</button>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function RecoveryCodes({ codes }: { codes: string[] }) {
  return (
    <div className="notice">
      Recovery codes. Each works once. Store them somewhere safe; they are shown only now.
      <div className="codes secret">{codes.map((c) => <div key={c}>{c}</div>)}</div>
    </div>
  );
}

// Multi-factor authentication: off, being set up (a QR code to scan), or on.
export function MfaSection() {
  const me = useMe();
  const run = useAction();
  const [setup, setSetup] = useState<{ secret: string; otpauth_uri: string } | null>(null);
  const [codes, setCodes] = useState<string[] | null>(null);
  const [code, setCode] = useState("");
  const [password, setPassword] = useState("");
  const [regen, setRegen] = useState("");
  let body;

  if (me.mfa_enabled) {
    body = (
      <div>
        <div className="card">
          <p><span className="badge active">enabled</span> Logging in needs a code from your authenticator app.</p>
          <form className="row" onSubmit={(ev) => {
            ev.preventDefault();
            void run(async () => { setCodes((await api<{ recovery_codes: string[] }>("POST", "/mfa/recovery-codes/regenerate", { code: regen })).recovery_codes); setRegen(""); });
          }}>
            <label>Authentication code<input required autoComplete="one-time-code" value={regen} onChange={(e) => setRegen(e.target.value)} /></label>
            <button className="secondary" type="submit">New recovery codes</button>
          </form>
        </div>
        <div className="card">
          <h3>Turn off</h3>
          <form className="row" onSubmit={(ev) => { ev.preventDefault(); void run(() => api("POST", "/mfa/totp/disable", { code, password }), "MFA turned off."); }}>
            <label>Password<input type="password" required autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} /></label>
            <label>Authentication code<input required autoComplete="one-time-code" value={code} onChange={(e) => setCode(e.target.value)} /></label>
            <button className="danger" type="submit">Turn off MFA</button>
          </form>
        </div>
      </div>
    );
  } else if (setup) {
    body = (
      <div className="card">
        <h3>Add to your authenticator app</h3>
        <p className="muted">Scan the code with your authenticator app. If you cannot scan it, enter the secret (time-based, 6 digits) or open the link on a device that has an app.</p>
        <QrImage text={setup.otpauth_uri} />
        <code className="secret">{setup.secret}</code>
        <code className="secret">{setup.otpauth_uri}</code>
        <form className="row" onSubmit={(ev) => {
          ev.preventDefault();
          void run(async () => { setCodes((await api<{ recovery_codes: string[] }>("POST", "/mfa/totp/confirm", { code })).recovery_codes); setSetup(null); });
        }}>
          <label>6-digit code<input required autoComplete="one-time-code" value={code} onChange={(e) => setCode(e.target.value)} /></label>
          <button className="primary" type="submit">Turn on</button>
        </form>
      </div>
    );
  } else {
    body = (
      <div className="card">
        <p>Multi-factor authentication is off.</p>
        <button className="primary" onClick={() => void run(async () => { setSetup(await api("POST", "/mfa/totp/setup")); })}>Set up MFA</button>
      </div>
    );
  }
  return <>{codes && <RecoveryCodes codes={codes} />}{body}</>;
}

export function AccountPage() {
  useTitle("Account");
  const me = useMe();
  const { providers } = useSession();
  const sessions = useQuery({ queryKey: ["sessions"], queryFn: () => api<List<Session>>("GET", "/sessions") });
  const identities = useQuery({ queryKey: ["identities"], queryFn: () => api<List<Identity>>("GET", "/oauth/identities"), enabled: providers.length > 0 || !!me.sso_configured });

  const grants = useQuery({ queryKey: ["grants"], queryFn: () => api<List<Grant>>("GET", "/grants") });

  if (sessions.isError) return <LoadError error={sessions.error} />;

  if (!sessions.data || ((providers.length > 0 || me.sso_configured) && !identities.data)) return <Loading />;
  return (
    <div>
      <PageHead title="Account" />
      <PageSub>Your sign-in and its security.</PageSub>
      <div className="card grid meta">
        <div><div className="muted">Email</div>{me.user.email} <Badge state={me.user.email_verified ? "active" : ""}>{me.user.email_verified ? "confirmed" : "not confirmed"}</Badge></div>
        <div><div className="muted">Organization</div>{me.org.name}</div>
        <div><div className="muted">Role</div>{me.role}</div>
      </div>
      <h2>Password</h2>
      <PasswordCard />
      {(providers.length > 0 || me.sso_configured) && <><h2>Sign-in providers</h2><ProvidersCard identities={identities.data?.items ?? []} /></>}
      <h2>Sessions</h2>
      <SessionsCard items={sessions.data.items} />
      <h2>Connected applications</h2>
      {grants.data ? <GrantsCard items={grants.data.items} /> : grants.isError ? <LoadError error={grants.error} /> : <Loading />}
      <h2>Email notifications</h2>
      <NotificationsCard />
      <h2>Join an organization</h2>
      <JoinCard />
      <h2>Multi-factor authentication</h2>
      <MfaSection />
      <h2>Delete account</h2>
      <DeleteAccountCard />
    </div>
  );
}

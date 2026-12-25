import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Link, Navigate, useNavigate } from "react-router";
import { api, ApiError } from "../api/client";
import type { TokenResult } from "../api/types";
import { AuthFrame, SiteFooter, StatusLink } from "../components/chrome";
import { useFlash } from "../components/flash";
import { Note, useTitle } from "../components/ui";
import { returnTo } from "../lib/return-to";
import { aRole } from "../lib/roles";
import { useInvitation } from "../pages/invite";
import { useSession } from "./session";

function Field({ label, children }: { label: string; children: ReactNode }) {
  return <label>{label}{children}</label>;
}

// An organization's own provider: its sign-in page is /login?sso_org=ID, and the address of it is
// on the organization's page. This is for a person who was told the ID.
function OrgSignIn() {
  const [open, setOpen] = useState(false);
  const [org, setOrg] = useState("");

  if (!open) return <p className="muted"><button type="button" className="link" onClick={() => setOpen(true)}>Single sign-on…</button></p>;
  return (
    <form onSubmit={(ev) => { ev.preventDefault(); location.assign(`/v1/sso/${encodeURIComponent(org.trim())}/start`); }}>
      <Field label="Organization ID">
        <input name="sso_org" required autoFocus pattern="[0-9a-fA-F\-]{36}" placeholder="01234567-89ab-7def-8123-456789abcdef" value={org} onChange={(e) => setOrg(e.target.value)} />
      </Field>
      <button className="secondary" type="submit">Continue with single sign-on</button>
    </form>
  );
}

// Signing in and up. A provider sign-in leaves the page and comes back to /login?sso=CODE.
export function AuthScreen({ mode }: { mode: "login" | "signup" }) {
  const { providers, signIn, token } = useSession();
  const { say, fail } = useFlash();
  const navigate = useNavigate();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [org, setOrg] = useState("");
  const [mfa, setMfa] = useState("");
  const [needMfa, setNeedMfa] = useState(false);
  const [busy, setBusy] = useState(false);
  const invited = useInvitation(token ? "" : returnTo.invitation()).data;
  useEffect(() => { if (invited) setEmail((e) => e || invited.email); }, [invited]);
  useTitle(mode === "signup" ? "Sign up" : "Log in");

  if (token) return <Navigate to="/databases" replace />;

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true);
    const body: Record<string, string> = { email, password };
    try {
      let res: { token: TokenResult };
      let unused = "";

      if (mode === "signup") {
        if (org) body.org_name = org;
        res = await api("POST", "/signup", body);
        say("ok", "Account created. We sent a confirmation code to your email.");
        const made = res.token.token.id;

        // Signing up gives an API token, which may not do what only a person may (approve a review,
        // let an application in). So sign in, and drop that token; if that fails, it still serves.
        try {
          res = await api("POST", "/login", { email, password });
          unused = made;
        } catch { /* the account is there all the same */ }
      } else {
        if (mfa) body.mfa_code = mfa;
        res = await api("POST", "/login", body);
      }
      signIn(res.token);

      if (unused) await api("DELETE", "/tokens/" + unused).catch(() => undefined);
    } catch (e) {
      if (e instanceof ApiError && e.kind.endsWith("mfa-required")) setNeedMfa(true);
      else fail(e);
      setBusy(false);
    }
  };

  const tab = (m: "login" | "signup", label: string) => (
    <button type="button" aria-current={mode === m} onClick={() => navigate("/" + m, { replace: true })}>{label}</button>
  );
  return (
    <AuthFrame>
      {invited && <Note>You are invited to <strong>{invited.org_name}</strong> as {aRole(invited.role)}. {mode === "signup" ? "Create an account" : "Log in, or sign up,"} with {invited.email} to join.</Note>}
      <div className="tabs">{tab("login", "Log in")}{tab("signup", "Sign up")}</div>
      {providers.length > 0 && (
        <div className="sso">
          {/* Real links, not buttons: signing in with a provider leaves the page and comes back to it. */}
          {providers.map((p) => <a key={p.id} className="btn secondary" href={`/v1/oauth/${p.id}/start`}>{mode === "signup" ? "Sign up" : "Continue"} with {p.name}</a>)}
          <div className="or">or with email</div>
        </div>
      )}
      {mode === "login" && <OrgSignIn />}
      <form onSubmit={submit}>
        <Field label="Email"><input name="email" type="email" required autoComplete="username" value={email} onChange={(e) => setEmail(e.target.value)} /></Field>
        <Field label={mode === "signup" ? "Password (12 characters or more)" : "Password"}>
          <input name="password" type="password" required autoComplete={mode === "signup" ? "new-password" : "current-password"} minLength={mode === "signup" ? 12 : undefined}
            value={password} onChange={(e) => setPassword(e.target.value)} />
        </Field>
        {mode === "signup" && (
          <Field label="Organization name (optional)">
            <input name="org" pattern="[a-z][a-z0-9\-]{1,61}[a-z0-9]" placeholder="acme" value={org} onChange={(e) => setOrg(e.target.value)} />
          </Field>
        )}
        {needMfa && (
          <Field label="Authentication code or recovery code">
            <input name="mfa" required autoFocus autoComplete="one-time-code" inputMode="numeric" value={mfa} onChange={(e) => setMfa(e.target.value)} />
          </Field>
        )}
        <button className="primary" type="submit" disabled={busy}>{mode === "signup" ? "Create account" : "Log in"}</button>
        {mode === "login" && <p className="muted"><Link to="/forgot-password">Forgot your password?</Link></p>}
      </form>
      <p className="muted"><StatusLink>Service status</StatusLink></p>
      <SiteFooter />
    </AuthFrame>
  );
}

// The provider says who you are; an account with multi-factor authentication still asks for its code.
export function SsoMfaScreen({ code }: { code: string }) {
  const { exchangeSso } = useSession();
  const [mfa, setMfa] = useState("");
  useTitle("Log in");
  return (
    <AuthFrame>
      <form onSubmit={(ev) => { ev.preventDefault(); void exchangeSso(code, mfa.trim()); }}>
        <p className="muted">This account uses multi-factor authentication.</p>
        <Field label="Authentication code or recovery code">
          <input name="mfa" required autoFocus autoComplete="one-time-code" inputMode="numeric" value={mfa} onChange={(e) => setMfa(e.target.value)} />
        </Field>
        <button className="primary" type="submit">Continue</button>
      </form>
    </AuthFrame>
  );
}

// Password reset: ask for a token by mail, then use it. The service answers the same whether or
// not the address has an account, and so does this screen.
export function ResetScreen() {
  const { say, fail } = useFlash();
  const navigate = useNavigate();
  const [email, setEmail] = useState("");
  const [token, setToken] = useState("");
  const [password, setPassword] = useState("");
  const [mfa, setMfa] = useState("");
  const session = useSession();
  useTitle("Reset password");

  if (session.token) return <Navigate to="/databases" replace />;

  const ask = async (ev: FormEvent) => {
    ev.preventDefault();

    try {
      await api("POST", "/password-reset", { email });
      say("ok", "If that address has an account, a reset token is on its way. Locally the mail is a file: run `marquire mailbox`.");
    } catch (e) { fail(e); }
  };
  const confirm = async (ev: FormEvent) => {
    ev.preventDefault();
    const body: Record<string, string> = { token: token.trim(), new_password: password };

    if (mfa) body.mfa_code = mfa;

    try {
      await api("POST", "/password-reset/confirm", body);
      say("ok", "Password changed. Log in with the new one.");
      navigate("/login", { replace: true });
    } catch (e) { fail(e); }
  };
  return (
    <AuthFrame>
      <h2>Reset your password</h2>
      <form onSubmit={ask}>
        <Field label="Email"><input name="email" type="email" required autoComplete="username" value={email} onChange={(e) => setEmail(e.target.value)} /></Field>
        <button className="primary" type="submit">Send reset token</button>
      </form>
      <h3>Have a token?</h3>
      <form onSubmit={confirm}>
        <Field label="Reset token"><input name="token" required autoComplete="one-time-code" spellCheck={false} value={token} onChange={(e) => setToken(e.target.value)} /></Field>
        <Field label="New password (12 characters or more)">
          <input name="password" type="password" required minLength={12} autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        </Field>
        <Field label="Authentication code (only if you use MFA)">
          <input name="mfa" autoComplete="one-time-code" inputMode="numeric" value={mfa} onChange={(e) => setMfa(e.target.value)} />
        </Field>
        <button className="primary" type="submit">Set new password</button>
      </form>
      <p className="muted"><Link to="/login">Back to log in</Link></p>
    </AuthFrame>
  );
}

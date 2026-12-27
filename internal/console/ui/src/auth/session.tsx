import { useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { useNavigate } from "react-router";
import { api, ApiError, onUnauthorized, sessionStore } from "../api/client";
import { ALL_SCOPES, type List, type Me, OrgSummary, Provider, TokenResult } from "../api/types";
import { useFlash } from "../components/flash";
import { bootParams } from "./boot";
import { LINK_ERRORS, SSO_ERRORS } from "./messages";

export interface Config { status_url?: string; version?: string }

interface Session {
  config: Config;
  providers: Provider[];
  // The ID of the session this tab is signed in with.
  session: string | null;
  // Set while a provider sign-in waits for an authentication code.
  ssoCode: string | null;
  signIn: (t: TokenResult) => void;
  signOut: () => void;
  logout: () => Promise<void>;
  exchangeSso: (code: string, mfa?: string) => Promise<void>;
  switchOrg: (org: OrgSummary) => Promise<void>;
  leaveOrg: (orgId: string, end: () => Promise<unknown>) => Promise<OrgSummary | null>;
}

const SessionContext = createContext<Session | null>(null);

export function useSession(): Session {
  const ctx = useContext(SessionContext);

  if (!ctx) throw new Error("useSession needs a SessionProvider");
  return ctx;
}

export const meQuery = { queryKey: ["me"], queryFn: () => api<Me>("GET", "/me"), retry: false } as const;

// Who is signed in, as of the last read. Only for screens inside RequireAuth, which waits for it.
export function useMe(): Me {
  const { data } = useQuery(meQuery);
  return data as Me;
}

const providerName = (list: Provider[], id: string) => id.startsWith("oidc:") ? "Single sign-on" : list.find((p) => p.id === id)?.name || id;

// It asks for every scope: the role there limits it, also when the role changes later.
const sessionIn = (org: OrgSummary) => api<TokenResult>("POST", "/tokens",
  { name: "console", scopes: ALL_SCOPES, expires_in_days: 30, org_id: org.id, kind: "session" });

let booted = false; // the sign-in code can be used once, whatever the dev server does to effects

export function SessionProvider({ children }: { children: ReactNode }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const { say, fail } = useFlash();
  const [session, setSession] = useState(sessionStore.id);
  const [config, setConfig] = useState<Config>({});
  const [providers, setProviders] = useState<Provider[]>([]);
  const [ready, setReady] = useState(false);
  const [ssoCode, setSsoCode] = useState<string | null>(null);

  const signIn = useCallback((t: TokenResult) => {
    qc.clear(); // nothing read as somebody else, or in another organization, may show
    sessionStore.set(t.token.id);
    setSession(t.token.id);
  }, [qc]);

  const signOut = useCallback(() => {
    sessionStore.set(null);
    setSession(null);
    setSsoCode(null);
  }, []);

  useEffect(() => { if (!session) qc.clear(); }, [session, qc]);
  useEffect(() => { onUnauthorized(signOut); }, [signOut]);

  // Logging out ends the session on the server, which removes its cookie. If that fails (offline)
  // the console still forgets which one it was.
  const logout = useCallback(async () => {
    const id = sessionStore.id;

    if (id) { try { await api("DELETE", "/sessions/" + id); } catch { /* the session may already be gone */ } }
    navigate("/login", { replace: true });
    signOut();
  }, [navigate, signOut]);

  const exchangeSso = useCallback(async (code: string, mfa?: string) => {
    try {
      const res = await api<{ token: TokenResult }>("POST", "/oauth/exchange", mfa ? { code, mfa_code: mfa } : { code });
      signIn(res.token);
      setSsoCode(null);
    } catch (e) {
      const t = e instanceof ApiError ? e.kind : "";

      if (t.endsWith("mfa-required") || t.endsWith("invalid-mfa-code")) {
        if (mfa) fail(e);
        setSsoCode(code);
        return;
      }
      fail(e);
      setSsoCode(null);
      navigate("/login", { replace: true });
    }
  }, [signIn, fail, navigate]);

  // Moves the console to another organization of the same user: it gets a session there, and
  // ends the one it was using.
  const switchOrg = useCallback(async (org: OrgSummary) => {
    const t = await sessionIn(org);
    const old = sessionStore.id;

    if (old) { try { await api("DELETE", "/sessions/" + old); } catch { /* it may already be gone */ } }
    signIn(t);
  }, [signIn]);

  // Does what ends the session here (leaving the current organization, deleting it), and says which
  // one the console is in now. The session there is made first.
  const leaveOrg = useCallback(async (orgId: string, end: () => Promise<unknown>) => {
    const others = (await api<List<OrgSummary>>("GET", "/orgs?page_size=100")).items.filter((o) => o.id !== orgId);
    let next: { org: OrgSummary; t: TokenResult } | null = null;

    for (const org of others) {
      try { next = { org, t: await sessionIn(org) }; break; } catch { /* that one may ask for something else first */ }
    }

    try {
      await end();
    } catch (e) {
      if (next) await api("DELETE", "/sessions/" + next.t.token.id).catch(() => undefined);
      throw e;
    }

    if (next) signIn(next.t); else signOut();
    return next?.org ?? null;
  }, [signIn, signOut]);

  useEffect(() => {
    let live = true;
    (async () => {
      let list: Provider[] = [];
      try { const c = await (await fetch("/config.json")).json(); if (live) setConfig(c); } catch { /* the built-in links will do */ }

      try { list = (await api<List<Provider>>("GET", "/oauth/providers")).items; } catch { /* none */ }

      if (!live) return;
      setProviders(list);
      setReady(true);

      if (booted) return;
      booted = true; // the address said what it said once: the sign-in code is single-use

      if (bootParams.ssoOrg) { location.assign(`/v1/sso/${encodeURIComponent(bootParams.ssoOrg)}/start`); return; }

      if (bootParams.sso) await exchangeSso(bootParams.sso);

      if (bootParams.ssoError) say("error", SSO_ERRORS[bootParams.ssoError] || SSO_ERRORS.failed);

      if (bootParams.linkError) say("error", LINK_ERRORS[bootParams.linkError] || LINK_ERRORS.failed);

      if (bootParams.linked) say("ok", `${providerName(list, bootParams.linked)} linked. You can now sign in with it.`);
    })();
    return () => { live = false; };
  }, [exchangeSso, say]);

  const value = useMemo(() => ({ config, providers, session, ssoCode, signIn, signOut, logout, exchangeSso, switchOrg, leaveOrg }),
    [config, providers, session, ssoCode, signIn, signOut, logout, exchangeSso, switchOrg, leaveOrg]);

  if (!ready) return null;
  return <SessionContext value={value}>{children}</SessionContext>;
}

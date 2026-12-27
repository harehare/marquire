import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { generatePath, Link, Navigate, Outlet, Route, Routes, useLocation, useParams } from "react-router";
import { useOrgs } from "./api/hooks";
import { ConfirmIdentity } from "./auth/confirm-identity";
import { AuthScreen, ResetScreen, SsoMfaScreen } from "./auth/screens";
import { meQuery, useMe, useSession } from "./auth/session";
import { Shell } from "./components/shell";
import { LoadError, Loading, useTitle } from "./components/ui";
import { DatabasesPage } from "./pages/databases";
import { SettingsLayout, TokensPage } from "./pages/settings";
import { screen } from "./lib/screen";
import { returnTo } from "./lib/return-to";
import { LEGACY, ORG_PATHS, orgPath } from "./routes";

// Loaded when first opened: most visits are to the databases.
const AccountPage = screen(() => import("./pages/account").then((m) => m.AccountPage));
const AdminPage = screen(() => import("./pages/admin").then((m) => m.AdminPage));
const AuthorizePage = screen(() => import("./pages/authorize").then((m) => m.AuthorizePage));
const DatabasePage = screen(() => import("./pages/database").then((m) => m.DatabasePage));
const InvitePage = screen(() => import("./pages/invite").then((m) => m.InvitePage));
const MfaGate = screen(() => import("./pages/mfa-gate").then((m) => m.MfaGate));
const OrganizationPage = screen(() => import("./pages/organization").then((m) => m.OrganizationPage));
const SearchPage = screen(() => import("./pages/search").then((m) => m.SearchPage));
const StatusPage = screen(() => import("./pages/status").then((m) => m.StatusPage));
const UsagePage = screen(() => import("./pages/usage").then((m) => m.UsagePage));

// Signed-out visitors get the log-in screen at whatever address they asked for; once signed in,
// the screen they asked for appears.
function RequireAuth() {
  const { session, ssoCode, signOut } = useSession();
  const me = useQuery({ ...meQuery, enabled: session !== null });
  const { pathname, search, hash } = useLocation();
  // Once shown, the gate stays until the person leaves it: recovery codes appear on it.
  const needsMfa = !!me.data?.mfa_required && !me.data.mfa_enabled;
  const [gated, setGated] = useState(false);
  useEffect(() => { if (needsMfa) setGated(true); }, [needsMfa]);
  useEffect(() => { setGated(false); }, [session]);

  if (!session) returnTo.remember(pathname + search + hash);

  // A session the service no longer knows is forgotten.
  useEffect(() => { if (me.isError) signOut(); }, [me.isError, signOut]);

  if (!session) return ssoCode ? <SsoMfaScreen code={ssoCode} /> : <AuthScreen mode="login" />;

  if (!me.data) return <Loading />;

  if (needsMfa || gated) return <MfaGate onDone={() => setGated(false)} />;
  const back = returnTo.get();

  if (back && !returnTo.isAt(back, pathname)) return <Navigate to={back} replace />;

  if (back) returnTo.clear();
  return <Outlet />;
}

// The address names the organization. A session is for one at a time, so an address of
// another one the person belongs to moves the console there first.
function OrgScope() {
  const { orgId } = useParams();
  const me = useMe();
  const { switchOrg } = useSession();
  const here = orgId === me.org.id;
  const orgs = useOrgs();
  const other = here ? undefined : orgs.data?.items.find((o) => o.id === orgId);
  const asked = useRef<string | null>(null);
  const [failed, setFailed] = useState<{ id: string; error: Error } | null>(null);

  useEffect(() => {
    if (here) asked.current = null;

    if (!other || asked.current === other.id) return;
    asked.current = other.id;
    switchOrg(other).catch((error: Error) => setFailed({ id: other.id, error }));
  }, [here, other, switchOrg]);

  if (here) return <Outlet />;

  if (orgs.isError) return <LoadError error={orgs.error} />;

  if (failed && failed.id === orgId) return <LoadError error={failed.error} />;

  if (orgs.data && !other) return <div className="card empty">You are not a member of this organization. <Link to="/databases">Go to your databases</Link></div>;
  return <Loading />;
}

// A path that names no organization leads to the same screen of the current one.
function ToCurrentOrg({ path }: { path: string }) {
  const me = useMe();
  const params = useParams();
  const { search, hash } = useLocation();
  return <Navigate to={orgPath(me.org.id, generatePath(path, params)) + search + hash} replace />;
}

function NotFound() {
  useTitle("Not found");
  return <div className="card empty">There is no page at this address. <Link to="/databases">Go to databases</Link></div>;
}

export function App() {
  return (
    <>
      <Routes>
        <Route path="/status" element={<StatusPage />} />
        <Route path="/login" element={<AuthScreen mode="login" />} />
        <Route path="/signup" element={<AuthScreen mode="signup" />} />
        <Route path="/forgot-password" element={<ResetScreen />} />
        <Route element={<RequireAuth />}>
          <Route element={<Shell />}>
            <Route index element={<Navigate to="/databases" replace />} />
            <Route path="orgs/:orgId" element={<OrgScope />}>
              <Route index element={<Navigate to="databases" replace />} />
              <Route path="databases" element={<DatabasesPage />} />
              <Route path="databases/:id" element={<DatabasePage />} />
              <Route path="search" element={<SearchPage />} />
              <Route path="usage" element={<UsagePage />} />
              <Route path="settings" element={<SettingsLayout />}>
                <Route path="organization" element={<OrganizationPage />} />
              </Route>
            </Route>
            {ORG_PATHS.map((p) => <Route key={p} path={p.slice(1)} element={<ToCurrentOrg path={p} />} />)}
            <Route path="authorize" element={<AuthorizePage />} />
            <Route path="invite" element={<InvitePage />} />
            <Route path="settings" element={<SettingsLayout />}>
              <Route index element={<Navigate to="/settings/account" replace />} />
              <Route path="account" element={<AccountPage />} />
              <Route path="tokens" element={<TokensPage />} />
            </Route>
            <Route path="admin" element={<AdminPage />} />
            {Object.entries(LEGACY).filter(([from]) => from !== "/settings").map(([from, to]) => <Route key={from} path={from.slice(1)} element={<Navigate to={to} replace />} />)}
            <Route path="*" element={<NotFound />} />
          </Route>
        </Route>
      </Routes>
      <ConfirmIdentity />
    </>
  );
}

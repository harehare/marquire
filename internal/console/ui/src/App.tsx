import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";
import { Link, Navigate, Outlet, Route, Routes, useLocation } from "react-router";
import { AuthScreen, ResetScreen, SsoMfaScreen } from "./auth/screens";
import { meQuery, useSession } from "./auth/session";
import { Shell } from "./components/shell";
import { Loading, useTitle } from "./components/ui";
import { AccountPage } from "./pages/account";
import { AuthorizePage } from "./pages/authorize";
import { AdminPage } from "./pages/admin";
import { DatabasePage } from "./pages/database";
import { DatabasesPage } from "./pages/databases";
import { OrganizationPage } from "./pages/organization";
import { SettingsLayout, TokensPage } from "./pages/settings";
import { StatusPage } from "./pages/status";
import { UsagePage } from "./pages/usage";
import { LEGACY } from "./routes";

const RETURN_TO = "marquire.return";

// Signed-out visitors get the log-in screen at whatever address they asked for; once signed in,
// the screen they asked for appears.
function RequireAuth() {
  const { token, ssoCode, signOut } = useSession();
  const me = useQuery({ ...meQuery, enabled: token !== null });
  const { pathname, search } = useLocation();

  // Signing in with a provider leaves the page and comes back to /login, so a request from an
  // application is remembered for when the person is in.
  if (!token && pathname === "/authorize") sessionStorage.setItem(RETURN_TO, pathname + search);

  // A token the service no longer knows is forgotten.
  useEffect(() => { if (me.isError) signOut(); }, [me.isError, signOut]);

  if (!token) return ssoCode ? <SsoMfaScreen code={ssoCode} /> : <AuthScreen mode="login" />;

  if (!me.data) return <Loading />;
  const back = sessionStorage.getItem(RETURN_TO);

  if (back && pathname !== "/authorize") return <Navigate to={back} replace />;

  if (back) sessionStorage.removeItem(RETURN_TO);
  return <Outlet />;
}

function NotFound() {
  useTitle("Not found");
  return <div className="card empty">There is no page at this address. <Link to="/databases">Go to databases</Link></div>;
}

export function App() {
  return (
    <Routes>
      <Route path="/status" element={<StatusPage />} />
      <Route path="/login" element={<AuthScreen mode="login" />} />
      <Route path="/signup" element={<AuthScreen mode="signup" />} />
      <Route path="/forgot-password" element={<ResetScreen />} />
      <Route element={<RequireAuth />}>
        <Route element={<Shell />}>
          <Route index element={<Navigate to="/databases" replace />} />
          <Route path="databases" element={<DatabasesPage />} />
          <Route path="databases/:id" element={<DatabasePage />} />
          <Route path="authorize" element={<AuthorizePage />} />
          <Route path="usage" element={<UsagePage />} />
          <Route path="settings" element={<SettingsLayout />}>
            <Route index element={<Navigate to="/settings/account" replace />} />
            <Route path="account" element={<AccountPage />} />
            <Route path="tokens" element={<TokensPage />} />
            <Route path="organization" element={<OrganizationPage />} />
          </Route>
          <Route path="admin" element={<AdminPage />} />
          {Object.entries(LEGACY).filter(([from]) => from !== "/settings").map(([from, to]) => <Route key={from} path={from.slice(1)} element={<Navigate to={to} replace />} />)}
          <Route path="*" element={<NotFound />} />
        </Route>
      </Route>
    </Routes>
  );
}

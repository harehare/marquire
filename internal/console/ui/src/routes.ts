// The screens and their paths. The server answers every extension-less path with the page, so a
// reload or a pasted link lands on the same screen.

// A screen of an organization lives under /orgs/{id}, so a shared link says whose it is.
export interface Route { view: string; label: string; path: string; org?: boolean }

export const NAV: Route[] = [
  { view: "databases", label: "Databases", path: "/databases", org: true },
  { view: "search", label: "Search", path: "/search", org: true },
  { view: "usage", label: "Usage", path: "/usage", org: true },
];
// Reached from the account menu and the foot of the sidebar.
export const SETTINGS: Route[] = [
  { view: "account", label: "Account", path: "/settings/account" },
  { view: "tokens", label: "Tokens", path: "/settings/tokens" },
  { view: "org", label: "Organization", path: "/settings/organization", org: true },
];
export const ADMIN: Route[] = [{ view: "admin", label: "Administration", path: "/admin" }];
export const ROUTES = [...NAV, ...SETTINGS, ...ADMIN];

// Paths without an organization still work: they lead to the same screen of the current one.
export const ORG_PATHS = ["/databases", "/databases/:id", "/search", "/usage", "/settings/organization"];
// The old flat paths still work: they redirect.
export const LEGACY: Record<string, string> = {
  "/tokens": "/settings/tokens",
  "/organization": "/settings/organization",
  "/security": "/settings/account",
  "/settings": "/settings/account",
};

// Screens nobody goes to by themselves: a mail or an application leads there.
const ASIDE: Record<string, string> = { "/invite": "Invitation", "/authorize": "Allow access" };

export const orgPath = (orgId: string, path: string) => `/orgs/${orgId}${path}`;
export const routePath = (r: Route, orgId: string) => (r.org ? orgPath(orgId, r.path) : r.path);
export const databasePath = (orgId: string, id: string) => orgPath(orgId, "/databases/" + id);
export const inSettings = (view: string | null) => SETTINGS.some((r) => r.view === view);

// Which screen a path belongs to, for the breadcrumbs.
export function locate(pathname: string): { view: string | null; detail: string | null; title: string } {
  const seg = pathname.split("/").filter(Boolean);

  if (seg[0] === "orgs") seg.splice(0, 2);

  if (seg[0] === "databases" && seg.length === 2) return { view: "databases", detail: seg[1], title: "Databases" };
  const path = "/" + seg.join("/");
  const r = ROUTES.find((x) => x.path === path);
  return r ? { view: r.view, detail: null, title: r.label } : { view: null, detail: null, title: ASIDE[path] ?? "Not found" };
}

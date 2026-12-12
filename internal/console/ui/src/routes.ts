// The screens and their paths. The server answers every extension-less path with the page, so a
// reload or a pasted link lands on the same screen.

export interface Route { view: string; label: string; path: string }

export const NAV: Route[] = [
  { view: "databases", label: "Databases", path: "/databases" },
  { view: "usage", label: "Usage", path: "/usage" },
];
// Reached from the account menu and the foot of the sidebar.
export const SETTINGS: Route[] = [
  { view: "account", label: "Account", path: "/settings/account" },
  { view: "tokens", label: "Tokens", path: "/settings/tokens" },
  { view: "org", label: "Organization", path: "/settings/organization" },
];
export const ADMIN: Route[] = [{ view: "admin", label: "Administration", path: "/admin" }];
export const ROUTES = [...NAV, ...SETTINGS, ...ADMIN];

// The old flat paths still work: they redirect.
export const LEGACY: Record<string, string> = {
  "/tokens": "/settings/tokens",
  "/organization": "/settings/organization",
  "/security": "/settings/account",
  "/settings": "/settings/account",
};

export const databasePath = (id: string) => "/databases/" + id;
export const inSettings = (view: string | null) => SETTINGS.some((r) => r.view === view);

// Which screen a path belongs to, for the breadcrumbs.
export function locate(pathname: string): { view: string | null; detail: string | null; title: string } {
  const seg = pathname.split("/").filter(Boolean);

  if (seg[0] === "databases" && seg.length === 2) return { view: "databases", detail: seg[1], title: "Databases" };
  const r = ROUTES.find((x) => x.path === "/" + seg.join("/"));
  return r ? { view: r.view, detail: null, title: r.label } : { view: null, detail: null, title: "Not found" };
}

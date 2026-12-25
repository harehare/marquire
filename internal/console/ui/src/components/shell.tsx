import { useEffect, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode } from "react";
import { Link, Outlet, useLocation } from "react-router";
import { api } from "../api/client";
import { useDatabases, useOrgs } from "../api/hooks";
import type { Me } from "../api/types";
import { useMe, useSession } from "../auth/session";
import { branchTree } from "../lib/branches";
import { useAction } from "../lib/hooks";
import { savedTheme, saveTheme, THEMES } from "../lib/theme";
import { ADMIN, databasePath, inSettings, locate, NAV, orgPath, routePath, ROUTES, SETTINGS, type Route } from "../routes";
import { SiteFooter, StatusLink } from "./chrome";
import { Toast } from "./flash";
import { GoTo } from "./palette";
import { BranchIcon, cx } from "./ui";

// The frame around every signed-in screen: sidebar, top bar, the account menu and the footer.
export function Shell() {
  const me = useMe();
  const { pathname } = useLocation();
  const main = useRef<HTMLElement>(null);
  const [open, setOpen] = useState(false);

  useEffect(() => {
    setOpen(false);
    window.scrollTo(0, 0);
    main.current?.focus({ preventScroll: true });
  }, [pathname]);

  return (
    <div className="app">
      <aside className={cx("sidebar", open && "open")}>
        <div className="side-head">
          <Link className="brand" to={orgPath(me.org.id, "/databases")}><img src="/logo.svg" alt="" />Marquire</Link>
          <button className="navtoggle" type="button" aria-expanded={open} aria-controls="sidenav" onClick={() => setOpen(!open)}>Menu</button>
        </div>
        <SideNav me={me} />
      </aside>
      <div className="content">
        <header className="topbar">
          <OrgMenu me={me} />
          <Breadcrumbs />
          <GoTo />
          <div className="top-links"><a href="/api">API reference</a><StatusLink>Status</StatusLink></div>
          <AccountMenu me={me} />
        </header>
        <main ref={main} tabIndex={-1}>
          <VerifyBanner me={me} />
          <SuspendedBanner me={me} />
          <Outlet />
        </main>
        <SiteFooter />
      </div>
      <Toast />
    </div>
  );
}

// Where this screen is. Every step but the last is a link.
function Breadcrumbs() {
  const me = useMe();
  const { pathname } = useLocation();
  const { view, detail, title } = locate(pathname);
  const dbs = useDatabases();
  const steps: [string, string?][] = inSettings(view) ? [["Settings"], [title]]
    : detail ? [["Databases", orgPath(me.org.id, "/databases")], [dbs.data?.items.find((d) => d.id === detail)?.name || "…"]]
    : [[title]];
  return (
    <nav className="crumbs" aria-label="Breadcrumb">
      <ol>
        {steps.map(([text, path], i) => (
          <li key={i}>{path ? <Link to={path}>{text}</Link> : <span aria-current={i === steps.length - 1 ? "page" : undefined}>{text}</span>}</li>
        ))}
      </ol>
    </nav>
  );
}

// Where everything is: the screens, each database under Databases, then the settings.
function SideNav({ me }: { me: Me }) {
  const { pathname } = useLocation();
  const { view, detail } = locate(pathname);
  const dbs = useDatabases().data?.items ?? [];
  const item = (r: Route) => <Link key={r.view} to={routePath(r, me.org.id)} aria-current={view === r.view && !detail ? "page" : undefined}>{r.label}</Link>;
  const [first, ...others] = NAV;
  return (
    <nav className="side-nav" id="sidenav" aria-label="Main">
      {item(first)}
      {dbs.length > 0 && (
        <div className="side-dbs">
          {branchTree(dbs).map(({ db: d, depth, source }) => (
            <Link key={d.id} to={databasePath(me.org.id, d.id)} aria-current={detail === d.id ? "page" : undefined}
              className={d.branch ? "branch" : undefined} style={d.branch ? { "--depth": depth } as CSSProperties : undefined}
              title={d.branch ? `${d.name}, a branch of ${source?.name ?? "another database"}` : d.name}>
              {d.branch && <BranchIcon />}<span className={"dot " + d.state} aria-hidden="true" /><span className="name">{d.name}</span>
              {d.branch && <span className="visually-hidden"> (branch)</span>}
            </Link>
          ))}
        </div>
      )}
      {[...others, ...(me.platform_admin ? ADMIN : [])].map(item)}
      <div className="side-title">Settings</div>
      {SETTINGS.map(item)}
    </nav>
  );
}

// Some items are for narrow screens only: the keys pass over what is not shown.
const itemsOf = (panel: HTMLElement | null) => [...(panel?.querySelectorAll<HTMLElement>("a,button") ?? [])].filter((x) => getComputedStyle(x).display !== "none");

// A button that opens a list: a real ARIA menu, closed by a click elsewhere.
function Menu({ button, className, label, children }: { button: ReactNode; className?: string; label?: string; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  const btn = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    itemsOf(panel.current)[0]?.focus();
    const close = () => setOpen(false);
    document.addEventListener("click", close);
    return () => document.removeEventListener("click", close);
  }, [open]);

  const keys = (e: KeyboardEvent) => {
    const items = itemsOf(panel.current);
    const i = items.indexOf(document.activeElement as HTMLElement);

    if (e.key === "Escape") { setOpen(false); btn.current?.focus(); }
    else if (e.key === "ArrowDown") { e.preventDefault(); items[(i + 1) % items.length].focus(); }
    else if (e.key === "ArrowUp") { e.preventDefault(); items[(i - 1 + items.length) % items.length].focus(); }
    else if (e.key === "Tab") setOpen(false);
  };
  return (
    <div className={cx("menu-wrap", className)}>
      <button ref={btn} className="usermenu" type="button" aria-haspopup="menu" aria-expanded={open} aria-label={label}
        onClick={(e) => { const was = open; if (!was) document.body.click(); e.stopPropagation(); setOpen(!was); }}>
        {button}<span className="chev" aria-hidden="true">▾</span>
      </button>
      <div ref={panel} className="menu" role="menu" hidden={!open} onKeyDown={keys}>{children}</div>
    </div>
  );
}

// The same screen in each organization. Following such an address moves the console there.
function OrgLinks({ me, className }: { me: Me; className?: string }) {
  const { pathname } = useLocation();
  const { view, detail } = locate(pathname);
  const r = ROUTES.find((x) => x.view === view && x.org && !detail) ?? NAV[0];
  const orgs = useOrgs().data?.items ?? [me.org];
  return orgs.map((o) => (
    <Link key={o.id} className={cx("menu-item", "org", className)} role="menuitemradio" aria-checked={o.id === me.org.id} to={routePath(r, o.id)}>
      <span className="name">{o.name}</span><span aria-hidden="true">{o.id === me.org.id ? "✓" : ""}</span>
    </Link>
  ));
}

function OrgMenu({ me }: { me: Me }) {
  return (
    <Menu className="org-menu" label={`Organization: ${me.org.name}`} button={<span className="who">{me.org.name}</span>}>
      <OrgLinks me={me} />
      <div className="menu-sep" />
      <Link className="menu-item" role="menuitem" to={orgPath(me.org.id, "/settings/organization")}>Members and settings</Link>
      <Link className="menu-item" role="menuitem" to={orgPath(me.org.id, "/settings/organization") + "#new"}>New organization</Link>
    </Menu>
  );
}

function AccountMenu({ me }: { me: Me }) {
  const { logout } = useSession();
  const [theme, setTheme] = useState(savedTheme);
  return (
    <Menu label={`Account: ${me.user.email}`} button={<><span className="avatar" aria-hidden="true">{(me.user.email[0] || "?").toUpperCase()}</span><span className="who">{me.user.email}</span></>}>
      <div className="menu-head"><div className="mono">{me.user.email}</div><div className="muted">{me.org.name} · {me.org.plan}</div></div>
      <OrgLinks me={me} className="narrow-only" />
      <a className="menu-item narrow-only" role="menuitem" href="/api">API reference</a>
      <div className="menu-theme" role="group" aria-label="theme" onClick={(e) => e.stopPropagation()}>
        <span className="muted">Theme</span>
        <span className="seg">{THEMES.map(([t, label]) => <button key={t} type="button" role="menuitemradio" aria-checked={t === theme} className={t === theme ? "on" : ""} onClick={() => { saveTheme(t); setTheme(t); }}>{label}</button>)}</span>
      </div>
      <button className="menu-item" role="menuitem" type="button" onClick={() => void logout()}>Log out</button>
    </Menu>
  );
}

function SuspendedBanner({ me }: { me: Me }) {
  if (!me.org.suspended) return null;
  return (
    <div className="notice error" role="alert">
      <p className="flush">{me.org.name} has been suspended. Its data is closed: you can look around and delete, but not add or change anything, and API tokens do not work. Contact the service operator.</p>
    </div>
  );
}

function VerifyBanner({ me }: { me: Me }) {
  const run = useAction();
  const [code, setCode] = useState("");

  if (me.user.email_verified) return null;
  return (
    <div className="notice">
      <p className="flush">Confirm your email to create databases and tokens. Until then the console is read-only. Locally the mail is a file: run <code>marquire mailbox</code>.</p>
      <form className="row" onSubmit={(ev) => { ev.preventDefault(); void run(() => api("POST", "/verify-email", { token: code.trim() }), "Email confirmed."); }}>
        <label>Code<input placeholder="confirmation code" aria-label="confirmation code" required value={code} onChange={(e) => setCode(e.target.value)} /></label>
        <button className="primary" type="submit">Confirm</button>
        <button className="secondary" type="button" onClick={() => void run(() => api("POST", "/verify-email/resend"), "Sent again.")}>Send again</button>
      </form>
    </div>
  );
}

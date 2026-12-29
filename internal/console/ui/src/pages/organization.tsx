import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { api, ApiError } from "../api/client";
import type { Access, AuditEvent, Delivery, Identity, Invitation, IpAllowlist, List, MaintenanceWindow, Member, Org, OrgSso, OrgSummary, Webhook } from "../api/types";
import { useOrgs } from "../api/hooks";
import { useMe, useSession } from "../auth/session";
import { LimitNotices } from "../components/charts";
import { useConfirm } from "../components/dialog";
import { Badge, LoadError, Loading, Meter, PageHead, Table, Tabs, useHashTab, useTitle } from "../components/ui";
import { ago, fmt, human, plural, shortIds } from "../lib/format";
import { activityText } from "../lib/activity";
import { useAction } from "../lib/hooks";
import { ACCESS, aRole, ROLE_HELP, rolesFor } from "../lib/roles";
import { orgPath } from "../routes";
import { useChecked } from "./settings";

const DAYS = ["sun", "mon", "tue", "wed", "thu", "fri", "sat"];
const HOOK_EVENTS: [string, string][] = [
  ["operation.succeeded", "An operation finished (a database was created, deleted, restored, a backup was taken)"],
  ["operation.failed", "An operation failed"],
  ["member.joined", "Someone accepted an invitation"],
  ["review.requested", "Someone asked for a branch to be reviewed"],
  ["review.approved", "A branch was approved"],
  ["alert.opened", "A problem began (a backup failed, a database cannot start, storage or queries are running out)"],
  ["alert.resolved", "A problem is over"],
];

function WindowCard({ o }: { o: Org }) {
  const me = useMe();
  const run = useAction();
  const win = useQuery({
    queryKey: ["maintenance-window", o.id],
    queryFn: async () => {
      try { return await api<MaintenanceWindow>("GET", `/orgs/${o.id}/maintenance-window`); } catch (e) { if (e instanceof ApiError && e.status === 404) return null; throw e; }
    },
  });

  if (win.isError) return <LoadError error={win.error} />;

  if (win.data === undefined) return null;
  return <WindowForm key={JSON.stringify(win.data)} o={o} w={win.data} canAdmin={["owner", "admin"].includes(me.role)} run={run} />;
}

function WindowForm({ o, w, canAdmin, run }: { o: Org; w: MaintenanceWindow | null; canAdmin: boolean; run: ReturnType<typeof useAction> }) {
  const days = useChecked(w ? w.days : ["sun"]);
  const [start, setStart] = useState(w ? w.start : "03:00");
  const [dur, setDur] = useState(String(w ? w.duration_minutes : 120));
  const [compact, setCompact] = useState(w?.auto_compact === true);
  return (
    <div>
      <h2>Maintenance window</h2>
      <div className="card">
        <p className="muted">{w ? "Scheduled work (backups and clean-up) runs only inside this weekly window, in UTC. Anything you start yourself is never held back." : "No window: scheduled work runs at any time."}</p>
        <form onSubmit={(ev) => {
          ev.preventDefault();
          void run(() => api("PUT", `/orgs/${o.id}/maintenance-window`, { days: DAYS.filter((x) => days.has(x)), start, duration_minutes: Number(dur), auto_compact: compact }), "Maintenance window saved.");
        }}>
          <div className="checks">{DAYS.map((x) => <label key={x}><input type="checkbox" value={x} checked={days.has(x)} onChange={() => days.toggle(x)} />{x}</label>)}</div>
          <label className="check"><input type="checkbox" aria-label="compact databases automatically" checked={compact} onChange={(e) => setCompact(e.target.checked)} />
            Compact databases automatically. Each week, a database that is scaled to zero and whose store would shrink by at least 30% (and 50 MB) is compacted inside this window. It is stopped while that runs and a backup is taken.</label>
          <div className="row">
            <label>Start (UTC)<input type="time" required aria-label="start (UTC)" value={start} onChange={(e) => setStart(e.target.value)} /></label>
            <label>Length (minutes)<input type="number" min="15" max="1440" required aria-label="duration in minutes" value={dur} onChange={(e) => setDur(e.target.value)} /></label>
            <button className="primary" type="submit" disabled={!canAdmin}>Save</button>
            {w && <button className="danger" type="button" disabled={!canAdmin} onClick={() => void run(() => api("DELETE", `/orgs/${o.id}/maintenance-window`), "Maintenance window removed.")}>Remove</button>}
          </div>
        </form>
      </div>
    </div>
  );
}

// Endpoints that are told about events. The signing secret is shown once, when one is created.
function Webhooks({ o }: { o: Org }) {
  const me = useMe();
  const run = useAction();
  const ask = useConfirm();
  const hooks = useQuery({ queryKey: ["webhooks", o.id], queryFn: () => api<List<Webhook>>("GET", `/orgs/${o.id}/webhooks?page_size=100`) });
  const [url, setUrl] = useState("");
  const events = useChecked(HOOK_EVENTS.map(([e]) => e));
  const [secret, setSecret] = useState<{ url: string; secret: string } | null>(null);
  const [logFor, setLogFor] = useState<Webhook | null>(null);
  const log = useQuery({
    queryKey: ["deliveries", o.id, logFor?.id], enabled: !!logFor,
    queryFn: () => api<List<Delivery>>("GET", `/orgs/${o.id}/webhooks/${logFor!.id}/deliveries?page_size=10`),
  });

  if (hooks.isError) return <LoadError error={hooks.error} />;
  const list = hooks.data?.items ?? [];
  return (
    <div>
      <h2>Webhooks</h2>
      {secret && (
        <div className="notice">
          Signing secret for <code>{secret.url}</code>. It is shown only now: store it where your endpoint can read it, and check every delivery's Marquire-Signature with it.
          <div className="codes secret"><div>{secret.secret}</div></div>
        </div>
      )}
      <p className="muted">Marquire sends a signed JSON POST to each endpoint when something happens. A failed delivery is retried for about 7 hours.</p>
      <div className="card">
        <form className="stack" onSubmit={(ev) => {
          ev.preventDefault();

          if (!events.values.length) { void run(async () => { throw new Error("Choose at least one event."); }); return; }
          void run(async () => {
            const r = await api<{ webhook: Webhook; secret: string }>("POST", `/orgs/${o.id}/webhooks`, { url: url.trim(), events: events.values });
            setSecret({ url: r.webhook.url, secret: r.secret });
          }, "Webhook added.");
        }}>
          <label>Endpoint URL (https, a public address)
            <input type="url" required placeholder="https://example.com/marquire-hook" aria-label="endpoint URL" autoComplete="off" value={url} onChange={(e) => setUrl(e.target.value)} />
          </label>
          <div className="muted">Send me</div>
          {HOOK_EVENTS.map(([ev, text]) => (
            <label key={ev} className="checks"><input type="checkbox" aria-label={ev} checked={events.has(ev)} onChange={() => events.toggle(ev)} /><span><code>{ev}</code> {text}</span></label>
          ))}
          <div className="toolbar"><button className="primary" type="submit" disabled={!me.user.email_verified}>Add webhook</button></div>
        </form>
      </div>
      {list.length > 0 && (
        <div className="card">
          <Table head={["Endpoint", "Events", "", ""]}>
            {list.map((hk) => (
              <tr key={hk.id}>
                <td className="mono">{hk.url}</td>
                <td>{hk.events.join(", ")}{hk.enabled ? null : <span className="badge">paused</span>}</td>
                <td className="actions">
                  <button className="secondary" onClick={() => void run(() => api("POST", `/orgs/${o.id}/webhooks/${hk.id}/test`), "Test event queued: see the log in a moment.")}>Send test</button>
                  <button className="secondary" onClick={() => setLogFor(hk)}>Log</button>
                  <button className="secondary" onClick={() => void run(() => api("PATCH", `/orgs/${o.id}/webhooks/${hk.id}`, { enabled: !hk.enabled }))}>{hk.enabled ? "Pause" : "Resume"}</button>
                  <button className="danger" onClick={async () => {
                    if (!(await ask("Delete this webhook?", `${hk.url} stops receiving events and its delivery log is deleted.`, "Delete webhook"))) return;
                    await run(() => api("DELETE", `/orgs/${o.id}/webhooks/${hk.id}`));
                  }}>Delete</button>
                </td>
              </tr>
            ))}
          </Table>
        </div>
      )}
      {logFor && log.data && (
        <div>
          <h3>Latest deliveries to <span className="mono">{logFor.url}</span></h3>
          {log.data.items.length ? (
            <Table head={["Time", "Event", "State", "Tries", "Status", "Error"]}>
              {log.data.items.map((x, i) => (
                <tr key={i}>
                  <td>{fmt(x.create_time)}</td><td className="mono">{x.event_type}</td><td><Badge state={x.state} /></td>
                  <td>{String(x.attempts)}</td><td>{x.last_status || "—"}</td><td>{x.last_error}</td>
                </tr>
              ))}
            </Table>
          ) : <p className="muted">Nothing was sent yet.</p>}
        </div>
      )}
    </div>
  );
}

function Members({ o, canAdmin }: { o: Org; canAdmin: boolean }) {
  const me = useMe();
  const run = useAction();
  const ask = useConfirm();
  const navigate = useNavigate();
  const { leaveOrg } = useSession();
  const members = useQuery({ queryKey: ["members", o.id], queryFn: () => api<List<Member>>("GET", `/orgs/${o.id}/members?page_size=100`) });
  const pending = useQuery({ queryKey: ["invitations", o.id], enabled: canAdmin, queryFn: () => api<List<Invitation>>("GET", `/orgs/${o.id}/invitations?page_size=100`) });
  const [email, setEmail] = useState("");
  const [role, setRole] = useState("member");

  if (members.isError) return <LoadError error={members.error} />;
  const roles = rolesFor(me.role);
  const list = members.data?.items ?? [];
  const owners = list.filter((x) => x.role === "owner").length;
  const full = o.usage.members >= o.limits.max_members;
  const invite = (to: string, as: string) => run(() => api("POST", `/orgs/${o.id}/invitations`, { email: to, role: as }), `Invitation sent to ${to}. It is open for 7 days.`);

  const change = async (x: Member, to: string) => {
    const self = x.user_id === me.user.id;

    if (!(await ask(self ? `Become ${aRole(to)}?` : `Make ${x.email} ${aRole(to)}?`, ROLE_HELP[to] + (self ? " You cannot take this back yourself." : ""), "Change role"))) return;
    await run(() => api("PATCH", `/orgs/${o.id}/members/${x.user_id}`, { role: to }),
      `${self ? "You are" : x.email + " is"} now ${aRole(to)}.`);
  };
  const leave = async () => {
    if (!(await ask(`Leave ${o.name}?`, "You lose access to its databases, and your tokens for it stop working. To come back you need a new invitation.", "Leave"))) return;
    await run(async () => {
      const next = await leaveOrg(o.id, () => api("DELETE", `/orgs/${o.id}/members/${me.user.id}`));
      navigate(next ? orgPath(next.id, "/databases") : "/login", { replace: true });
    }, `You left ${o.name}.`);
  };
  return (
    <>
      <h2>Members</h2>
      {canAdmin && (
        <div className="card">
          {full
            ? <p className="muted">All {o.limits.max_members} places of the plan are taken. Remove someone to invite another person.</p>
            : list.length === 1 && <p className="muted">You are the only one here. Invite people to work on the same databases.</p>}
          <form className="row" onSubmit={async (ev) => {
            ev.preventDefault();

            if (await invite(email.trim(), role)) setEmail("");
          }}>
            <label>Invite by email<input type="email" placeholder="teammate@example.com" required aria-label="email to invite" value={email} onChange={(e) => setEmail(e.target.value)} /></label>
            <label>Role<select aria-label="role" value={role} onChange={(e) => setRole(e.target.value)}>{roles.map((r) => <option key={r} value={r}>{r}</option>)}</select></label>
            <button className="primary" disabled={!me.user.email_verified || full} type="submit">Send invitation</button>
          </form>
          <p className="muted gap-top">{ROLE_HELP[role]}</p>
        </div>
      )}
      <div className="card">
        <Table head={["Email", "Role", "Joined", ""]}>
          {list.map((x) => {
            const self = x.user_id === me.user.id;
            const last = x.role === "owner" && owners === 1;
            return (
              <tr key={x.user_id}>
                <td>{x.email}{self && <span className="muted"> (you)</span>}</td>
                <td>{roles.includes(x.role) && !last
                  ? <select aria-label={"role of " + x.email} value={x.role} onChange={(e) => void change(x, e.target.value)}>{roles.map((r) => <option key={r} value={r}>{r}</option>)}</select>
                  : <span className="badge" title={last ? "The only owner" : undefined}>{x.role}</span>}</td>
                <td title={fmt(x.create_time)}>{ago(x.create_time)}</td>
                <td className="actions">
                  {self
                    ? <button className="secondary" type="button" disabled={last} title={last ? "Make someone else an owner first" : undefined} onClick={() => void leave()}>Leave</button>
                    : roles.includes(x.role) && <button className="danger" type="button" onClick={async () => {
                      if (!(await ask(`Remove ${x.email}?`, "They lose access to this organization at once, and their tokens for it stop working. The databases stay.", "Remove member"))) return;
                      await run(() => api("DELETE", `/orgs/${o.id}/members/${x.user_id}`), `${x.email} was removed.`);
                    }}>Remove</button>}
                </td>
              </tr>
            );
          })}
        </Table>
        <details className="gap-top">
          <summary>What each role may do</summary>
          <dl className="roles">{Object.entries(ROLE_HELP).map(([r, text]) => <div key={r}><dt><span className="badge">{r}</span></dt><dd>{text}</dd></div>)}</dl>
        </details>
      </div>
      {pending.data && pending.data.items.length > 0 && (
        <div>
          <h2>Pending invitations</h2>
          <div className="card">
            <Table head={["Email", "Role", "Open until", ""]}>
              {pending.data.items.map((i) => (
                <tr key={i.id}>
                  <td>{i.email}</td><td><span className="badge">{i.role}</span></td><td>{fmt(i.expire_time)}</td>
                  <td className="actions">
                    {roles.includes(i.role) && <button className="secondary" type="button" disabled={full} onClick={() => void invite(i.email, i.role)}>Send again</button>}
                    <button className="danger" type="button" onClick={() => void run(() => api("DELETE", `/orgs/${o.id}/invitations/${i.id}`), "Invitation withdrawn.")}>Withdraw</button>
                  </td>
                </tr>
              ))}
            </Table>
          </div>
        </div>
      )}
    </>
  );
}

// What members may do with the databases on which they were given nothing else.
function MemberAccess({ o }: { o: Org }) {
  const run = useAction();
  return (
    <>
      <h2>Access to databases</h2>
      <div className="card">
        <label>Members, by default
          <select aria-label="default access of members" value={o.member_access ?? "write"}
            onChange={(e) => void run(() => api("PUT", `/orgs/${o.id}/member-access`, { access: e.target.value }), "The default access is changed.")}>
            {(Object.entries(ACCESS) as [Access, string][]).map(([v, label]) => <option key={v} value={v}>{label}</option>)}
          </select>
        </label>
        <p className="muted gap-top">For every database, new ones too, unless a member is given another access in the database's settings. It holds from the next request, for their tokens and applications as well. With anything but “{ACCESS.write}”, only owners and admins create databases.</p>
      </div>
    </>
  );
}

export function YourOrganizations({ current }: { current: string }) {
  const me = useMe();
  const run = useAction();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const mine = useOrgs();
  const [name, setName] = useState("");

  // "New organization" in the menu leads to #new.
  const { hash } = useLocation();
  const field = useRef<HTMLInputElement>(null);
  const ready = !!mine.data;
  useEffect(() => {
    if (hash !== "#new" || !ready) return;
    const f = requestAnimationFrame(() => field.current?.focus()); // after the frame moved the focus to the screen
    return () => cancelAnimationFrame(f);
  }, [hash, ready]);

  if (!mine.data) return null;
  // Going to the address is what switches (OrgScope), once the list knows the organization.
  const go = async (x: OrgSummary) => { await qc.refetchQueries({ queryKey: ["orgs"] }); navigate(orgPath(x.id, "/settings/organization")); };
  return (
    <div>
      <h2>Your organizations</h2>
      <div className="card">
        {mine.data.items.length > 1 && (
          <Table head={["Organization", "Role", ""]}>
            {mine.data.items.map((x) => (
              <tr key={x.id}>
                <td>{x.name}</td><td><span className="badge">{x.role}</span></td>
                <td className="actions">{x.id === current ? <span className="badge active">current</span> : <button className="secondary" type="button" onClick={() => navigate(orgPath(x.id, "/settings/organization"))}>Switch</button>}</td>
              </tr>
            ))}
          </Table>
        )}
        <form className="row gap-top" onSubmit={(ev) => {
          ev.preventDefault();
          void run(async () => go(await api<OrgSummary>("POST", "/orgs", { name })), `Created ${name}. Invite the people who work on it.`);
        }}>
          <label>New organization<input ref={field} required {...ORG_NAME} placeholder="acme-docs" autoComplete="off" aria-label="name of the new organization" value={name} onChange={(e) => setName(e.target.value)} /></label>
          <button className="secondary" type="submit" disabled={!me.user.email_verified}>Create</button>
        </form>
        <p className="muted gap-top">An organization has its own databases, members and limits. Use one for each team.</p>
      </div>
    </div>
  );
}

function Activity({ o }: { o: Org }) {
  const events = useQuery({ queryKey: ["audit-log", o.id, 50], queryFn: () => api<List<AuditEvent>>("GET", `/orgs/${o.id}/audit-log?page_size=50`) });
  const members = useQuery({ queryKey: ["members", o.id], queryFn: () => api<List<Member>>("GET", `/orgs/${o.id}/members?page_size=100`) });
  const who = (id: string) => members.data?.items.find((x) => x.user_id === id)?.email || (id === "system" ? "system" : id.slice(0, 8) + "…");

  if (events.isError) return <LoadError error={events.error} />;
  const list = events.data?.items ?? [];
  return (
    <div>
      <h2>Activity</h2>
      <p className="muted">The latest 50 changes in this organization, newest first.</p>
      <div className="card">
        {list.length ? (
          <Table head={["Time", "Action", "By", "Details"]}>
            {list.map((e, i) => (
              <tr key={i}>
                <td>{fmt(e.time)}</td><td title={e.action}>{activityText(e.action)}</td><td>{who(e.actor)}</td>
                <td className="activity-detail"><div className="mono" title={e.target}>{shortIds(e.target)}</div>{e.detail ? <div className="muted">{e.detail}</div> : null}</td>
              </tr>
            ))}
          </Table>
        ) : <div className="empty">Nothing yet.</div>}
      </div>
    </div>
  );
}

// Whether members must use a second factor here.
function RequireMfa({ o }: { o: Org }) {
  const me = useMe();
  const setting = useQuery({ queryKey: ["mfa-requirement", o.id], queryFn: () => api<{ required: boolean }>("GET", `/orgs/${o.id}/mfa-requirement`) });
  const run = useAction();

  if (setting.isError) return <><h2>Require multi-factor authentication</h2><LoadError error={setting.error} /></>;

  if (!setting.data) return null;
  const on = setting.data.required;
  return (
    <>
      <h2>Require multi-factor authentication</h2>
      <div className="card">
        <p>{on ? "Required of every member. Without it, their sessions, API tokens and applications are refused." : "Not required of members."}</p>
        {!on && !me.mfa_enabled && <p className="muted">Turn it on for your own account first.</p>}
        <button className="secondary" type="button" disabled={!on && !me.mfa_enabled}
          onClick={() => void run(() => api("PUT", `/orgs/${o.id}/mfa-requirement`, { required: !on }), on ? "No longer required." : "Now required.")}>
          {on ? "Stop requiring it" : "Require it of members"}
        </button>
      </div>
    </>
  );
}

// The organization's own sign-in provider (OpenID Connect), and whether members must use it.
function SingleSignOn({ o }: { o: Org }) {
  const me = useMe();
  const ask = useConfirm();
  const run = useAction();
  const sso = useQuery({ queryKey: ["sso", o.id], queryFn: () => api<OrgSso>("GET", `/orgs/${o.id}/sso`) });
  const mine = useQuery({ queryKey: ["identities"], queryFn: () => api<List<Identity>>("GET", "/oauth/identities") });
  const [issuer, setIssuer] = useState("");
  const [clientId, setClientId] = useState("");
  const [secret, setSecret] = useState("");

  if (sso.isError) return <><h2>Single sign-on</h2><LoadError error={sso.error} /></>;

  if (!sso.data) return null;
  const s = sso.data;
  const linked = !!mine.data?.items.some((i) => i.provider === "oidc:" + o.id);
  const save = (ev: FormEvent) => {
    ev.preventDefault();
    const body: Record<string, string> = { issuer: issuer || s.issuer || "", client_id: clientId || s.client_id || "" };

    if (secret) body.client_secret = secret;
    void run(() => api("PUT", `/orgs/${o.id}/sso`, body), "Saved.").then(() => setSecret(""));
  };
  return (
    <>
      <h2>Single sign-on</h2>
      <div className="card">
        <p className="muted">Let members sign in with your own OpenID Connect provider. Register this address as the redirect URI there:</p>
        {s.callback_url ? <p><code>{s.callback_url}</code></p> : <div className="notice">There is no redirect URI yet: whoever runs this service has to set its public address (<code>--public-url</code>) first.</div>}
        <form onSubmit={save}>
          <label>Issuer<input name="issuer" type="url" required placeholder="https://idp.example.com" defaultValue={s.issuer} onChange={(e) => setIssuer(e.target.value)} /></label>
          <label>Client ID<input name="client_id" required defaultValue={s.client_id} onChange={(e) => setClientId(e.target.value)} /></label>
          <label>Client secret<input name="client_secret" type="password" autoComplete="off" required={!s.configured} placeholder={s.configured ? "Unchanged" : ""} value={secret} onChange={(e) => setSecret(e.target.value)} /></label>
          <button className="primary start" type="submit">{s.configured ? "Save" : "Connect"}</button>
        </form>
      </div>
      {s.configured && (
        <div className="card">
          <p>{s.required
            ? "Required of members and administrators. Their passwords and sessions without it are refused here. Owners can still sign in with a password."
            : "Not required. Members can use it, or their password."}</p>
          {s.login_url && <p className="muted">Sign-in page for members: <code>{s.login_url}</code></p>}
          {!s.required && !linked && <p className="muted">Sign in with it yourself first (Account page, "Sign-in providers"). Otherwise you could not get back in.</p>}
          <button className="secondary" type="button" disabled={!s.required && !linked}
            onClick={() => void run(() => api("PUT", `/orgs/${o.id}/sso/requirement`, { required: !s.required }), s.required ? "No longer required." : "Now required.")}>
            {s.required ? "Stop requiring it" : "Require it"}
          </button>{" "}
          <button className="danger" type="button" onClick={async () => {
            if (!(await ask("Remove single sign-on?", "Members are unlinked from it, and it stops being required.", "Remove"))) return;
            await run(() => api("DELETE", `/orgs/${o.id}/sso`), "Removed.");
          }}>Remove</button>
        </div>
      )}
      {!me.user.email_verified && <p className="muted">Confirm your email to link it to your account.</p>}
    </>
  );
}

// Where the organization's tokens may be used from: everywhere, or listed networks only.
function AllowedAddresses({ o }: { o: Org }) {
  const list = useQuery({ queryKey: ["ip-allowlist", o.id], queryFn: () => api<IpAllowlist>("GET", `/orgs/${o.id}/ip-allowlist`) });
  const run = useAction();
  const [text, setText] = useState<string | null>(null);

  if (list.isError) return <><h2>Allowed addresses</h2><LoadError error={list.error} /></>;

  if (!list.data) return null;
  const value = text ?? list.data.cidrs.join("\n");
  return (
    <>
      <h2>Allowed addresses</h2>
      <div className="card">
        <p className="muted">One address or CIDR range per line. The API, queries and MCP then answer only from these. Leave empty to allow any address. You are at <span className="mono">{list.data.your_ip}</span>.</p>
        <p className="muted">Applications that run on a server, such as claude.ai, connect from their own addresses.</p>
        <form onSubmit={async (ev) => {
          ev.preventDefault();
          const cidrs = value.split(/[\s,]+/).filter(Boolean);

          if (await run(() => api("PUT", `/orgs/${o.id}/ip-allowlist`, { cidrs }), cidrs.length ? "Allowed addresses saved." : "Any address is allowed.")) setText(null);
        }}>
          <label>Addresses<textarea rows={4} spellCheck={false} value={value} onChange={(e) => setText(e.target.value)} placeholder="203.0.113.0/24" /></label>
          <button className="secondary start" type="submit">Save</button>
        </form>
      </div>
    </>
  );
}

function General({ o }: { o: Org }) {
  const me = useMe();
  const run = useAction();
  const navigate = useNavigate();
  const { leaveOrg } = useSession();
  const [name, setName] = useState(o.name);
  const [typed, setTyped] = useState("");
  return (
    <>
      <h2>Name</h2>
      <div className="card">
        <form className="row" onSubmit={(ev) => {
          ev.preventDefault();
          void run(() => api("PATCH", "/orgs/" + o.id, { name }), `Renamed to ${name}.`);
        }}>
          <label>Organization name<input required {...ORG_NAME} autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} /></label>
          <button className="primary" type="submit" disabled={name === o.name}>Rename</button>
        </form>
        <p className="muted gap-top">Links and tokens keep working: they use the ID, <code>{o.id}</code>.</p>
      </div>
      {me.role === "owner" && (
        <>
          <h2>Delete organization</h2>
          <div className="card">
            <p className="muted">Removes {o.name}, its backups, and everyone's access to it. Members are told by mail and keep their accounts. This cannot be undone.</p>
            {o.usage.databases > 0
              ? <p>It still has {plural(o.usage.databases, "database")}. <Link to={orgPath(o.id, "/databases")}>Delete them first</Link>, for good.</p>
              : (
                <form className="row" onSubmit={(ev) => {
                  ev.preventDefault();
                  void run(async () => {
                    const next = await leaveOrg(o.id, () => api("POST", `/orgs/${o.id}/delete`, { confirm_name: typed.trim() }));
                    navigate(next ? orgPath(next.id, "/databases") : "/login", { replace: true });
                  }, `${o.name} was deleted.`);
                }}>
                  <label>Type {o.name} to confirm<input required autoComplete="off" spellCheck={false} value={typed} onChange={(e) => setTyped(e.target.value)} /></label>
                  <button className="danger" type="submit" disabled={typed.trim() !== o.name}>Delete organization</button>
                </form>
              )}
          </div>
        </>
      )}
    </>
  );
}

const ORG_NAME = { pattern: "[a-z][a-z0-9\\-]{1,61}[a-z0-9]", title: "Lowercase letters, digits and hyphens" };

const ORG_TABS = [["members", "Members"], ["security", "Security"], ["maintenance", "Maintenance"], ["webhooks", "Webhooks"], ["activity", "Activity"], ["general", "General"]] as const;
type OrgTab = (typeof ORG_TABS)[number][0];

export function OrganizationPage() {
  useTitle("Organization");
  const me = useMe();
  const org = useQuery({ queryKey: ["org", me.org.id], queryFn: () => api<Org>("GET", "/orgs/" + me.org.id) });
  const canAdmin = ["owner", "admin"].includes(me.role);
  const tabs = canAdmin ? ORG_TABS : ORG_TABS.filter(([k]) => k === "members" || k === "maintenance");
  const [tab, setTab] = useHashTab<OrgTab>(tabs);

  // The organizations stay reachable when this one cannot be read, for example from an address
  // it does not accept: otherwise there is no way to another.
  if (org.isError) return <><LoadError error={org.error} /><YourOrganizations current={me.org.id} /></>;

  if (!org.data) return <Loading />;
  const o = org.data;
  return (
    <div>
      <PageHead title={<span>{o.name} <span className="badge">{o.plan}</span></span>} />
      <LimitNotices org={o} />
      <div className="card grid five">
        <Meter label="Databases" used={o.usage.databases} max={o.limits.max_databases} />
        <Meter label="Members" used={o.usage.members} max={o.limits.max_members} />
        <Meter label="Tokens" used={o.usage.tokens} max={o.limits.max_tokens} />
        <Meter label="Storage" used={o.usage.storage_bytes} max={o.limits.max_storage_bytes} show={human} />
        <Meter label="Queries this month" used={o.usage.queries_this_month} max={o.limits.max_queries_per_month} />
      </div>
      <Tabs tabs={tabs} tab={tab} onTab={setTab} />
      <div className="tabpanel" role="tabpanel" id={"panel-" + tab} aria-labelledby={"tab-" + tab}>
        {tab === "members" && <><Members o={o} canAdmin={canAdmin} />{canAdmin && <MemberAccess o={o} />}<YourOrganizations current={o.id} /></>}
        {tab === "security" && <><RequireMfa o={o} /><SingleSignOn o={o} /><AllowedAddresses o={o} /></>}
        {tab === "maintenance" && <WindowCard o={o} />}
        {tab === "webhooks" && <Webhooks o={o} />}
        {tab === "activity" && <Activity o={o} />}
        {tab === "general" && <General key={o.name} o={o} />}
      </div>
    </div>
  );
}

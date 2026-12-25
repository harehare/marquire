import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Outlet } from "react-router";
import { api } from "../api/client";
import { useDatabases } from "../api/hooks";
import { Scope, type ApiToken, type List, type TokenResult } from "../api/types";
import { useMe } from "../auth/session";
import { useConfirm } from "../components/dialog";
import { useFlash } from "../components/flash";
import { LoadError, Loading, PageHead, PageSub, Table, useTitle } from "../components/ui";
import { fmt } from "../lib/format";
import { useAction } from "../lib/hooks";

// The settings screens are narrower than the rest.
export const SettingsLayout = () => <div className="narrow"><Outlet /></div>;

export const SCOPE_HELP: [Scope, string][] = [
  [Scope.DbRead, "Run read-only queries: SELECT, SHOW, DESCRIBE."],
  [Scope.DbWrite, "Also add, change and delete documents and rows."],
  [Scope.DbAdmin, "Also change the schema (CREATE, DROP) and manage databases: delete, rotate keys."],
  [Scope.OrgAdmin, "Manage the organization: members, settings, every database. Cannot be limited to databases."],
];

// Checkboxes whose chosen values are kept in a Set.
export function useChecked(initial: string[] = []) {
  const [set, setSet] = useState(() => new Set(initial));
  const toggle = (v: string) => setSet((cur) => { const n = new Set(cur); if (n.has(v)) n.delete(v); else n.add(v); return n; });
  return { set, toggle, has: (v: string) => set.has(v), values: [...set] };
}

// When a token stops working, marked once that is near or past.
function Expiry({ at }: { at?: string | null }) {
  if (!at) return <>never</>;
  const left = Math.ceil((Date.parse(at) - Date.now()) / 86_400_000);
  return (
    <span title={fmt(at)}>
      {new Date(at).toLocaleDateString()}
      {Date.parse(at) <= Date.now() ? <> <span className="badge failed">expired</span></> : left <= 7 && <> <span className="badge creating">in {left} day{left === 1 ? "" : "s"}</span></>}
    </span>
  );
}

export function TokensPage() {
  useTitle("Tokens");
  const me = useMe();
  const run = useAction();
  const ask = useConfirm();
  const { say } = useFlash();
  const tokens = useQuery({ queryKey: ["tokens"], queryFn: () => api<List<ApiToken>>("GET", "/tokens?page_size=100") });
  const dbs = useDatabases();
  const [name, setName] = useState("");
  const scopes = useChecked([Scope.DbRead, Scope.DbWrite]);
  const only = useChecked();
  const [from, setFrom] = useState("");
  const [days, setDays] = useState("");
  const [fresh, setFresh] = useState<string | null>(null);

  if (tokens.isError) return <LoadError error={tokens.error} />;

  if (!tokens.data || !dbs.data) return <Loading />;
  const names = new Map(dbs.data.items.map((d) => [d.id, d.name]));

  const create = async () => {
    if (only.values.length && scopes.has(Scope.OrgAdmin)) { say("error", "A token limited to databases cannot hold org:admin."); return; }
    const body: Record<string, unknown> = { name, scopes: scopes.values };

    if (only.values.length) body.database_ids = only.values;
    const cidrs = from.split(/[\s,]+/).filter(Boolean);

    if (cidrs.length) body.allowed_cidrs = cidrs;

    if (days) body.expires_in_days = Number(days);
    await run(async () => { setFresh((await api<TokenResult>("POST", "/tokens", body)).secret); }, "Token created. Copy it now; it is shown only once.");
  };

  return (
    <div>
      <PageHead title="Tokens" />
      <PageSub>Tokens let your code call the API. Limit each one to the permissions and databases it needs.</PageSub>
      {fresh && <div className="notice">Copy this token now:<code className="secret">{fresh}</code></div>}
      <div className="card">
        <form onSubmit={(ev) => { ev.preventDefault(); void create(); }}>
          <div className="row">
            <label>New token<input placeholder="ci" required aria-label="token name" value={name} onChange={(e) => setName(e.target.value)} /></label>
            <button className="primary" disabled={!me.user.email_verified} type="submit">Create</button>
          </div>
          <div>
            <div className="muted gap-bottom">What it may do</div>
            <div className="checks">{SCOPE_HELP.map(([s]) => <label key={s}><input type="checkbox" checked={scopes.has(s)} onChange={() => scopes.toggle(s)} />{s}</label>)}</div>
          </div>
          <div>
            <div className="muted gap-bottom">Which databases (none checked means all of them)</div>
            {dbs.data.items.length
              ? <div className="checks">{dbs.data.items.map((d) => <label key={d.id}><input type="checkbox" checked={only.has(d.id)} onChange={() => only.toggle(d.id)} />{d.name}</label>)}</div>
              : <div className="muted">No databases yet.</div>}
          </div>
          <label>Expires
            <select aria-label="expires" value={days} onChange={(e) => setDays(e.target.value)}>
              <option value="">never</option>
              {[30, 90, 365].map((n) => <option key={n} value={n}>in {n} days</option>)}
            </select>
          </label>
          {days !== "" && <div className="muted">You get a mail 7 days before.</div>}
          <label>Where it may be used from (optional)
            <input placeholder="203.0.113.0/24, 198.51.100.9" aria-label="allowed addresses" autoComplete="off" value={from} onChange={(e) => setFrom(e.target.value)} />
          </label>
          <div className="muted">Addresses or CIDR ranges, for a token that CI or a server holds. Any other address gets 403. Empty means anywhere your organization allows.</div>
        </form>
      </div>
      <div className="card">
        <h2 className="sub">What each permission allows</h2>
        <table><tbody>{SCOPE_HELP.map(([s, t]) => <tr key={s}><td className="mono nowrap">{s}</td><td className="muted">{t}</td></tr>)}</tbody></table>
      </div>
      <div className="card">
        {tokens.data.items.length ? (
          <Table head={["Name", "Token", "Permissions", "Databases", "From", "Expires", "Last used", ""]}>
            {tokens.data.items.map((t) => (
              <tr key={t.id}>
                <td>{t.name}</td>
                <td className="mono">{t.prefix}…</td>
                <td className="muted">{t.scopes.join(" ")}</td>
                <td className="muted">{t.database_ids?.length ? t.database_ids.map((i) => names.get(i) || i.slice(0, 8) + "…").join(", ") : "all"}</td>
                <td className="muted">{t.allowed_cidrs?.length ? t.allowed_cidrs.join(", ") : "anywhere"}</td>
                <td className="muted"><Expiry at={t.expire_time} /></td>
                <td className="muted">{fmt(t.last_used_time)}</td>
                <td className="actions">
                  <button className="danger" onClick={async () => {
                    if (!(await ask(`Revoke ${t.name}?`, "Anything using this token stops working at once.", "Revoke token"))) return;
                    await run(() => api("DELETE", "/tokens/" + t.id));
                  }}>Revoke</button>
                </td>
              </tr>
            ))}
          </Table>
        ) : <div className="empty">No tokens.</div>}
      </div>
    </div>
  );
}


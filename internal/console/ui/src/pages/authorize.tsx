import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { api } from "../api/client";
import { useDatabases } from "../api/hooks";
import type { AuthorizationRequest, List, OrgSummary } from "../api/types";
import { useSession } from "../auth/session";
import { LoadError, Loading, Note, PageHead, useTitle } from "../components/ui";
import { useAction } from "../lib/hooks";

// An application (an MCP client) asks to use the person's documents. The request arrives sealed by
// the server; nothing shown or sent here can change who is asking or where the answer goes.
export function AuthorizePage() {
  useTitle("Allow access");
  const [params] = useSearchParams();
  const request = params.get("request") || "";
  const run = useAction();
  const { switchOrg } = useSession();
  const info = useQuery({ queryKey: ["authorization", request], queryFn: () => api<AuthorizationRequest>("GET", "/authorization-requests?request=" + encodeURIComponent(request)), retry: false });
  const orgs = useQuery({ queryKey: ["orgs"], queryFn: () => api<List<OrgSummary>>("GET", "/orgs") });
  const dbs = useDatabases();
  const [limit, setLimit] = useState(false);
  const [only, setOnly] = useState<string[]>([]);
  // Never ticked for the person: clients ask for writing whether or not they were set up for it.
  const [write, setWrite] = useState(false);

  // An address that names a database starts limited to it. One that is not here leaves nothing
  // chosen, so that it cannot turn into access to everything.
  const hint = info.data?.database;
  const items = dbs.data?.items;
  useEffect(() => {
    if (!items) return;
    setLimit(!!hint);
    setOnly(items.filter((d) => d.name === hint || d.id === hint).map((d) => d.id));
  }, [hint, items?.map((d) => d.id).join()]);

  if (info.isError) return <LoadError error={info.error} />;

  if (!info.data || !items) return <Loading />;
  const r = info.data;
  const decide = (approve: boolean) => run(async () => {
    const body = approve ? { request, approve, database_ids: limit ? only : [], write: r.write_requested && write } : { request, approve };
    location.assign((await api<{ redirect_to: string }>("POST", "/authorization-requests/decision", body)).redirect_to);
  });
  const toggle = (id: string) => setOnly((s) => (s.includes(id) ? s.filter((x) => x !== id) : [...s, id]));

  return (
    <div>
      <PageHead title="Allow access?" />
      <div className="card">
        <p><strong>{r.client_name}</strong> wants to use the documents of <strong>{r.org_name}</strong> as you.</p>
        {r.client_domain
          ? <p className="muted">Published by <span className="mono">{r.client_domain}</span>. The name is its own choice.</p>
          : <Note>Not verified: this application registered itself, so anyone could have chosen this name.</Note>}
        <p className="muted">Your answer is sent to <span className="mono">{r.redirect_host}</span>.</p>
        {r.loopback && <Note>That address is this computer. Continue only if you started connecting an application here just now.</Note>}
        {orgs.data && orgs.data.items.length > 1 && (
          <label>Organization
            <select value={r.org_id} onChange={(e) => { const o = orgs.data.items.find((x) => x.id === e.target.value); if (o) void run(() => switchOrg(o)); }}>
              {orgs.data.items.map((o) => <option key={o.id} value={o.id}>{o.name}</option>)}
            </select>
          </label>
        )}
        <div>
          <div className="muted gap-bottom">Which databases</div>
          <div className="checks">
            <label><input type="radio" name="which" checked={!limit} onChange={() => setLimit(false)} />All, including ones created later</label>
            <label><input type="radio" name="which" checked={limit} onChange={() => setLimit(true)} />Only these</label>
          </div>
          {limit && <div className="checks">{items.map((d) => <label key={d.id}><input type="checkbox" checked={only.includes(d.id)} onChange={() => toggle(d.id)} />{d.name}</label>)}</div>}
          {hint && !items.some((d) => d.name === hint || d.id === hint) && <Note kind="error">There is no database “{hint}” in this organization.</Note>}
        </div>
        <div>
          <div className="muted gap-bottom">What it may do</div>
          <p>Read and query documents.</p>
          {r.write_requested && <div className="checks"><label><input type="checkbox" checked={write} onChange={() => setWrite(!write)} />Also create, change and delete them</label></div>}
        </div>
        <div className="toolbar gap-top">
          <button className="primary" type="button" disabled={limit && only.length === 0} onClick={() => void decide(true)}>Allow</button>
          <button className="secondary" type="button" onClick={() => void decide(false)}>Deny</button>
        </div>
      </div>
    </div>
  );
}

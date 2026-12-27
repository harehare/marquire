import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router";
import { api } from "../api/client";
import type { Hit } from "../api/docs";
import { useMe } from "../auth/session";
import { LoadError, Note, PageHead, PageSub, useTitle } from "../components/ui";
import { snippet } from "../lib/search";
import { databasePath } from "../routes";

interface Named { database_id: string; name: string }
interface Found {
  databases: (Named & { items: Hit[] })[];
  skipped: (Named & { reason: "not_running" | "too_many" })[];
  failed: (Named & { status: number; detail: string })[];
}

const EACH = 5;
const count = (n: number, what: string) => `${n} ${what}${n === 1 ? "" : "s"}`;
const names = (l: Named[]) => l.map((d) => d.name).join(", ");

// Search of every database. The words are in the address; it runs when asked for here or from
// "Go to…", not because a link was opened: each database searched counts as a query.
export function SearchPage() {
  useTitle("Search");
  const me = useMe();
  const navigate = useNavigate();
  const query = useSearchParams()[0].get("q")?.trim() ?? "";
  const { state } = useLocation() as { state: { run?: boolean } | null };
  const off = !me.user.email_verified;
  const [edited, setEdited] = useState<{ from: string; text: string } | null>(null);
  const typed = edited?.from === query ? edited.text : query; // "Go to…" can change the words under it
  const [woken, setWoken] = useState<string | null>(null); // the words sleeping databases were started for

  const ask = (body: object) => api<Found>("POST", "/search", { query, limit: EACH, ...body });
  const first = useQuery({ queryKey: ["sql", "all", me.org.id, query], enabled: !off && !!query && !!state?.run, staleTime: Infinity, retry: false,
    queryFn: async () => ({ words: query, ...(await ask({})) }), placeholderData: keepPreviousData });
  const asleep = first.data?.skipped.filter((d) => d.reason === "not_running") ?? [];
  const rest = useQuery({ queryKey: ["sql", "all", me.org.id, query, "woken"], enabled: woken === query && !first.isPlaceholderData && asleep.length > 0, staleTime: Infinity, retry: false,
    queryFn: () => ask({ wake: true, database_ids: asleep.map((d) => d.database_id) }) });

  const search = (e: FormEvent) => {
    e.preventDefault();
    const q = typed.trim();
    setWoken(null);

    if (q === query && state?.run) void first.refetch();
    else void navigate({ search: "?q=" + encodeURIComponent(q) }, { state: { run: true } });
  };

  const late = woken === query ? rest.data : undefined;
  const found = first.data;
  const searched = [...(found?.databases ?? []), ...(late?.databases ?? [])];
  const failed = [...(found?.failed ?? []), ...(late?.failed ?? [])];
  const left = late ? late.skipped : asleep;
  const over = found?.skipped.filter((d) => d.reason === "too_many") ?? [];
  const hits = searched.filter((d) => d.items.length > 0);
  const words = found?.words ?? query;

  return (
    <div>
      <PageHead title="Search" />
      <PageSub>Find words in the documents of every database of {me.org.name}. Branches are left out.</PageSub>
      <div className="card">
        <form className="toolbar" onSubmit={search}>
          <span className="grow"><input type="search" autoFocus placeholder="Words to find in the documents" aria-label="search every database" autoComplete="off" value={typed} onChange={(e) => setEdited({ from: query, text: e.target.value })} /></span>
          <button className="primary" type="submit" disabled={off || !typed.trim()}>Search</button>
        </form>
        <div className="muted">Each database searched counts as one query.</div>
      </div>
      {first.isError && <LoadError error={first.error} />}
      {first.isFetching && !found && <div className="muted" role="status">Searching…</div>}
      {found && !first.isError && (
        <div className={first.isFetching ? "busy" : undefined} aria-busy={first.isFetching}>
          {left.length > 0 && (
            <Note>
              <strong>{count(left.length, "database")} not searched</strong>, because {left.length === 1 ? "it is" : "they are"} not running: {names(left)}.{" "}
              {!late && <button className="secondary small" type="button" disabled={rest.isFetching} onClick={() => { if (woken === query) void rest.refetch(); else setWoken(query); }}>{rest.isFetching ? "Starting and searching…" : `Start and search ${left.length === 1 ? "it" : "them"}`}</button>}
            </Note>
          )}
          {rest.isError && <Note kind="error">{rest.error.message}</Note>}
          {over.length > 0 && <Note>One search covers 100 databases. Not searched: {names(over)}.</Note>}
          {failed.map((d) => <Note key={d.database_id} kind="error">{d.name} could not be searched: {d.detail}</Note>)}
          <p className="muted" role="status">{hits.length ? `Found in ${hits.length} of ${count(searched.length, "database")} searched.` : `Nothing matches in the ${count(searched.length, "database")} searched.`}</p>
          {hits.map((d) => (
            <section className="card" key={d.database_id} aria-label={d.name}>
              <div className="toolbar">
                <h2 className="sub grow"><Link to={databasePath(me.org.id, d.database_id)}>{d.name}</Link></h2>
                {d.items.length === EACH && <Link to={{ pathname: databasePath(me.org.id, d.database_id), search: "?q=" + encodeURIComponent(words), hash: "search" }} state={{ run: true }}>All matches here</Link>}
              </div>
              <ul className="plain hits">
                {d.items.map((h, i) => (
                  <li key={i}>
                    <div className="hit-where">
                      <Link className="link" to={{ pathname: databasePath(me.org.id, d.database_id), search: "?doc=" + encodeURIComponent(h.path).replaceAll("%2F", "/"), hash: "documents" }} state={{ at: { pre: h.pre } }}>{h.path}</Link>
                      {h.section && <span className="muted">{h.section}</span>}<span className="badge chip">{h.block_type}</span>
                    </div>
                    <div>{snippet(h.content, words).map((s, j) => s.hit ? <mark key={j}>{s.text}</mark> : <span key={j}>{s.text}</span>)}</div>
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </div>
      )}
    </div>
  );
}

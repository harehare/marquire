import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { App } from "./App";
import { SessionProvider } from "./auth/session";
import { ConfirmProvider } from "./components/dialog";
import { FlashProvider } from "./components/flash";

const me = {
  user: { id: "u1", email: "a@example.com", email_verified: true },
  org: { id: "o1", name: "acme", plan: "free", usage: { databases: 1, members: 1, tokens: 0, queries_this_month: 3, storage_bytes: 0 }, limits: { max_databases: 5, max_members: 3, max_tokens: 10, max_queries_per_month: 1000, max_storage_bytes: 100000000 } },
  role: "owner",
};
const dbs = { items: [{ id: "d1", name: "notes", state: "active", mqdb_version: "0.4", create_time: "2026-01-01T00:00:00Z" }] };

function mockApi(extra: Record<string, unknown> = {}) {
  const routes: Record<string, unknown> = Object.defineProperties({
    "GET /config.json": {}, "GET /v1/oauth/providers": { items: [] }, "GET /v1/me": me, "GET /v1/databases": dbs, "GET /v1/databases/d1/access": { items: [] },
    "GET /v1/usage": { month: "2026-12", queries_limit: 1000, days: [], totals: { queries: 3, errors: 0, bytes_out: 0, running_seconds: 0 }, databases: [{ database_id: "d1", document_count: 2, size_bytes: 2048, queries: 3, errors: 0, bytes_out: 0, running_seconds: 0 }] },
  } as Record<string, unknown>, Object.getOwnPropertyDescriptors(extra));
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const key = `${init?.method ?? "GET"} ${url.split("?")[0]}`;
    calls.push(key);
    const body = routes[`${init?.method ?? "GET"} ${url}`] ?? routes[key];

    if (body === undefined) return new Response(JSON.stringify({ title: "not found" }), { status: 404 });
    return new Response(JSON.stringify(body), { status: 200 });
  }));
  return calls;
}

function mount(path: string) {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[path]}>
        <FlashProvider><ConfirmProvider><SessionProvider><App /></SessionProvider></ConfirmProvider></FlashProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => { sessionStorage.clear(); localStorage.clear(); });
afterEach(() => vi.unstubAllGlobals());

describe("console", () => {
  it("shows the log-in screen when signed out", async () => {
    mockApi();
    mount("/databases");
    expect(await screen.findByLabelText("Email")).toBeInTheDocument();
    expect(screen.getByLabelText("Email")).toBeInTheDocument();
  });

  it("restores a deleted database", async () => {
    const calls = mockApi({
      "GET /v1/databases?deleted=true&page_size=100": { items: [{ ...dbs.items[0], id: "d9", name: "gone", state: "deleted", purge_time: "2026-01-08T00:00:00Z" }] },
      "POST /v1/databases/d9/undelete": { ...dbs.items[0], id: "d9", name: "gone" },
    });
    sessionStorage.setItem("marquire.session", "s3");
    mount("/databases");
    await userEvent.click(await screen.findByRole("button", { name: "restore gone" }));
    await waitFor(() => expect(calls).toContain("POST /v1/databases/d9/undelete"));
  });

  it("signs in and lists databases", async () => {
    mockApi({ "POST /v1/login": { token: { secret: "", token: { id: "t1" } } } });
    mount("/login");
    await userEvent.type(await screen.findByLabelText("Email"), "a@example.com");
    await userEvent.type(screen.getByLabelText("Password"), "correct horse battery");
    await userEvent.click(screen.getAllByRole("button", { name: "Log in" }).find((b) => b.getAttribute("type") === "submit")!);
    expect(await screen.findByRole("heading", { name: "Databases" })).toBeInTheDocument();
    expect((await screen.findAllByText("notes")).length).toBeGreaterThan(0);
    expect(sessionStorage.getItem("marquire.session")).toBe("t1");
  });

  it("opens a database with its sections and runs a query", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({
      "GET /v1/databases/d1": dbs.items[0],
      "GET /v1/databases/d1/backups": { items: [] },
      "GET /v1/databases/d1/backup-policy": { enabled: false, interval_seconds: 86400, retain: 7 },
      "POST /v1/databases/d1/sql": [{ path: "a.md" }],
    });
    mount("/databases/d1");
    expect(await screen.findByRole("tab", { name: "Query" })).toBeInTheDocument();

    for (const n of ["Overview", "Insights", "Documents", "Branches", "Backups", "Connect", "Settings"]) expect(screen.getByRole("tab", { name: n })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("tab", { name: "Query" }));
    await userEvent.type(screen.getByRole("textbox", { name: "Query" }), "SELECT path FROM documents");
    await userEvent.click(screen.getByRole("button", { name: "Run" }));
    await waitFor(() => expect(screen.getByRole("cell", { name: "a.md" })).toBeInTheDocument());
  });

  it("keeps the last result while a query runs, and can stop waiting", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ "GET /v1/databases/d1": dbs.items[0], "POST /v1/databases/d1/sql": [{ path: "a.md" }] });
    mount("/databases/d1#query");
    await userEvent.type(await screen.findByRole("textbox", { name: "Query" }), "SELECT path FROM documents");
    await userEvent.click(screen.getByRole("button", { name: "Run" }));
    await screen.findByRole("cell", { name: "a.md" });
    const answered = globalThis.fetch;
    vi.stubGlobal("fetch", (url: string, init?: RequestInit) => !init?.signal ? answered(url, init)
      : new Promise<Response>((_, reject) => init.signal!.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")))));
    await userEvent.click(screen.getByRole("button", { name: "Run" }));
    expect(screen.getByRole("cell", { name: "a.md" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(await screen.findByText(/Stopped waiting/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Run" })).toBeEnabled();
  });

  it("keeps what was being written, reads a whole row and goes to where a mistake is", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    localStorage.setItem("marquire.draft.d1", JSON.stringify([{ text: "SELEC 1", id: null }]));
    mockApi({ "GET /v1/databases/d1": dbs.items[0], "POST /v1/databases/d1/sql": [{ path: "a.md", title: "A" }] });
    mount("/databases/d1#query");
    const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Query" });
    expect(box).toHaveValue("SELEC 1");
    await userEvent.click(screen.getByRole("button", { name: "Run" }));
    await userEvent.click(await screen.findByRole("button", { name: "Read row 1" }));
    expect(screen.getByRole("heading", { name: "Row 1" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Close" }));
    const answered = globalThis.fetch;
    vi.stubGlobal("fetch", (url: string, init?: RequestInit) => String(init?.body).includes("SELEC")
      ? Promise.resolve(new Response(JSON.stringify({ detail: "found: SELEC at Line: 1, Column: 3" }), { status: 400 })) : answered(url, init));
    await userEvent.click(screen.getByRole("button", { name: "Run" }));
    await screen.findByRole("alert");
    expect(box.selectionStart).toBe(2);
    expect(box.selectionEnd).toBe(2);
  });

  it("searches the documents and says which section a match is in", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({
      "GET /v1/databases/d1": dbs.items[0],
      "POST /v1/databases/d1/search": { items: [{ path: "ops.md", section: "deploy/rollback", block_type: "paragraph", content: "run the rollback", depth: 0, lang: "", pre: 5, score: 1 }] },
    });
    mount("/databases/d1");
    await userEvent.click(await screen.findByRole("tab", { name: "Search" }));
    await userEvent.type(screen.getByLabelText("search documents"), "rollback{Enter}");
    expect(await screen.findByText("deploy/rollback")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "ops.md" })).toBeInTheDocument();
    const [, init] = vi.mocked(fetch).mock.calls.find(([u]) => String(u).endsWith("/search"))!;
    expect(JSON.parse(String(init?.body))).toEqual({ query: "rollback", limit: 50 });
    await userEvent.click(screen.getByRole("tab", { name: "Settings" }));
    await userEvent.click(screen.getByRole("button", { name: "Search by meaning" }));
    await waitFor(() => {
      const patch = vi.mocked(fetch).mock.calls.find(([, i]) => i?.method === "PATCH");
      expect(JSON.parse(String(patch?.[1]?.body))).toEqual({ config: { semantic_search: true } });
    });
  });

  it("shows what a database was asked, by the shape of the statement", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({
      "GET /v1/databases/d1": dbs.items[0],
      "GET /v1/databases/d1/insights": { from: "2026-01-01", to: "2026-01-07", retention_days: 30, items: [
        { shape_id: "a", shape: "select path from documents where path = ?", queries: 1200, errors: 3, total_ms: 90000, avg_ms: 75, max_ms: 2400, bytes_out: 5000 }] },
    });
    mount("/databases/d1");
    await userEvent.click(await screen.findByRole("tab", { name: "Insights" }));
    expect(await screen.findByText("select path from documents where path = ?")).toBeInTheDocument();
    expect(screen.getByText("1,200")).toBeInTheDocument();
    expect(screen.getByText("1.5 min")).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText("order by"), "count");
    await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([u]) => String(u).includes("insights?sort=count"))).toBe(true));
  });

  it("keeps searches only when asked, and shows what found nothing", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const kept = { ...dbs.items[0], config: { search_log: true } };
    mockApi({
      "GET /v1/databases/d1": kept,
      "GET /v1/databases/d1/insights": { from: "2026-01-01", to: "2026-01-07", retention_days: 30, items: [] },
      "GET /v1/databases/d1/searches": { enabled: true, from: "2026-01-01", to: "2026-01-07", retention_days: 30, items: [{ query: "vpn", searches: 4, empty: 3 }] },
      "PATCH /v1/databases/d1": { id: "op1", state: "succeeded" }, "GET /v1/operations/op1": { id: "op1", state: "succeeded" },
    });
    mount("/databases/d1");
    await userEvent.click(await screen.findByRole("tab", { name: "Insights" }));
    expect(await screen.findByRole("cell", { name: "vpn" })).toBeInTheDocument();
    await userEvent.click(screen.getByLabelText("Found nothing"));
    await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([x]) => String(x).includes("searches?empty=true"))).toBe(true));
    await userEvent.click(screen.getByRole("button", { name: "Stop and delete" }));
    await waitFor(() => {
      const patch = vi.mocked(fetch).mock.calls.find(([, i]) => i?.method === "PATCH");
      expect(JSON.parse(String(patch?.[1]?.body))).toEqual({ config: { search_log: false } });
    });
  });

  it("merges a branch, and shows the documents that conflict", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const branch = { ...dbs.items[0], branch: { database_id: "d0", expire_time: "2026-02-01T00:00:00Z", shares_pages: true } };
    mockApi({
      "GET /v1/databases/d1": branch,
      "GET /v1/databases/d1/backups": { items: [] },
      "GET /v1/databases/d1/backup-policy": { enabled: false, interval_seconds: 86400, retain: 7 },
      "POST /v1/databases/d1/merge": { id: "op1", state: "pending" },
      "GET /v1/operations/op1": { id: "op1", state: "failed", error: { detail: "merge conflict, nothing was merged:\n  a.md: changed differently on both sides" } },
    });
    mount("/databases/d1");
    await userEvent.click(await screen.findByRole("tab", { name: "Branches" }));
    await userEvent.click(await screen.findByRole("button", { name: "Merge into source…" }));
    await userEvent.click(screen.getByRole("button", { name: "Stop both and merge" }));
    expect(await screen.findByText(/a\.md: changed differently on both sides/)).toBeInTheDocument();
  });

  const plain = { "GET /v1/databases/d1/backups": { items: [] }, "GET /v1/databases/d1/backup-policy": { enabled: false, interval_seconds: 86400, retain: 7 } };
  const sharing = { ...dbs.items[0], branch: { database_id: "d0", expire_time: "2026-02-01T00:00:00Z", shares_pages: true } };
  const patches = () => vi.mocked(fetch).mock.calls.filter(([, i]) => i?.method === "PATCH").map(([u, i]) => [String(u), JSON.parse(String(i!.body))]);
  const posts = (suffix: string) => vi.mocked(fetch).mock.calls.filter(([u, i]) => String(u).endsWith(suffix) && i?.method === "POST").map(([, i]) => (i?.body ? JSON.parse(String(i.body)) : null));
  const settings = async () => { await userEvent.click(await screen.findByRole("tab", { name: "Settings" })); };
  const branches = async () => { await userEvent.click(await screen.findByRole("tab", { name: "Branches" })); };

  const row = { path: "a.md", title: "A", tags: "[]", block_count: 3, code_languages: "[]", block_type: "heading", lang: null, n: 3 };

  it("reads a document beside its folders, and follows a link to another", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ "GET /v1/databases/d1": dbs.items[0] });
    const list = ["guides/start.md", "reference/api.md"].map((path) => ({ ...row, path, tags: '["ops"]' }));
    const blocks = (path: string) => path === "guides/start.md"
      ? [{ pre: 1, block_type: "paragraph", content: "See the API or the moon.", depth: 0, lang: null, properties: { links: [["link", "../reference/api.md", "the API", ""], ["link", "moon.md", "the moon", ""]] } }]
      : [{ pre: 1, block_type: "heading", content: "Errors", depth: 1, lang: null, properties: '{"slug":"errors"}' }];
    const other = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (url, init) => {
      if (!String(url).endsWith("/sql")) return other(url, init);
      const { query } = JSON.parse(String(init?.body)) as { query: string };
      const path = /d\.path = '([^']*)'/.exec(query)?.[1];
      return new Response(JSON.stringify(query.includes("FROM links") ? [] : path ? blocks(path) : list));
    });
    mount("/databases/d1#documents");
    await userEvent.click(await screen.findByRole("button", { name: "guides/start.md" }));
    expect(await screen.findByText("the moon")).toHaveAttribute("title", "moon.md is not in this database");
    await userEvent.click(screen.getByRole("button", { name: "the API" }));
    expect(await screen.findByRole("heading", { name: "Errors" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "reference/api.md" })).toHaveAttribute("aria-current", "true");
    await userEvent.type(screen.getByLabelText("filter documents"), "start");
    expect(screen.queryByRole("button", { name: "reference/api.md" })).toBeNull();
    expect(screen.getByText("1 of 2 documents")).toBeInTheDocument();
  });

  it("saves a query and shares it, opens one from a link without running it, and moves the browser's own", async () => {
    HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) { this.open = true; };
    sessionStorage.setItem("marquire.session", "s3");
    localStorage.setItem("marquire.saved.d1", JSON.stringify([{ name: "old", text: "SELECT 0" }]));
    const theirs = { id: "q1", name: "Stale pages", query: "SELECT path FROM documents", visibility: "organization", mine: false, author: "bob@example.com", create_time: "2026-01-01T00:00:00Z", update_time: "2026-01-01T00:00:00Z" };
    mockApi({ "GET /v1/databases/d1": dbs.items[0], "GET /v1/databases/d1/queries": { items: [theirs] }, "POST /v1/databases/d1/queries": { ...theirs, id: "q2", name: "Mine", mine: true }, "POST /v1/databases/d1/sql": [{ table: "documents", kind: "built-in" }] });
    mount("/databases/d1?saved=q1#query");
    const box = await screen.findByRole("textbox", { name: "Query" });
    await waitFor(() => expect(box).toHaveValue(theirs.query));
    expect(screen.getByText("Shared by bob@example.com")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
    const sent = (path: string) => vi.mocked(fetch).mock.calls.filter(([u, i]) => u === path && i?.method === "POST").map(([, i]) => JSON.parse(String(i?.body)) as Record<string, unknown>);
    expect(sent("/v1/databases/d1/sql")).toEqual([{ query: "SHOW TABLES" }]);

    await userEvent.click(screen.getByRole("button", { name: "Save as new…" }));
    await userEvent.type(screen.getByLabelText("Name"), "Mine");
    expect(screen.getByRole("radio", { name: /Only me/ })).toBeChecked();
    await userEvent.click(screen.getAllByRole("radio")[1]);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent("/v1/databases/d1/queries")).toEqual([{ name: "Mine", query: theirs.query, visibility: "organization" }]));

    await userEvent.click(screen.getByRole("button", { name: "Move to my account" }));
    await waitFor(() => expect(screen.queryByText("Saved in this browser")).toBeNull());
    expect(sent("/v1/databases/d1/queries")[1]).toEqual({ name: "old", query: "SELECT 0" });
    expect(localStorage.getItem("marquire.saved.d1")).toBe("[]");
  });

  it("runs someone else's saved query as read-only until told otherwise, from the history and after a reload too", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const q = (id: string, mine: boolean) => ({ id, name: id, query: `DELETE FROM ${id}`, visibility: "organization", mine, author: "bob@example.com", create_time: "2026-01-01T00:00:00Z", update_time: "2026-01-01T00:00:00Z" });
    const api = { "GET /v1/databases/d1": dbs.items[0], "GET /v1/databases/d1/queries": { items: [q("theirs", false), q("own", true)] }, "POST /v1/databases/d1/sql": [] };
    mockApi(api);
    const ran = () => vi.mocked(fetch).mock.calls.filter(([u, i]) => u === "/v1/databases/d1/sql" && String(i?.body).includes("DELETE")).map(([, i]) => new Headers(i?.headers).get("X-Marquire-Read-Only"));
    const run = async (n: number) => { await userEvent.click(screen.getByRole("button", { name: "Run" })); await waitFor(() => expect(ran()).toHaveLength(n)); await screen.findByRole("button", { name: "Run" }); return ran()[n - 1]; };
    const allow = () => screen.queryByRole("checkbox", { name: /Let this query change data/ });

    const view = mount("/databases/d1#query");
    await userEvent.click(await screen.findByRole("button", { name: "theirs" }));
    expect(await run(1)).toBe("true");
    await userEvent.click(allow()!);
    expect(await run(2)).toBeNull();

    await userEvent.click(screen.getByRole("button", { name: "own" }));
    expect(allow()).toBeNull();
    expect(await run(3)).toBeNull();

    await userEvent.click(screen.getByRole("button", { name: "DELETE FROM theirs" })); // in the history
    expect(allow()).not.toBeChecked();
    expect(await run(4)).toBe("true");
    view.unmount();
    vi.unstubAllGlobals();

    // Reloaded, and the list of saved queries does not load: whose it is is not known.
    mockApi({ ...api, "GET /v1/databases/d1/queries": undefined });
    mount("/databases/d1#query");
    await waitFor(async () => expect(await screen.findByRole("textbox", { name: "Query" })).toHaveValue("DELETE FROM theirs"));
    expect(await run(1)).toBe("true");
  });

  it("searches every database when asked, not because a link was opened, and starts the sleeping ones on request", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const hit = (path: string) => ({ path, section: "undo", block_type: "paragraph", content: "How to rollback.", depth: 0, lang: "", pre: 2, score: 1 });
    mockApi();
    const other = vi.mocked(fetch).getMockImplementation()!;
    const asked: Record<string, unknown>[] = [];
    vi.mocked(fetch).mockImplementation(async (url, init) => {
      if (url !== "/v1/search") return other(url, init);
      const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
      asked.push(body);
      return new Response(JSON.stringify(body.wake
        ? { databases: [{ database_id: "d3", name: "archive", items: [hit("old.md")], semantic: false }], skipped: [], failed: [] }
        : { databases: [{ database_id: "d1", name: "docs", items: [hit("ops/deploy.md")], semantic: false }, { database_id: "d2", name: "notes", items: [], semantic: false }], skipped: [{ database_id: "d3", name: "archive", reason: "not_running" }], failed: [] }));
    });
    mount("/search?q=rollback");
    const box = await screen.findByRole("searchbox", { name: "search every database" });
    expect(box).toHaveValue("rollback");
    expect(asked).toEqual([]);

    await userEvent.click(screen.getByRole("button", { name: "Search" }));
    expect(await screen.findByRole("link", { name: "ops/deploy.md" })).toHaveAttribute("href", "/orgs/o1/databases/d1?doc=ops/deploy.md#documents");
    expect(screen.getByText("Found in 1 of 2 databases searched.")).toBeInTheDocument();
    expect(screen.getByText("1 database not searched")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Start and search it" }));
    expect(await screen.findByRole("link", { name: "old.md" })).toBeInTheDocument();
    expect(screen.queryByText(/not searched/)).toBeNull();
    expect(asked).toEqual([{ query: "rollback", limit: 5 }, { query: "rollback", limit: 5, wake: true, database_ids: ["d3"] }]);
  });

  it("shows what a document was, puts a version back, and restores a deleted one", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({
      "GET /v1/databases/d1": { ...dbs.items[0], config: { document_history: true } },
      "GET /v1/databases/d1/documents/history": { path: "a.md", items: [
        { version: "v2", time: "2026-01-02T00:00:00Z", kind: "write", size: 9 }, { version: "v1", time: "2026-01-01T00:00:00Z", kind: "write", size: 9 }] },
      "GET /v1/databases/d1/documents/content?path=a.md&version=v1": { path: "a.md", content: "# A\n\nold\n" },
      "GET /v1/databases/d1/documents/content?path=a.md&version=v2": { path: "a.md", content: "# A\n\nnew\n" },
      "GET /v1/databases/d1/documents/deleted": { items: [{ path: "gone.md", delete_time: "2026-01-02T00:00:00Z" }] },
      "POST /v1/databases/d1/documents/restore": { path: "a.md" },
      "POST /v1/databases/d1/sql": [{ path: "a.md", title: "A", tags: "[]", block_count: 1, code_languages: "[]" }],
    });
    const restored = () => vi.mocked(fetch).mock.calls.filter(([u]) => String(u).endsWith("/documents/restore")).map(([, i]) => JSON.parse(String(i?.body)));
    mount("/databases/d1?doc=a.md#documents");
    await userEvent.click(await screen.findByRole("button", { name: "History" }));
    await userEvent.click((await screen.findAllByRole("button", { name: "Show changes" }))[0]!);
    const patch = await screen.findByLabelText(/^changes of/);
    expect(patch).toHaveTextContent("-old");
    expect(patch).toHaveTextContent("+new");
    const back = screen.getAllByRole("button", { name: /^restore the version/ });
    expect(back).toHaveLength(1); // not the newest: that is what is there
    await userEvent.click(back[0]!);
    await waitFor(() => expect(restored()).toEqual([{ path: "a.md", version: "v1" }]));

    await userEvent.click(screen.getByText("Deleted documents"));
    await userEvent.click(await screen.findByRole("button", { name: "restore gone.md" }));
    await waitFor(() => expect(restored()).toHaveLength(2));
    expect(restored()[1]).toEqual({ path: "gone.md" });
  });

  it("does not call a database empty before its size was measured", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const unmeasured = { month: "2026-12", queries_limit: 1000, days: [], totals: { queries: 0, errors: 0, bytes_out: 0, running_seconds: 0 }, databases: [{ database_id: "d1", document_count: 0, queries: 0, errors: 0, bytes_out: 0, running_seconds: 0 }] };
    mockApi({ "GET /v1/databases/d1": dbs.items[0], "GET /v1/usage": unmeasured, "POST /v1/databases/d1/sql": [row] });
    const view = mount("/databases/d1");
    expect(await screen.findByText("Largest documents")).toBeInTheDocument();
    expect(screen.queryByText("This database is empty")).toBeNull();
    view.unmount();
    vi.unstubAllGlobals();

    mockApi({ "GET /v1/databases/d1": dbs.items[0], "POST /v1/databases/d1/sql": [] });
    mount("/databases/d1");
    expect(await screen.findByText("This database is empty")).toBeInTheDocument();
  });

  it("opens a new database and leads from empty to a first query", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    let filled = false;
    const calls = mockApi({
      "GET /v1/databases": { items: [] }, "POST /v1/databases": { id: "op1", resource: "databases/d1" }, "GET /v1/databases/d1": { ...dbs.items[0], create_time: new Date().toISOString() },
      get "PUT /v1/databases/d1/documents"() { filled = true; return {}; },
      get "POST /v1/databases/d1/sql"() { return filled ? [row] : []; },
      "GET /v1/databases/d1/metrics": { range: "24h", step_seconds: 60, points: [] },
    });
    mount("/databases");
    await userEvent.type(await screen.findByLabelText("database name"), "notes");
    await userEvent.click(screen.getByRole("button", { name: "Create database" }));
    expect(await screen.findByText("This database is empty")).toBeInTheDocument();
    expect(screen.queryByText("Largest documents")).toBeNull();
    expect(screen.queryByRole("group", { name: "range" })).toBeNull();
    expect(screen.getByRole("button", { name: "Headings" })).toBeDisabled();

    await userEvent.click(screen.getByRole("button", { name: "Add sample documents" }));
    expect(await screen.findByText("Now try a query")).toBeInTheDocument();
    expect(await screen.findByText("Largest documents")).toBeInTheDocument();
    expect(await screen.findByText(/first reading comes within/)).toBeInTheDocument();
    expect(calls.filter((c) => c === "PUT /v1/databases/d1/documents")).toHaveLength(3);

    await userEvent.click(screen.getByRole("button", { name: "Headings" }));
    await userEvent.click(screen.getByRole("button", { name: "Run" }));
    await userEvent.click(screen.getByRole("tab", { name: "Overview" }));
    expect(await screen.findByText("Ready to use")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Hide" }));
    expect(screen.queryByText("Ready to use")).toBeNull();
  });

  it("shows what is wrong with a database, and lets a person mute the mail", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const alert = { kind: "backup.failed", database_id: "d1", title: "The last backup of notes failed", detail: "It has no good backup.", open_time: "2026-12-24T00:00:00Z" };
    const calls = mockApi({
      "GET /v1/alerts": { items: [alert, { ...alert, kind: "storage.near", database_id: undefined, title: "acme has used over 80%" }] },
      "GET /v1/sessions": { items: [] }, "GET /v1/grants": { items: [] }, "GET /v1/me/notifications": { usage: true, backups: true, databases: false }, "PUT /v1/me/notifications": {},
    });
    const view = mount("/databases");
    expect(await screen.findByText("The last backup of notes failed.")).toBeInTheDocument();
    expect(screen.queryByText(/acme has used over/)).toBeNull();
    expect(screen.getByRole("link", { name: "Open" })).toHaveAttribute("href", "/orgs/o1/databases/d1#backups");
    view.unmount();

    mount("/settings/account");
    expect(await screen.findByRole("checkbox", { name: /^Databases/ })).not.toBeChecked();
    await userEvent.click(screen.getByRole("checkbox", { name: /^Backups/ }));
    await waitFor(() => expect(calls).toContain("PUT /v1/me/notifications"));
    expect(vi.mocked(fetch).mock.calls.find((c) => c[1]?.method === "PUT")![1]!.body).toBe(JSON.stringify({ usage: true, backups: false, databases: false }));
  });

  it("deletes a database from its settings, once confirmed", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) { this.open = true; };
    const calls = mockApi({ "GET /v1/databases/d1": dbs.items[0], "DELETE /v1/databases/d1": { id: "op1", state: "pending" } });
    mount("/databases/d1#settings");
    await userEvent.click(await screen.findByRole("button", { name: "Delete database notes" }));
    expect(calls).not.toContain("DELETE /v1/databases/d1");
    await userEvent.click(screen.getAllByRole("button", { name: "Delete database" }).at(-1)!);
    expect(await screen.findByRole("heading", { name: "Databases" })).toBeInTheDocument();
    expect(calls).toContain("DELETE /v1/databases/d1");
  });

  it("does not offer to delete a protected database", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ "GET /v1/databases/d1": { ...dbs.items[0], config: { require_review: true } } });
    mount("/databases/d1#settings");
    expect(await screen.findByRole("button", { name: "Delete database notes" })).toBeDisabled();
  });

  it("jumps to a section of a database from the keyboard", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) { this.open = true; };
    mockApi({ "GET /v1/databases/d1": dbs.items[0] });
    mount("/databases");
    await screen.findByRole("heading", { name: "Databases" });
    await userEvent.keyboard("{Control>}k{/Control}");
    await userEvent.type(await screen.findByLabelText("go to"), "notes conn{Enter}");
    expect(await screen.findByRole("tab", { name: "Connect" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByLabelText("go to")).toBeNull();
  });

  it("keeps the theme that was chosen", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi();
    mount("/databases");
    await userEvent.click(await screen.findByRole("button", { name: /a@example.com/ }));
    await userEvent.click(screen.getByRole("menuitemradio", { name: "Light" }));
    expect(document.documentElement.style.colorScheme).toBe("light");
    expect(localStorage.getItem("marquire.theme")).toBe("light");
    await userEvent.click(screen.getByRole("menuitemradio", { name: "System" }));
    expect(document.documentElement.style.colorScheme).toBe("");
  });

  it("marks a branch and names its source, in the sidebar and on its page", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const source = dbs.items[0];
    const branch = { ...source, id: "d9", name: "preview", branch: { database_id: source.id, expire_time: "2027-01-01T00:00:00Z" } };
    mockApi({ ...plain, "GET /v1/databases": { items: [branch, source] }, "GET /v1/databases/d9": branch });
    mount("/databases/d9");
    expect(await screen.findByText(/This is a branch of/)).toBeInTheDocument();
    const links = await screen.findByRole("navigation", { name: "Main" });
    await waitFor(() => expect([...links.querySelectorAll(".side-dbs a")].map((a) => a.textContent)).toEqual([source.name, "preview (branch)"]));
    expect(links.querySelector("a.branch")).toHaveAttribute("title", `preview, a branch of ${source.name}`);
  });

  it("protects a database, and says so once it is", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ ...plain, "GET /v1/databases/d1": dbs.items[0], "PATCH /v1/databases/d1": { id: "op1", state: "pending" } });
    mount("/databases/d1");
    await settings();
    expect(await screen.findByText(/Open to writes/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Protect" }));
    await waitFor(() => expect(patches()).toEqual([["/v1/databases/d1", { config: { protected: true } }]]));
    expect(await screen.findByText("Protection is being turned on.")).toBeInTheDocument();
    const sent = vi.mocked(fetch).mock.calls.find(([, i]) => i?.method === "PATCH")![1]!.headers;
    expect(sent).toHaveProperty("Idempotency-Key");
    expect(sent).toHaveProperty("If-Match");
  });

  it("unprotects a protected database", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ ...plain, "GET /v1/databases/d1": { ...dbs.items[0], config: { protected: true } }, "PATCH /v1/databases/d1": { id: "op1", state: "pending" } });
    mount("/databases/d1");
    await settings();
    expect(await screen.findByText(/Protected\. Documents and SQL cannot change it/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Unprotect" }));
    await waitFor(() => expect(patches()).toEqual([["/v1/databases/d1", { config: { protected: false } }]]));
  });

  it("leaves what needs an administrator to one", async () => {
    mockApi({ ...plain, "GET /v1/databases/d1": dbs.items[0], "GET /v1/me": { ...me, role: "member" } });
    sessionStorage.setItem("marquire.session", "s3");
    mount("/databases/d1#settings");
    expect(await screen.findByRole("button", { name: "Protect" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Search by meaning" })).toBeDisabled();
    expect(screen.getByText(/are changed by an owner or admin/)).toBeInTheDocument();
  });

  it("cannot be protected before the email is confirmed, or while the database is not active", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ ...plain, "GET /v1/databases/d1": dbs.items[0], "GET /v1/me": { ...me, user: { ...me.user, email_verified: false } } });
    const view = mount("/databases/d1");
    await settings();
    expect(await screen.findByRole("button", { name: "Protect" })).toBeDisabled();
    view.unmount();
    vi.unstubAllGlobals();

    mockApi({ ...plain, "GET /v1/databases/d1": { ...dbs.items[0], state: "updating" } });
    mount("/databases/d1");
    await settings();
    expect(await screen.findByRole("button", { name: "Protect" })).toBeDisabled();
  });

  it("shows why protecting was refused", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const api = mockApi({ ...plain, "GET /v1/databases/d1": dbs.items[0] }); // no PATCH route: the service answers 404
    mount("/databases/d1");
    await settings();
    await userEvent.click(await screen.findByRole("button", { name: "Protect" }));
    await waitFor(() => expect(api).toContain("PATCH /v1/databases/d1"));
    expect(await screen.findByRole("alert")).toBeInTheDocument();
  });

  it("offers merge and reset only on a branch that shares its source's pages", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ ...plain, "GET /v1/databases/d1": { ...dbs.items[0], branch: { database_id: "d0", expire_time: "2026-02-01T00:00:00Z" } } });
    mount("/databases/d1");
    await settings();
    expect(await screen.findByText("Open to writes", { exact: false })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Merge into source…" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Reset to source…" })).toBeNull();
  });

  it("merges a branch and says it is done", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ ...plain, "GET /v1/databases/d1": sharing, "POST /v1/databases/d1/merge": { id: "op1", state: "succeeded" } });
    mount("/databases/d1");
    await branches();
    await userEvent.click(await screen.findByRole("button", { name: "Merge into source…" }));
    await userEvent.click(screen.getByRole("button", { name: "Stop both and merge" }));
    expect(await screen.findByText(/^Merged\./)).toBeInTheDocument();
    expect(posts("/d1/merge")).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Merge into source…" })).toBeInTheDocument(); // asking is over
  });

  it("waits for a merge that is still running", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const states = ["pending", "running", "succeeded"];
    mockApi({ ...plain, "GET /v1/databases/d1": sharing, "POST /v1/databases/d1/merge": { id: "op1", state: "pending" },
      get "GET /v1/operations/op1"() { return { id: "op1", state: states.shift() ?? "succeeded" }; } });
    mount("/databases/d1");
    await branches();
    await userEvent.click(await screen.findByRole("button", { name: "Merge into source…" }));
    await userEvent.click(screen.getByRole("button", { name: "Stop both and merge" }));
    expect(await screen.findByText(/^Merged\./, undefined, { timeout: 5000 })).toBeInTheDocument();
    expect(states).toHaveLength(0);
  });

  it("asks before it merges, and cancelling sends nothing", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ ...plain, "GET /v1/databases/d1": sharing, "POST /v1/databases/d1/merge": { id: "op1", state: "succeeded" } });
    mount("/databases/d1");
    await branches();
    await userEvent.click(await screen.findByRole("button", { name: "Merge into source…" }));
    expect(screen.getByRole("button", { name: "Stop both and merge" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("button", { name: "Stop both and merge" })).toBeNull();
    expect(posts("/d1/merge")).toHaveLength(0);
  });

  it("resets a branch to its source, and to where it was cut", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ ...plain, "GET /v1/databases/d1": sharing, "POST /v1/databases/d1/reset": { id: "op1", state: "succeeded" } });
    mount("/databases/d1");
    await branches();
    await userEvent.click(await screen.findByRole("button", { name: "Reset to source…" }));
    await userEvent.click(screen.getByRole("button", { name: /^Discard .*changes$/ }));
    expect(await screen.findByText("The branch is back to its source.")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Reset to where it was cut…" }));
    await userEvent.click(screen.getByRole("button", { name: /^Discard .*changes$/ }));
    await waitFor(() => expect(posts("/d1/reset")).toEqual([{ to_fork: false }, { to_fork: true }]));
    expect(await screen.findByText("The branch is back to where it was cut.")).toBeInTheDocument();
  });

  it("shows a failed reset", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ ...plain, "GET /v1/databases/d1": sharing, "POST /v1/databases/d1/reset": { id: "op1", state: "failed", error: { detail: "the branch has branches of its own" } } });
    mount("/databases/d1");
    await branches();
    await userEvent.click(await screen.findByRole("button", { name: "Reset to source…" }));
    await userEvent.click(screen.getByRole("button", { name: /^Discard .*changes$/ }));
    expect(await screen.findByText("the branch has branches of its own")).toBeInTheDocument();
  });

  it("shows what a database used", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const t = (m: number) => new Date(Date.UTC(2026, 0, 1, 10, m)).toISOString();
    mockApi({
      "GET /v1/databases/d1": dbs.items[0],
      "GET /v1/databases/d1/metrics": { range: "24h", step_seconds: 480, memory_limit_bytes: 536870912, cpu_limit: 1, points: [
        { time: t(0), memory_bytes: 100e6, cpu_cores: 0.25, store_bytes: 2048, documents: 2 }, { time: t(8), memory_bytes: 120e6, cpu_cores: 0.5, store_bytes: 4096, documents: 3 }] },
    });
    mount("/databases/d1");
    await userEvent.click(await screen.findByRole("tab", { name: "Overview" }));
    expect(await screen.findByRole("img", { name: "CPU, now 0.50 cores" })).toBeInTheDocument();
    expect(screen.getByRole("img", { name: "Memory, now 120.0 MB" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "7d" }));
    await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([u]) => String(u).includes("metrics?range=7d"))).toBe(true));
  });

  it("limits a token to the addresses typed", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({
      "GET /v1/tokens": { items: [{ id: "t1", name: "old", prefix: "abc", scopes: ["db:read"], allowed_cidrs: ["203.0.113.0/24"] }, { id: "t2", name: "free", prefix: "def", scopes: ["db:read"] }] },
      "POST /v1/tokens": { token: { id: "t3" }, secret: "mqs_secret" },
    });
    mount("/settings/tokens");
    expect(await screen.findByText("203.0.113.0/24")).toBeInTheDocument();
    expect(screen.getByText("anywhere")).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("token name"), "ci");
    await userEvent.type(screen.getByLabelText("allowed addresses"), "192.0.2.7, 198.51.100.0/24");
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => {
      const post = vi.mocked(fetch).mock.calls.find(([u, i]) => String(u).endsWith("/v1/tokens") && i?.method === "POST");
      expect(post).toBeTruthy();
      expect(JSON.parse(String(post![1]!.body)).allowed_cidrs).toEqual(["192.0.2.7", "198.51.100.0/24"]);
    });
  });

  it("shows what a merge or reset would change before it is asked for", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const branch = { ...dbs.items[0], branch: { database_id: "d0", expire_time: "2026-02-01T00:00:00Z", shares_pages: true } };
    mockApi({
      ...plain, "GET /v1/databases/d1": branch,
      "POST /v1/databases/d0/sql": [{ path: "a.md", hash: "h1", markdown: "# A\nbefore\n" }, { path: "gone.md", hash: "h2" }, { path: "same.md", hash: "h3" }],
      "POST /v1/databases/d1/sql": [{ path: "a.md", hash: "h9", markdown: "# A\nafter\n" }, { path: "new.md", hash: "h4" }, { path: "same.md", hash: "h3" }],
    });
    mount("/databases/d1");
    await userEvent.click(await screen.findByRole("tab", { name: "Branches" }));
    await userEvent.click(await screen.findByRole("button", { name: "Reset to source…" }));
    const diff = await screen.findByLabelText("what differs");
    expect(diff).toHaveTextContent("1 only in the branch, 1 only in the source, 1 differ, 1 the same");
    expect(diff).toHaveTextContent("+ new.md");
    expect(diff).toHaveTextContent("- gone.md");
    expect(diff).toHaveTextContent("~ a.md");
    await userEvent.click(screen.getByRole("button", { name: "show changes in a.md" }));
    const patch = await screen.findByLabelText("changes in a.md");
    expect(patch).toHaveTextContent("-before");
    expect(patch).toHaveTextContent("+after");
    expect(posts("/d1/reset")).toHaveLength(0); // looking is not doing
  });

  it("is signed in after signing up, and keeps no token", async () => {
    mockApi({ "POST /v1/signup": { token: { secret: "", token: { id: "t-session" } } } });
    mount("/signup");
    await userEvent.type(await screen.findByLabelText(/email/i), "a@example.com");
    await userEvent.type(screen.getByLabelText(/password/i), "a long enough pass");
    await userEvent.click(screen.getByRole("button", { name: "Create account" }));
    await waitFor(() => expect(sessionStorage.getItem("marquire.session")).toBe("t-session"));
    const sent = (path: string) => new Headers(vi.mocked(fetch).mock.calls.find(([u]) => u === path)?.[1]?.headers);
    expect(sent("/v1/signup").get("X-Marquire-Session")).toBe("new");
    await waitFor(() => expect(sent("/v1/me").get("X-Marquire-Session")).toBe("t-session"));
    expect(sent("/v1/me").get("Authorization")).toBeNull();
  });

  it("asks who it is before making a token, then makes it", async () => {
    HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) { this.open = true; };
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ "GET /v1/tokens": { items: [] } });
    const other = vi.mocked(fetch).getMockImplementation()!;
    let confirmed = false;
    const tried: unknown[] = [];
    vi.mocked(fetch).mockImplementation(async (url, init) => {
      if (init?.method !== "POST") return other(url, init);
      const body = JSON.parse(String(init.body)) as { password?: string };

      if (url === "/v1/sessions/confirm") {
        confirmed = body.password === "right";
        return confirmed ? new Response(null, { status: 204 }) : new Response(JSON.stringify({ type: "urn:marquire:problem:invalid-credentials", detail: "the password is missing or wrong" }), { status: 403 });
      }
      tried.push(body);
      return confirmed ? new Response(JSON.stringify({ secret: "mqs_new", token: { id: "t9" } }), { status: 201 })
        : new Response(JSON.stringify({ type: "urn:marquire:problem:confirmation-required", detail: "confirm that it is you first" }), { status: 403 });
    });
    mount("/settings/tokens");
    await userEvent.type(await screen.findByLabelText("token name"), "ci");
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    const box = within(await screen.findByRole("dialog"));
    await userEvent.type(box.getByLabelText("Password"), "wrong");
    await userEvent.click(box.getByRole("button", { name: "Confirm" }));
    expect(await box.findByText(/missing or wrong/)).toBeInTheDocument();
    await userEvent.clear(box.getByLabelText("Password"));
    await userEvent.type(box.getByLabelText("Password"), "right");
    await userEvent.click(box.getByRole("button", { name: "Confirm" }));
    expect(await screen.findByText("mqs_new")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(tried).toHaveLength(2);
    expect(tried[1]).toEqual(tried[0]);
  });

  it("approves the revision of a branch that was shown", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const branch = { ...dbs.items[0], branch: { database_id: "d0", expire_time: "2026-02-01T00:00:00Z", shares_pages: true } };
    mockApi({
      ...plain, "GET /v1/databases/d1": branch,
      "GET /v1/reviews": { items: [{ branch_id: "d1", title: "", requested_by: "b@example.com", revision: 7, approved: false, changed_by: ["b@example.com"], merging: false }] },
      "POST /v1/databases/d0/sql": [], "POST /v1/databases/d1/sql": [{ type: "h1", path: "new.md", hash: "h" }],
      "POST /v1/databases/d1/review/approve": {},
    });
    mount("/databases/d1");
    await userEvent.click(await screen.findByRole("tab", { name: "Branches" }));
    expect(await screen.findByLabelText("what differs")).toHaveTextContent("+ new.md");
    await userEvent.click(screen.getByRole("button", { name: "Approve what is shown" }));
    expect(posts("/d1/review/approve")).toHaveLength(1);
  });

  it("leads an address without an organization to the current one's", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi({ "GET /v1/databases/d1": dbs.items[0] });
    mount("/databases/d1");
    expect(await screen.findByRole("tab", { name: "Query" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Usage" })).toHaveAttribute("href", "/orgs/o1/usage");
  });

  it("moves to the organization an address names", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const theirs = { ...me, org: { ...me.org, id: "o2", name: "other" } };
    const answers = [me, theirs];
    const calls = mockApi({
      "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "owner" }, { id: "o2", name: "other", role: "member" }] },
      "POST /v1/tokens": { secret: "", token: { id: "t2" } },
      get "GET /v1/me"() { return sessionStorage.getItem("marquire.session") === "t2" ? answers[1] : answers[0]; },
    });
    mount("/orgs/o2/databases");
    expect(await screen.findByRole("heading", { name: "Databases" })).toBeInTheDocument();
    expect(sessionStorage.getItem("marquire.session")).toBe("t2");
    expect(calls.filter((c) => c === "POST /v1/tokens")).toHaveLength(1);
  });

  it("switches from the organization screen by going to the other one's address", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const theirs = { ...me, org: { ...me.org, id: "o2", name: "other" } };
    const calls = mockApi({
      "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "owner" }, { id: "o2", name: "other", role: "member" }] },
      "GET /v1/orgs/o1": me.org,
      "GET /v1/orgs/o2": theirs.org,
      "POST /v1/tokens": { secret: "", token: { id: "t2" } },
      get "GET /v1/me"() { return sessionStorage.getItem("marquire.session") === "t2" ? theirs : me; },
    });
    mount("/orgs/o1/settings/organization");
    await userEvent.click(await screen.findByRole("button", { name: "Switch" }));
    expect(await screen.findByRole("heading", { name: /other/ })).toBeInTheDocument();
    expect(calls.filter((c) => c === "POST /v1/tokens")).toHaveLength(1);
  });

  it("lets an administrator connect the organization's provider, and only require it once they have used it", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const sso = { configured: true, required: false, issuer: "https://idp.example.com", client_id: "marquire", callback_url: "https://m.example/v1/sso/o1/callback", login_url: "https://m.example/login?sso_org=o1" };
    const calls = mockApi({
      "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "owner" }] }, "GET /v1/orgs/o1": me.org,
      "GET /v1/orgs/o1/sso": sso, "GET /v1/oauth/identities": { items: [] }, "PUT /v1/orgs/o1/sso/requirement": { required: true },
    });
    mount("/orgs/o1/settings/organization#security");
    expect(await screen.findByText("https://m.example/v1/sso/o1/callback")).toBeInTheDocument();
    expect(screen.getByLabelText("Issuer")).toHaveValue("https://idp.example.com");
    // Not linked by this administrator yet: requiring it could lock them out.
    expect(await screen.findByRole("button", { name: "Require it" })).toBeDisabled();
    expect(calls).not.toContain("PUT /v1/orgs/o1/sso/requirement");
  });

  it("lets an administrator set what members may do with a database, and by default", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const org = { ...me.org, member_access: "read" };
    const calls = mockApi({
      "GET /v1/me": { ...me, org }, "GET /v1/orgs/o1": org, "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "owner" }] }, "GET /v1/orgs/o1/members": { items: [] },
      "GET /v1/databases/d1": { ...dbs.items[0], access: "write" },
      "GET /v1/databases/d1/access": { items: [{ user_id: "u1", email: "a@example.com", role: "owner", access: "write", own: false }, { user_id: "u2", email: "b@example.com", role: "member", access: "none", own: true }] },
      "PUT /v1/databases/d1/access/u2": {}, "DELETE /v1/databases/d1/access/u2": {}, "PUT /v1/orgs/o1/member-access": {},
    });
    const page = mount("/databases/d1#settings");
    const access = await screen.findByRole("combobox", { name: "access of b@example.com" });
    expect(access).toHaveValue("none");
    expect(screen.queryByRole("combobox", { name: "access of a@example.com" })).toBeNull();
    await userEvent.selectOptions(access, "Read and write");
    await waitFor(() => expect(calls).toContain("PUT /v1/databases/d1/access/u2"));
    await userEvent.selectOptions(access, "Default (read only)");
    await waitFor(() => expect(calls).toContain("DELETE /v1/databases/d1/access/u2"));
    page.unmount();
    mount("/orgs/o1/settings/organization");
    const usual = await screen.findByRole("combobox", { name: "default access of members" });
    expect(usual).toHaveValue("read");
    await userEvent.selectOptions(usual, "No access");
    await waitFor(() => expect(calls).toContain("PUT /v1/orgs/o1/member-access"));
  });

  it("sets up checks, runs them and leads to what they found", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const check = { id: "broken-links", name: "Broken links", every: "day", state: "found", found: 120, run_time: "2026-01-02T00:00:00Z", rows: [{ url: "gone.md", path: "a.md" }] };
    const calls = mockApi({
      "GET /v1/databases/d1": dbs.items[0], "GET /v1/databases/d1/checks": { items: [check] }, "POST /v1/databases/d1/checks/run": { items: [check] },
      "GET /v1/databases/d1/queries": { items: [{ id: "q1", name: "No rollback", query: "SELECT 1", visibility: "organization", mine: true }, { id: "q2", name: "Mine", query: "SELECT 1", visibility: "private", mine: true }] },
      "PUT /v1/databases/d1/checks/q1": {}, "PUT /v1/databases/d1/checks/no-tags": {}, "DELETE /v1/databases/d1/checks/broken-links": {},
      "POST /v1/databases/d1/sql": [],
    });
    mount("/databases/d1#checks");
    expect(await screen.findByText("120 found")).toBeInTheDocument();
    expect(screen.getByText("The first 1 of 120.")).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "when to run: Documents without tags" }), "Every week");
    await waitFor(() => expect(calls).toContain("PUT /v1/databases/d1/checks/no-tags"));
    const add = await screen.findByRole("combobox", { name: "add a saved query as a check" });
    expect(within(add).queryByRole("option", { name: "Mine" })).toBeNull();
    await userEvent.selectOptions(add, "No rollback");
    await waitFor(() => expect(calls).toContain("PUT /v1/databases/d1/checks/q1"));
    await userEvent.click(screen.getByRole("button", { name: "Run now" }));
    await waitFor(() => expect(calls).toContain("POST /v1/databases/d1/checks/run"));
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "when to run: Broken links" }), "Off");
    await waitFor(() => expect(calls).toContain("DELETE /v1/databases/d1/checks/broken-links"));
    await userEvent.click(screen.getByRole("button", { name: "a.md" }));
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveAttribute("aria-selected", "true");
  });

  it("offers one who may only read nothing that writes", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const d = { ...dbs.items[0], access: "read" };
    mockApi({
      "GET /v1/me": { ...me, role: "member", org: { ...me.org, member_access: "read" } }, "GET /v1/databases": { items: [d] }, "GET /v1/databases/d1": d,
      "GET /v1/databases/d1/backups": { items: [] }, "GET /v1/databases/d1/backup-policy": { enabled: false, interval_seconds: 86400, retain: 7 },
      "POST /v1/databases/d1/sql": [{ path: "a.md", title: "A" }],
    });
    const page = mount("/databases/d1#query");
    expect(await screen.findByText(/You can read this database, not change it/)).toBeInTheDocument();
    await userEvent.type(screen.getByRole("textbox", { name: "Query" }), "SELECT 1");
    expect(screen.getByRole("button", { name: "Run" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "Save…" })).toBeDisabled();
    await userEvent.click(screen.getByRole("tab", { name: "Documents" }));
    await screen.findByText(/^1 document$/);
    expect(screen.queryByRole("button", { name: "Add documents" })).toBeNull();
    await userEvent.click(screen.getByRole("tab", { name: "Backups" }));
    expect(await screen.findByRole("button", { name: "Back up now" })).toBeDisabled();
    page.unmount();
    mount("/databases");
    expect(await screen.findByText("Read only")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Create database" })).toBeNull();
  });

  it("goes to an organization's provider from the log-in screen", async () => {
    mockApi();
    const assign = vi.fn();
    vi.stubGlobal("location", { ...window.location, assign, search: "", pathname: "/login" });
    mount("/login");
    await userEvent.click(await screen.findByRole("button", { name: "Single sign-on…" }));
    await userEvent.type(screen.getByLabelText("Organization ID"), "01234567-89ab-7def-8123-456789abcdef");
    await userEvent.click(screen.getByRole("button", { name: "Continue with single sign-on" }));
    expect(assign).toHaveBeenCalledWith("/v1/sso/01234567-89ab-7def-8123-456789abcdef/start");
  });

  it("says so for an organization the person is not in", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const calls = mockApi({ "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "owner" }] } });
    mount("/orgs/o9/databases");
    expect(await screen.findByText(/not a member of this organization/)).toBeInTheDocument();
    expect(calls).not.toContain("POST /v1/tokens");
  });

  it("shows not-found inside the shell", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    mockApi();
    mount("/nowhere");
    expect(await screen.findByText(/no page at this address/)).toBeInTheDocument();
  });

  it("asks before an application is allowed, limited to the database its address names", async () => {
    sessionStorage.setItem("marquire.session", "s");
    const calls = mockApi({
      "GET /v1/authorization-requests": { client_name: "Claude", redirect_host: "localhost:1234", loopback: true, write_requested: false, database: "notes", org_id: "o1", org_name: "acme" },
      "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "owner" }] },
    });
    mount("/authorize?request=sealed");
    expect(await screen.findByRole("button", { name: "Allow" })).toBeEnabled();
    expect(screen.getByLabelText("notes")).toBeChecked();
    expect(screen.getByText(/Not verified/)).toBeInTheDocument();
    expect(screen.queryByText(/create, change and delete/)).not.toBeInTheDocument();
    expect(calls).not.toContain("POST /v1/authorization-requests/decision");
  });

  it("does not widen access when the named database is not there", async () => {
    sessionStorage.setItem("marquire.session", "s");
    mockApi({
      "GET /v1/authorization-requests": { client_name: "Claude", client_domain: "claude.ai", redirect_host: "claude.ai", loopback: false, write_requested: true, database: "gone", org_id: "o1", org_name: "acme" },
      "GET /v1/orgs": { items: [] },
    });
    mount("/authorize?request=sealed");
    expect(await screen.findByRole("button", { name: "Allow" })).toBeDisabled();
    expect(screen.getByLabelText(/create, change and delete/)).not.toBeChecked();
    expect(screen.queryByText(/Not verified/)).not.toBeInTheDocument();
  });

  it("asks for MFA setup before anything else where the organization requires it", async () => {
    sessionStorage.setItem("marquire.session", "s");
    const calls = mockApi({
      "GET /v1/me": { user: { id: "u1", email: "a@example.com" }, org: { id: "o1", name: "acme" }, role: "member", mfa_enabled: false, mfa_required: true },
      "GET /v1/orgs": { items: [] },
    });
    mount("/databases");
    expect(await screen.findByRole("button", { name: "Set up MFA" })).toBeInTheDocument();
    expect(calls).not.toContain("GET /v1/databases");
  });
  it("sets limits for one organization over its plan's", async () => {
    sessionStorage.setItem("marquire.session", "s3");
    const free = { max_databases: 3, max_backups_per_database: 5, max_tokens: 20, max_members: 3, max_queries_per_month: 10000, max_storage_bytes: 100000000, db_memory_bytes: 268435456, db_cpus: 0.5 };
    const org = { id: "o2", name: "globex", plan: "free", suspended: false, databases: 1, members: 1, queries_this_month: 0, storage_bytes: 0, max_storage_bytes: 100000000, limits: free, limit_overrides: {}, create_time: "2026-01-01T00:00:00Z" };
    mockApi({
      "GET /v1/admin/overview": { users: 2, orgs: 2, databases: {}, operations: {}, running_instances: 0, deliveries_waiting: 0, deliveries_failed: 0 },
      "GET /v1/admin/orgs": { items: [org] }, "GET /v1/admin/agents": { items: [] }, "GET /v1/admin/operations": { items: [] },
      "GET /v1/admin/plans": { items: [{ name: "free", limits: free }, { name: "team", limits: { ...free, max_databases: 200 } }] },
      "PATCH /v1/admin/orgs/o2": org,
    });
    mount("/admin");
    // The plan's values are what an empty field means, and every plan of the file can be chosen.
    expect(await screen.findByRole("option", { name: "team" })).toBeInTheDocument();
    await userEvent.click(await screen.findByRole("button", { name: "Limits" }));
    expect(screen.getByLabelText("Memory per database (MiB)")).toHaveAttribute("placeholder", "256");
    await userEvent.type(screen.getByLabelText("Databases"), "7");
    await userEvent.type(screen.getByLabelText("Memory per database (MiB)"), "512");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => {
      const patch = (fetch as unknown as { mock: { calls: [string, RequestInit][] } }).mock.calls.find(([, init]) => init?.method === "PATCH");
      expect(JSON.parse(String(patch?.[1].body))).toEqual({ limit_overrides: { max_databases: 7, db_memory_bytes: 536870912 } });
    });
  });

  describe("invitations and members", () => {
    const invited = { org_name: "globex", email: "a@example.com", role: "member", invited_by: "boss@example.com", expire_time: "2027-01-01T00:00:00Z" };

    it("carries an invitation through signing in", async () => {
      const calls = mockApi({
        "POST /v1/invitations/preview": invited,
        "POST /v1/login": { token: { secret: "", token: { id: "t1" } } },
        "POST /v1/invitations/accept": { id: "o2", name: "globex", role: "member" },
        "POST /v1/tokens": { secret: "", token: { id: "t2" } },
      });
      mount("/invite#tok");
      expect(await screen.findByText(/You are invited to/)).toBeInTheDocument();
      await waitFor(() => expect(screen.getByLabelText("Email")).toHaveValue("a@example.com"));
      // Going to the other form and back does not lose it.
      await userEvent.click(screen.getByRole("button", { name: "Sign up" }));
      await userEvent.click(screen.getAllByRole("button", { name: "Log in" })[0]);
      await userEvent.type(screen.getByLabelText("Password"), "a long enough pass");
      await userEvent.click(screen.getAllByRole("button", { name: "Log in" }).at(-1)!);
      await userEvent.click(await screen.findByRole("button", { name: "Join globex" }));
      await waitFor(() => expect(sessionStorage.getItem("marquire.session")).toBe("t2"));
      expect(calls).toContain("POST /v1/invitations/accept");
      expect(await screen.findByText("You joined globex.")).toBeInTheDocument();
      expect(sessionStorage.getItem("marquire.return")).toBeNull();
    });

    it("does not offer to join as somebody else", async () => {
      mockApi({ "POST /v1/invitations/preview": { ...invited, email: "b@example.com" } });
      sessionStorage.setItem("marquire.session", "s3");
      mount("/invite#tok");
      expect(await screen.findByText(/was sent to b@example.com/)).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Join globex" })).toBeNull();
      await userEvent.click(screen.getByRole("button", { name: "Use another account" }));
      await waitFor(() => expect(screen.getByLabelText("Email")).toHaveValue("b@example.com"));
    });

    const org = { ...me.org, usage: { ...me.org.usage, members: 2 } };
    const two = { items: [{ user_id: "u1", email: "a@example.com", role: "owner", create_time: "2026-01-01T00:00:00Z" }, { user_id: "u2", email: "b@example.com", role: "member", create_time: "2026-01-01T00:00:00Z" }] };

    it("changes a role after asking, and keeps the only owner", async () => {
      const calls = mockApi({ "GET /v1/orgs/o1": org, "GET /v1/orgs/o1/members": two, "PATCH /v1/orgs/o1/members/u2": { ...two.items[1], role: "admin" } });
      sessionStorage.setItem("marquire.session", "s3");
      mount("/orgs/o1/settings/organization");
      const role = await screen.findByLabelText("role of b@example.com");
      expect(screen.queryByLabelText("role of a@example.com")).toBeNull();
      expect(screen.getByRole("button", { name: "Leave" })).toBeDisabled();
      await userEvent.selectOptions(role, "admin");
      expect(calls).not.toContain("PATCH /v1/orgs/o1/members/u2");
      await userEvent.click(await screen.findByRole("button", { name: "Change role" }));
      expect(await screen.findByText(/b@example.com is now an admin/)).toBeInTheDocument();
      expect(calls).toContain("PATCH /v1/orgs/o1/members/u2");
    });

    it("lets a member leave, and moves to another organization", async () => {
      const mine = { ...me, role: "member" };
      const list = { items: [{ ...two.items[0], role: "member" }, { ...two.items[1], role: "owner" }] };
      const calls = mockApi({
        "GET /v1/me": mine, "GET /v1/orgs/o1": org, "GET /v1/orgs/o1/members": list, "DELETE /v1/orgs/o1/members/u1": {},
        "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "member" }, { id: "o2", name: "home", role: "owner" }] }, "POST /v1/tokens": { secret: "", token: { id: "t9" } },
      });
      sessionStorage.setItem("marquire.session", "s3");
      mount("/orgs/o1/settings/organization");
      await userEvent.click(await screen.findByRole("button", { name: "Leave" }));
      expect(screen.queryByLabelText("email to invite")).toBeNull();
      await userEvent.click((await screen.findAllByRole("button", { name: "Leave" })).at(-1)!);
      await waitFor(() => expect(sessionStorage.getItem("marquire.session")).toBe("t9"));
      expect(calls.indexOf("POST /v1/tokens")).toBeLessThan(calls.indexOf("DELETE /v1/orgs/o1/members/u1"));
    });

    it("deletes an organization once its name is typed", async () => {
      const calls = mockApi({
        "GET /v1/orgs/o1": { ...org, usage: { ...org.usage, databases: 0 } }, "POST /v1/orgs/o1/delete": {},
        "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "owner" }, { id: "o2", name: "home", role: "owner" }] }, "POST /v1/tokens": { secret: "", token: { id: "t9" } },
      });
      sessionStorage.setItem("marquire.session", "s3");
      mount("/orgs/o1/settings/organization#general");
      const button = await screen.findByRole("button", { name: "Delete organization" });
      expect(button).toBeDisabled();
      await userEvent.type(screen.getByLabelText("Type acme to confirm"), "acme");
      await userEvent.click(button);
      await waitFor(() => expect(sessionStorage.getItem("marquire.session")).toBe("t9"));
      expect(calls).toContain("POST /v1/orgs/o1/delete");
    });

    it("does not offer to delete an organization with databases", async () => {
      mockApi({ "GET /v1/orgs/o1": org });
      sessionStorage.setItem("marquire.session", "s3");
      mount("/orgs/o1/settings/organization#general");
      expect(await screen.findByText(/It still has 1 database/)).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Delete organization" })).toBeNull();
    });

    it("moves to the same screen of another organization from the menu", async () => {
      const calls = mockApi({
        "GET /v1/orgs": { items: [{ id: "o1", name: "acme", role: "member" }, { id: "o2", name: "globex", role: "owner" }] },
        get "GET /v1/me"() { return sessionStorage.getItem("marquire.session") === "t2" ? { ...me, org: { ...me.org, id: "o2", name: "globex" } } : me; },
        "POST /v1/tokens": { secret: "", token: { id: "t2" } },
      });
      sessionStorage.setItem("marquire.session", "s3");
      mount("/orgs/o1/usage");
      await userEvent.click(await screen.findByRole("button", { name: "Organization: acme" }));
      const link = within(document.querySelector<HTMLElement>(".org-menu")!).getByRole("menuitemradio", { name: /globex/ });
      expect(link).toHaveAttribute("href", "/orgs/o2/usage");
      await userEvent.click(link);
      expect(await screen.findByRole("button", { name: "Organization: globex" })).toBeInTheDocument();
      expect(calls.filter((c) => c === "POST /v1/tokens")).toHaveLength(1);
    });
  });
});

import { useState } from "react";
import { Link } from "react-router";
import { api } from "../../api/client";
import { Scope, type Database, type TokenResult } from "../../api/types";
import { useMe } from "../../auth/session";
import { CopyButton, Note } from "../../components/ui";
import { stamp } from "../../lib/format";
import { mayWrite } from "../../lib/roles";

function snippets(d: Database): Record<string, [string, string][]> {
  const base = `${location.origin}/v1/databases/${d.id}`;
  const q = "SELECT path FROM documents LIMIT 10";
  return {
    curl: [["Run a query", `curl -s ${base}/sql \\\n  -H "Authorization: Bearer $MARQUIRE_TOKEN" \\\n  -H "Content-Type: application/json" \\\n  -d '{"query": "${q}"}'`],
      ["Add a document (needs a read and write token)", `curl -s -X PUT ${base}/documents \\\n  -H "Authorization: Bearer $MARQUIRE_TOKEN" \\\n  -H "Content-Type: application/json" \\\n  -d '{"path": "notes/hello.md", "content": "# Hello\\n"}'`],
      ["Run several queries in one request", `curl -s ${base}/sql/batch \\\n  -H "Authorization: Bearer $MARQUIRE_TOKEN" \\\n  -H "Content-Type: application/json" \\\n  -d '{"queries": ["${q}", "SELECT count(*) AS documents FROM documents"]}'`]],
    JavaScript: [["Run a query", `const res = await fetch("${base}/sql", {\n  method: "POST",\n  headers: { Authorization: \`Bearer \${process.env.MARQUIRE_TOKEN}\`, "Content-Type": "application/json" },\n  body: JSON.stringify({ query: "${q}" }),\n});\nconsole.log(await res.json());`],
      ["Add a document (needs a read and write token)", `await fetch("${base}/documents", {\n  method: "PUT",\n  headers: { Authorization: \`Bearer \${process.env.MARQUIRE_TOKEN}\`, "Content-Type": "application/json" },\n  body: JSON.stringify({ path: "notes/hello.md", content: "# Hello\\n" }),\n});`]],
    "Python client": [["Install and connect (the client has no dependencies)", `# pip install ./sdk/python   (from the Marquire repository)\nimport os\nfrom marquire import Marquire\n\nc = Marquire("${location.origin}", os.environ["MARQUIRE_TOKEN"])\nc.wake("${d.id}")   # start it now if it is asleep, so the first query does not wait`],
      ["Run queries", `print(c.sql("${d.id}", "${q}"))\n\n# several statements, one request (not a transaction)\nout = c.sql_batch("${d.id}", ["${q}", "SELECT count(*) AS documents FROM documents"])\nprint(out["completed"], "of", len(out["results"]))`],
      ["Try a change on a copy", `pr = c.branch("${d.id}", "my-change", ttl_seconds=86400)   # deletes itself after a day\nc.put_document(pr["id"], "notes/hello.md", "# Hello\\n")`]],
    Python: [["Run a query", `import os, requests\n\nres = requests.post(\n    "${base}/sql",\n    headers={"Authorization": f"Bearer {os.environ['MARQUIRE_TOKEN']}"},\n    json={"query": "${q}"},\n)\nprint(res.json())`],
      ["Add a document (needs a read and write token)", `requests.put(\n    "${base}/documents",\n    headers={"Authorization": f"Bearer {os.environ['MARQUIRE_TOKEN']}"},\n    json={"path": "notes/hello.md", "content": "# Hello\\n"},\n)`]],
  };
}

// How to connect to a database from code, and a token for it.
export function ConnectPanel({ d }: { d: Database }) {
  const me = useMe();
  const all = snippets(d);
  const [lang, setLang] = useState("curl");
  const [level, setLevel] = useState("read");
  const [busy, setBusy] = useState(false);
  const [fresh, setFresh] = useState<{ line: string } | { error: string } | null>(null);

  const make = async () => {
    setBusy(true);

    try {
      const write = level === "write";
      const t = await api<TokenResult>("POST", "/tokens", { name: `${d.name}-${write ? "write" : "read"}-${stamp().slice(0, 10)}`, scopes: write ? [Scope.DbRead, Scope.DbWrite] : [Scope.DbRead], database_ids: [d.id] });
      setFresh({ line: `export MARQUIRE_TOKEN=${t.secret}` });
    } catch (e) { setFresh({ error: e instanceof Error ? e.message : String(e) }); }
    setBusy(false);
  };

  return (
    <div>
      <div className="card">
        <p className="muted">Call this database from your own code. Requests carry a token in the Authorization header. A sleeping database wakes on the first request: if you get 503, retry after the Retry-After seconds.</p>
        <div className="row">
          <label>New token for this database
            <select aria-label="access" value={level} onChange={(e) => setLevel(e.target.value)}>
              <option value="read">Read only</option>
              <option value="write" disabled={!mayWrite(d)}>Read and write documents</option>
            </select>
          </label>
          <button className="primary" type="button" disabled={busy || !me.user.email_verified} onClick={() => void make()}>Create token</button>
        </div>
        {fresh && ("error" in fresh ? <Note kind="error">{fresh.error}</Note> : (
          <Note>
            <div className="toolbar"><span className="grow">Token created. It is shown only now; copy it before leaving this page.</span><CopyButton text={fresh.line} className="secondary" /></div>
            <code className="secret">{fresh.line}</code>
          </Note>
        ))}
        <p className="muted gap-top">The token works for this database only. For more than one database, or for managing tokens, use <Link to="/settings/tokens">Tokens</Link>.</p>
        <div className="tabs">
          {Object.keys(all).map((l) => <button key={l} type="button" aria-current={l === lang} onClick={() => setLang(l)}>{l}</button>)}
        </div>
        <div>
          {all[lang].map(([title, text]) => (
            <div key={title} className="gap-top">
              <div className="toolbar"><span className="muted grow">{title}</span><CopyButton text={text} className="secondary" /></div>
              <pre className="mono" tabIndex={0}>{text}</pre>
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}

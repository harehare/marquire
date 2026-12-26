import { useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { putDocument } from "../../api/docs";
import type { Database } from "../../api/types";
import { useMe } from "../../auth/session";
import { useFlash } from "../../components/flash";
import { Note } from "../../components/ui";
import { plural } from "../../lib/format";
import { mem } from "../../lib/storage";
import type { DATABASE_TABS } from "./tabs";

type Tab = (typeof DATABASE_TABS)[number][0];

// One runbook has no Rollback section, for the first query to find.
const SAMPLE_DOCS: [string, string][] = [
  ["runbooks/deploy.md", "---\ntitle: Deploy\ntags: [runbook]\n---\n\n# Deploy\n\nShip the service with one command.\n\n## Checks\n\n- health is green\n\n## Rollback\n\n```sh\n./deploy.sh --rollback\n```\n"],
  ["runbooks/cache.md", "---\ntitle: Cache flush\ntags: [runbook]\n---\n\n# Cache flush\n\nRun this once you have [deployed](deploy.md).\n\n## Steps\n\n```sh\n./cache.sh flush\n```\n"],
  ["guides/onboarding.md", "---\ntitle: Onboarding\ntags: [guide]\n---\n\n# Onboarding\n\n## First day\n\nRead [the deploy runbook](../runbooks/deploy.md).\n\n| Who | What |\n|---|---|\n| on-call | answers alerts |\n\n```json\n{\"team\": \"platform\"}\n```\n"],
];
const SAMPLE_QUERIES: [string, string][] = [
  ["Runbooks without a rollback", "SELECT path FROM documents WHERE path LIKE '%runbooks/%' AND id NOT IN (SELECT document_id FROM blocks WHERE block_type = 'heading' AND content = 'Rollback')"],
  ["Headings", "SELECT d.path, b.depth, b.content FROM blocks b JOIN documents d ON d.id = b.document_id WHERE b.block_type = 'heading' ORDER BY d.path, b.pre LIMIT 100"],
  ["Code blocks by language", "SELECT lang, COUNT(*) AS blocks FROM blocks WHERE block_type = 'code' GROUP BY lang ORDER BY blocks DESC"],
];

const Step = ({ done, title, children }: { done?: boolean; title: string; children: ReactNode }) => (
  <li className={done ? "done" : undefined}>
    <div>{title}{done && <> <span className="step-done" role="img" aria-label="done">✓</span></>}</div>
    <div className="toolbar wrap">{children}</div>
  </li>
);

// Shown on a database that was empty when it was opened, until it is hidden or left: put documents
// in, ask something, use it from elsewhere.
export function FirstSteps({ d, documents, onTab, onQuery, onHide }: { d: Database; documents: number; onTab: (t: Tab) => void; onQuery: (q: string) => void; onHide: () => void }) {
  const me = useMe();
  const qc = useQueryClient();
  const { say } = useFlash();
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const filled = documents > 0;
  const asked = mem.get(`marquire.history.${d.id}`).length > 0; // the query editor's history

  const addSamples = async () => {
    setBusy(true); setError(null);

    try {
      for (const [path, content] of SAMPLE_DOCS) await putDocument(d.id, path, content);
      say("ok", `Added ${SAMPLE_DOCS.length} sample documents.`);
    } catch (e) { setError(e instanceof Error ? e.message : String(e)); }
    await qc.invalidateQueries({ queryKey: ["sql", d.id] });
    setBusy(false);
  };
  return (
    <div className="card first">
      <div className="toolbar">
        <h2 className="sub grow">{!filled ? "This database is empty" : asked ? "Ready to use" : "Now try a query"}</h2>
        {filled && <button className="link" type="button" onClick={onHide}>Hide</button>}
      </div>
      <ol className="steps">
        <Step done={filled} title={filled ? `${plural(documents, "document")} in it.` : "Add documents."}>
          {filled
            ? <button className="secondary" type="button" onClick={() => onTab("documents")}>Read them</button>
            : <button className="primary" type="button" disabled={busy || !me.user.email_verified} onClick={() => void addSamples()}>{busy ? "Adding…" : "Add sample documents"}</button>}
          {!filled && <button className="secondary" type="button" onClick={() => onTab("documents")}>Upload your own</button>}
        </Step>
        <Step done={asked} title="Pick a query, then press Run.">
          {SAMPLE_QUERIES.map(([label, q], i) => <button key={label} className={filled && !asked && i === 0 ? "primary" : "secondary"} type="button" disabled={!filled} onClick={() => onQuery(q)}>{label}</button>)}
        </Step>
        <Step title="Use it from your code, the command line or an AI assistant.">
          <button className={filled && asked ? "primary" : "secondary"} type="button" onClick={() => onTab("connect")}>Connect</button>
        </Step>
      </ol>
      {error && <Note kind="error">{error}</Note>}
    </div>
  );
}

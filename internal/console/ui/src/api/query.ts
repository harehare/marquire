import { ApiError, tokenStore } from "./client";
import { extractTable, toObjects } from "../lib/table";

export interface QueryResult { status: number; ok: boolean; data: unknown; ms: number; cold: boolean }

// Runs a query through the gateway. Unlike api(), it needs the response headers, and a
// 503 + Retry-After while the database wakes up is retried once.
export async function runQuery(id: string, query: string): Promise<QueryResult> {
  const send = () => fetch(`/v1/databases/${id}/sql`, { method: "POST",
    headers: { "Content-Type": "application/json", Authorization: "Bearer " + tokenStore.token }, body: JSON.stringify({ query }) });
  const t0 = performance.now();
  let res = await send();

  if (res.status === 503) {
    await new Promise((r) => setTimeout(r, Math.min(5, Number(res.headers.get("Retry-After")) || 2) * 1000));
    res = await send();
  }
  const raw = await res.text();
  let data: unknown = null;
  try { data = raw ? JSON.parse(raw) : null; } catch { data = raw; }
  return { status: res.status, ok: res.ok, data, ms: Math.round(performance.now() - t0), cold: res.headers.get("X-Marquire-Cold-Start") === "true" };
}

export function failureText(r: QueryResult): string {
  const d = r.data as { detail?: string; title?: string; error?: string } | string | null;
  return String((d && typeof d === "object" ? d.detail || d.title || d.error : d) || r.status);
}

// Runs SQL for a screen: rows as arrays, or an error with the database's own message.
export async function selectRows(id: string, q: string): Promise<unknown[][]> {
  const r = await runQuery(id, q);

  if (!r.ok) throw new ApiError({ detail: failureText(r) }, r.status);
  return extractTable(r.data)?.rows || [];
}

// The rows by column name, for what must not depend on the order the columns come in.
export async function selectObjects(id: string, q: string): Promise<Record<string, unknown>[]> {
  const r = await runQuery(id, q);

  if (!r.ok) throw new ApiError({ detail: failureText(r) }, r.status);
  const t = extractTable(r.data);
  return t ? toObjects(t) : [];
}

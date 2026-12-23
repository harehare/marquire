import { selectRows } from "../api/query";

// The same comparison as `marquire db diff`: documents by the hash of their blocks.
const BLOCK_HASHES = "SELECT d.path AS path, b.content_hash AS hash FROM blocks b JOIN documents d ON d.id = b.document_id ORDER BY d.path, b.id";

export interface DocChange { path: string; before: number; after: number; changed: number }
export interface Diff { added: DocChange[]; removed: DocChange[]; changed: DocChange[]; unchanged: number }

export const diffIsEmpty = (d: Diff) => d.added.length + d.removed.length + d.changed.length === 0;

// How many blocks differ, counting repeats: a moved block is no change, and a block turned into
// another is one (the larger of what only one list has).
function differing(a: string[], b: string[]): number {
  const left = new Map<string, number>();
  for (const h of a) left.set(h, (left.get(h) ?? 0) + 1);
  let added = 0;
  let removed = 0;

  for (const h of b) {
    const c = left.get(h) ?? 0;

    if (c > 0) left.set(h, c - 1); else added++;
  }

  for (const c of left.values()) removed += c;
  return Math.max(added, removed);
}

export function diffDocs(before: Map<string, string[]>, after: Map<string, string[]>): Diff {
  const d: Diff = { added: [], removed: [], changed: [], unchanged: 0 };

  for (const [path, hb] of before) {
    const ha = after.get(path);

    if (!ha) { d.removed.push({ path, before: hb.length, after: 0, changed: hb.length }); continue; }
    const n = differing(hb, ha);

    if (n > 0) d.changed.push({ path, before: hb.length, after: ha.length, changed: n }); else d.unchanged++;
  }

  for (const [path, ha] of after) if (!before.has(path)) d.added.push({ path, before: 0, after: ha.length, changed: ha.length });

  for (const l of [d.added, d.removed, d.changed]) l.sort((x, y) => (x.path < y.path ? -1 : x.path > y.path ? 1 : 0));
  return d;
}

async function hashes(id: string): Promise<Map<string, string[]>> {
  const out = new Map<string, string[]>();

  for (const [path, hash] of await selectRows(id, BLOCK_HASHES)) {
    const p = String(path);
    out.set(p, [...(out.get(p) ?? []), String(hash)]);
  }
  return out;
}

// What differs between two databases' documents: `before` is the source, `after` the branch.
// It is a query on each, so it counts as two and wakes both.
export async function diffDatabases(before: string, after: string): Promise<Diff> {
  return diffDocs(await hashes(before), await hashes(after));
}

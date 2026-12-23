import { selectObjects } from "../api/query";
import { canonical } from "./diff";

// What `marquire db diff -p` shows: one document of two databases as Markdown, line by line, and
// the links and images that were added or removed, whose addresses that Markdown does not have.
export interface DiffLine { op: "+" | "-" | " "; text: string }
export interface DocumentDiff { lines: DiffLine[]; links: DiffLine[] }

// Past this, what is between the common start and end is shown as all removed and all added.
const MAX_ALIGNED = 4_000_000;

// Aligns two lists by their longest common subsequence.
export function diffLines(a: string[], b: string[]): DiffLine[] {
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let end = 0;
  while (end < a.length - start && end < b.length - start && a[a.length - 1 - end] === b[b.length - 1 - end]) end++;
  const x = a.slice(start, a.length - end);
  const y = b.slice(start, b.length - end);
  const of = (op: DiffLine["op"]) => (text: string): DiffLine => ({ op, text });
  const middle: DiffLine[] = [];

  if (x.length * y.length > MAX_ALIGNED) {
    for (const t of x) middle.push({ op: "-", text: t });

    for (const t of y) middle.push({ op: "+", text: t });
  } else {
    // common[i * w + j] is how long the common subsequence of x from i and y from j is.
    const w = y.length + 1;
    const common = new Int32Array((x.length + 1) * w);

    for (let i = x.length - 1; i >= 0; i--) {
      for (let j = y.length - 1; j >= 0; j--) {
        common[i * w + j] = x[i] === y[j] ? common[(i + 1) * w + j + 1]! + 1 : Math.max(common[(i + 1) * w + j]!, common[i * w + j + 1]!);
      }
    }

    let i = 0;
    let j = 0;

    while (i < x.length || j < y.length) {
      if (i < x.length && j < y.length && x[i] === y[j]) {
        middle.push({ op: " ", text: x[i]! });
        i++;
        j++;
      } else if (i < x.length && (j === y.length || common[(i + 1) * w + j]! >= common[i * w + j + 1]!)) {
        middle.push({ op: "-", text: x[i++]! });
      } else {
        middle.push({ op: "+", text: y[j++]! });
      }
    }
  }

  return [...a.slice(0, start).map(of(" ")), ...middle, ...a.slice(a.length - end).map(of(" "))];
}

// The lines within `context` of a change; null stands for those left out between two of them.
export function hunks(lines: DiffLine[], context = 3): (DiffLine | null)[] {
  const out: (DiffLine | null)[] = [];
  let last = -1;

  lines.forEach((l, i) => {
    if (!lines.slice(Math.max(i - context, 0), i + context + 1).some((n) => n.op !== " ")) return;

    if (out.length && i > last + 1) out.push(null);
    out.push(l);
    last = i;
  });
  return out;
}

const quoted = (s: string) => "'" + s.replace(/'/g, "''") + "'";

async function read(id: string, path: string): Promise<{ lines: string[]; links: string[] }> {
  const [doc] = await selectObjects(id, `SELECT id FROM documents WHERE path = ${quoted(path)}`);

  if (!doc) return { lines: [], links: [] };
  const [row] = await selectObjects(id, `SELECT markdown FROM export_markdown(${Number(doc.id)}) WHERE path = ${quoted(path)}`);
  const text = String(row?.markdown ?? "").replace(/\n$/, "");
  const blocks = await selectObjects(id, `SELECT b.properties AS properties FROM blocks b JOIN documents d ON d.id = b.document_id WHERE d.path = ${quoted(path)} ORDER BY b.pre`);
  const links = blocks.flatMap((b) => {
    // Each is [kind, address, text, title].
    const p = JSON.parse(canonical(b.properties) || "{}") as { links?: string[][] } | null;

    return (p?.links ?? []).map(([kind, url, label, title]) => `${kind} "${label}" -> ${url}${title ? ` "${title}"` : ""}`);
  });
  return { lines: text ? text.split("\n") : [], links };
}

// A database without the document counts as holding an empty one.
export async function diffDocument(before: string, after: string, path: string): Promise<DocumentDiff> {
  const a = await read(before, path);
  const b = await read(after, path);

  return { lines: diffLines(a.lines, b.lines), links: diffLines(a.links, b.links).filter((l) => l.op !== " ") };
}

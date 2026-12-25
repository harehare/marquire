// Result shapes seen from mq-db: an array of row objects, or {columns, rows}. Anything else is
// shown as formatted JSON, as text.
export interface Table { cols: string[]; rows: unknown[][] }

export function extractTable(data: unknown): Table | null {
  const d = data as { rows?: unknown; columns?: string[] } | unknown[] | null;
  const rowsIn = Array.isArray(d) ? d : Array.isArray(d?.rows) ? (d.rows as unknown[]) : null;

  if (!rowsIn || !rowsIn.every((r) => r && typeof r === "object")) return null;

  if (rowsIn.length && Array.isArray(rowsIn[0])) {
    const columns = !Array.isArray(d) ? d?.columns : undefined;
    return { cols: columns || (rowsIn[0] as unknown[]).map((_, i) => "col" + (i + 1)), rows: rowsIn as unknown[][] };
  }
  const objs = rowsIn as Record<string, unknown>[];
  const cols = [...new Set(objs.flatMap((r) => Object.keys(r)))];
  return { cols, rows: objs.map((r) => cols.map((c) => r[c])) };
}

export const cellText = (v: unknown) => (v == null ? "" : typeof v === "object" ? JSON.stringify(v) : String(v));

// A text cell that a spreadsheet would run as a formula gets a leading quote.
const inert = (v: unknown) => {
  const t = cellText(v);
  return typeof v === "string" && /^[=+@\t\r]|^-(?![\d.]+$)/.test(t) ? "'" + t : t;
};

// To paste into a spreadsheet, which puts tabs in columns.
export const toTsv = ({ cols, rows }: Table) => [cols, ...rows].map((r) => r.map((v) => inert(v).replace(/[\t\r\n]+/g, " ")).join("\t")).join("\n");

export function toMarkdown({ cols, rows }: Table): string {
  const line = (r: unknown[]) => "| " + r.map((v) => cellText(v).replace(/\\/g, "\\\\").replace(/\|/g, "\\|").replace(/\s*[\r\n]+\s*/g, " ")).join(" | ") + " |";
  return [line(cols), "|" + " --- |".repeat(cols.length), ...rows.map(line)].join("\n") + "\n";
}

// RFC 4180 quoting.
export function toCsv({ cols, rows }: Table): string {
  const q = (v: unknown) => {
    const t = inert(v);
    return /[",\n\r]/.test(t) ? '"' + t.replace(/"/g, '""') + '"' : t;
  };
  return [cols.map(q), ...rows.map((r) => r.map(q))].map((r) => r.join(",")).join("\r\n") + "\r\n";
}

export function toObjects({ cols, rows }: Table): Record<string, unknown>[] {
  return rows.map((r) => Object.fromEntries(cols.map((c, i) => [c, r[i]])));
}

export function download(name: string, type: string, data: BlobPart, revokeAfter = 1000) {
  const url = URL.createObjectURL(new Blob([data], { type }));
  const a = document.createElement("a");
  a.href = url; a.download = name;
  document.body.append(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(url), revokeAfter);
}

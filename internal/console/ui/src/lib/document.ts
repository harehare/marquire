// The stored blocks of a document, put back into the shape Markdown gives them.

export type Link = [kind: string, url: string, text: string, title: string];
export interface Block { pre: number; type: string; content: string; depth: number; lang: string; props: Record<string, unknown> }
export interface Item { block: Block; children: List[] }
export interface List { ordered: boolean; start: number; items: Item[] }
export type Part =
  | { kind: "block"; block: Block }
  | { kind: "list"; list: List }
  | { kind: "table"; rows: Block[][] };

const object = (v: unknown): Record<string, unknown> => {
  try {
    const x: unknown = typeof v === "string" ? JSON.parse(v) : v;
    return x && typeof x === "object" && !Array.isArray(x) ? x as Record<string, unknown> : {};
  } catch { return {}; }
};

export const toBlock = (r: Record<string, unknown>): Block => ({
  pre: Number(r.pre), type: String(r.block_type), content: String(r.content ?? ""), depth: Number(r.depth) || 0, lang: String(r.lang ?? ""), props: object(r.properties),
});

// The reference links' definitions, by lowercased name.
export const definitions = (blocks: Block[]) => new Map(blocks.filter((b) => b.type === "definition").map((b) => [b.content.toLowerCase(), String(b.props.url ?? "")]));

export const linksOf = (b: Block) => (Array.isArray(b.props.links) ? b.props.links as Link[] : []);

const INLINE_TAG = /^<\/?(a|abbr|b|br|cite|code|del|em|i|img|ins|kbd|mark|q|s|small|span|strong|sub|sup|u)\b[^<>]*>$/i;

// A tag inside a sentence is stored as a block that cuts the sentence in two: join it again.
function joined(blocks: Block[]): Block[] {
  const out: Block[] = [];
  let cut = "";

  for (const b of blocks) {
    const last = out.at(-1);

    if (b.type === "html" && last?.type === "paragraph" && INLINE_TAG.test(b.content)) {
      cut = b.content;
      continue;
    }

    if (cut && b.type === "paragraph" && last) {
      const gap = /^<br/i.test(cut) ? " " : "";
      out[out.length - 1] = { ...last, content: last.content + gap + b.content, props: { ...last.props, links: [...linksOf(last), ...linksOf(b)] } };
    } else out.push(b);
    cut = "";
  }
  return out;
}

export function layout(blocks: Block[]): Part[] {
  const parts: Part[] = [];
  let open: List[] = []; // the innermost list last
  let ended: { list: List; since: number } | null = null; // the last ordered list, which code inside it cuts in two

  for (const b of joined(blocks)) {
    if (b.type === "table_align") continue;

    if (b.type !== "list") {
      if (open[0]?.ordered) ended = { list: open[0], since: parts.length };
      open = [];

      if (b.type !== "code") ended = null;
    }

    if (b.type === "table_cell") {
      const last = parts.at(-1), row = Number(b.props.row) || 0;
      const table = last?.kind === "table" && !(row === 0 && last.rows.length > 1) ? last : null;

      if (!table) parts.push({ kind: "table", rows: [[b]] });
      else if (row === (Number(table.rows.at(-1)![0].props.row) || 0)) table.rows.at(-1)!.push(b);
      else table.rows.push([b]);
    } else if (b.type === "list") {
      const ordered = b.props.ordered === true;
      const level = Math.min(Number(b.props.level) || 0, open.length); // a level that was skipped is no deeper
      open = open.slice(0, level + 1);

      if (open[level] && open[level].ordered !== ordered) open = open.slice(0, level);

      if (!open[level]) {
        const list: List = { ordered, start: ordered && !level && ended ? ended.list.start + ended.list.items.length : 1, items: [] };
        const parent = open[level - 1]?.items.at(-1);

        if (parent) parent.children.push(list);
        else parts.push({ kind: "list", list });
        open.push(list);
      }
      open[level].items.push({ block: b, children: [] });
    } else parts.push({ kind: "block", block: b });
  }
  return parts;
}

export interface Piece { text: string; link?: Link }

// The text with its links in place. Each has only its words, so they are looked for in order.
export function pieces(text: string, links: Link[]): Piece[] {
  const out: Piece[] = [];
  let from = 0;

  for (const link of links) {
    const at = link[2] ? text.indexOf(link[2], from) : -1;

    if (at < 0) continue;

    if (at > from) out.push({ text: text.slice(from, at) });
    out.push({ text: link[2], link });
    from = at + link[2].length;
  }

  if (from < text.length) out.push({ text: text.slice(from) });
  return out;
}

export type Target = { kind: "web"; url: string } | { kind: "document"; path: string; anchor: string } | { kind: "missing" } | { kind: "none" };

// Where a link written in the document at `from` leads. known is null when the list of documents was not read.
export function resolveLink(url: string, from: string, known: ReadonlySet<string> | null): Target {
  if (/^(https?|mailto):/i.test(url)) return { kind: "web", url };

  if (/^[a-z][a-z\d+.-]*:/i.test(url) || url.startsWith("//")) return { kind: "none" }; // never javascript: and such
  const decode = (s: string) => { try { return decodeURIComponent(s); } catch { return s; } };
  const [address, anchor = ""] = url.split("#");
  const file = decode(address.split("?")[0]);

  if (!file) return { kind: "document", path: from, anchor: decode(anchor) };
  const steps = file.startsWith("/") ? [] : from.split("/").slice(0, -1);

  for (const s of file.split("/")) {
    if (s === "..") steps.pop();
    else if (s && s !== ".") steps.push(s);
  }
  const path = steps.join("/");
  const found = known ? [path, path + ".md", path + "/index.md", path + "/README.md"].find((p) => known.has(p)) : /\.(md|markdown|txt)$/i.test(path) ? path : undefined;

  if (found) return { kind: "document", path: found, anchor: decode(anchor) };
  return { kind: known ? "missing" : "none" };
}

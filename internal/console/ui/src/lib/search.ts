import type { Hit } from "../api/docs";

// Which of the characters belong to a word of the query, ignoring case.
function matches(chars: string[], query: string): boolean[] {
  const lower = chars.map((c) => c.toLowerCase());
  const terms = query.toLowerCase().split(/\s+/).filter(Boolean).map((t) => [...t]);
  const marked = Array.from({ length: chars.length }, () => false);

  for (const t of terms) {
    for (let i = 0; i + t.length <= chars.length; i++) {
      if (t.every((c, j) => lower[i + j] === c)) marked.fill(true, i, i + t.length);
    }
  }
  return marked;
}

// Splits a block's text into plain and matched pieces, windowed around the first match, so a hit
// in a long block shows where it is. The words are those of mq-db's `find`.
export function snippet(content: string, query: string, window = 160): { text: string; hit: boolean }[] {
  const chars = [...content.replace(/\s+/g, " ")];
  const marked = matches(chars, query);
  const first = marked.indexOf(true);
  const start = Math.max(0, Math.min(first - window / 4, chars.length - window));
  const end = Math.min(chars.length, start + window);
  const out: { text: string; hit: boolean }[] = [];

  for (let i = start; i < end; i++) {
    const last = out[out.length - 1];

    if (last && last.hit === marked[i]) last.text += chars[i];
    else out.push({ text: chars[i], hit: marked[i] });
  }

  if (start > 0) out.unshift({ text: "…", hit: false });

  if (end < chars.length) out.push({ text: "…", hit: false });
  return out;
}

// A fence longer than any run of the same character inside, so the content cannot close it.
const fenced = (mark: string, min: number, info: string, content: string) => {
  const runs = content.match(new RegExp(`\\${mark}+`, "g")) || [];
  const fence = mark.repeat(Math.max(min, ...runs.map((r) => r.length + 1)));
  return `${fence}${info}\n${content}\n${fence}`;
};

function blockMarkdown({ block_type: type, content, depth, lang }: Hit): string {
  // One level down: the first level is the document's path.
  if (type === "heading") return "#".repeat(Math.min(Math.max(depth, 1) + 1, 6)) + " " + content;

  if (type === "code") return fenced("`", 3, lang, content);

  if (type === "math") return fenced("$", 2, "", content);

  if (type === "yaml" || type === "toml") return fenced("`", 3, type, content);

  if (type === "list") return "- " + content.replace(/\n/g, "\n  ");

  if (type === "blockquote") return content.split("\n").map((l) => "> " + l).join("\n");
  return content;
}

// The matches as one Markdown text to read: a section per document, the best document first, and
// the blocks of a document in reading order.
export function hitsMarkdown(hits: Hit[]): string {
  const docs = new Map<string, Hit[]>();

  for (const h of hits) {
    if (!h.content) continue;
    const list = docs.get(h.path);

    if (list) list.push(h);
    else docs.set(h.path, [h]);
  }
  return [...docs].map(([path, list]) => {
    list.sort((a, b) => a.pre - b.pre);
    // Neighbouring list items stay one list, without a blank line between them.
    return `# ${path}` + list.map((h, i) => (h.block_type === "list" && list[i - 1]?.block_type === "list" ? "\n" : "\n\n") + blockMarkdown(h)).join("") + "\n";
  }).join("\n");
}

export type MarkdownKind = "text" | "head" | "mark" | "code" | "link" | "strong" | "fence";

const INLINE = /(`+)[^`]*?\1|!?\[[^\]]*\]\([^)]*\)|\*\*[^*]+\*\*/g;

// Splits Markdown into pieces to colour. It reads line by line and knows only what it colours;
// joined up, the pieces are the text again.
function markdownTokens(text: string): [MarkdownKind, string][] {
  const out: [MarkdownKind, string][] = [];
  let fence = "";

  text.split("\n").forEach((line, n) => {
    if (n) out.push(["text", "\n"]);
    const bar = /^\s*(?:>\s*|-\s+)*(`{3,}|\${2,})/.exec(line)?.[1];

    if (fence) {
      const closes = bar && bar[0] === fence[0] && bar.length >= fence.length && line.trim() === bar;
      out.push([closes ? "fence" : "code", line]);

      if (closes) fence = "";
      return;
    }

    if (bar) { fence = bar; out.push(["fence", line]); return; }

    if (/^#{1,6} /.test(line)) { out.push(["head", line]); return; }
    const lead = /^\s*(?:(?:>|[-*+] |\d+\. )\s*)+/.exec(line)?.[0] || "";

    if (lead) out.push(["mark", lead]);
    const rest = line.slice(lead.length);
    let at = 0;

    for (const m of rest.matchAll(INLINE)) {
      out.push(["text", rest.slice(at, m.index)]);
      out.push([m[0].startsWith("`") ? "code" : m[0].startsWith("**") ? "strong" : "link", m[0]]);
      at = m.index + m[0].length;
    }
    out.push(["text", rest.slice(at)]);
  });
  return out.filter(([, s]) => s);
}

// The coloured pieces, each cut again where a word of the query starts or ends.
export function highlightMarkdown(text: string, query: string): { kind: MarkdownKind; text: string; hit: boolean }[] {
  const marked = matches([...text], query);
  const out: { kind: MarkdownKind; text: string; hit: boolean }[] = [];
  let i = 0;

  for (const [kind, s] of markdownTokens(text)) {
    let first = true;

    for (const c of s) {
      const hit = marked[i++];

      if (!first && out[out.length - 1].hit === hit) out[out.length - 1].text += c;
      else out.push({ kind, text: c, hit });
      first = false;
    }
  }
  return out;
}

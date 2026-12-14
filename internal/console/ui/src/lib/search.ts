import type { Hit } from "../api/docs";

// Splits a block's text into plain and matched pieces, windowed around the first match, so a hit
// in a long block shows where it is. The words are those of mq-db's `find`.
export function snippet(content: string, query: string, window = 160): { text: string; hit: boolean }[] {
  const chars = [...content.replace(/\s+/g, " ")];
  const lower = chars.map((c) => c.toLowerCase());
  const terms = query.toLowerCase().split(/\s+/).filter(Boolean).map((t) => [...t]);
  const marked = new Array<boolean>(chars.length).fill(false);

  for (const t of terms) {
    for (let i = 0; i + t.length <= chars.length; i++) {
      if (t.every((c, j) => lower[i + j] === c)) marked.fill(true, i, i + t.length);
    }
  }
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

function blockMarkdown({ type, content, depth, lang }: Hit): string {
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
    return `# ${path}` + list.map((h, i) => (h.type === "list" && list[i - 1]?.type === "list" ? "\n" : "\n\n") + blockMarkdown(h)).join("") + "\n";
  }).join("\n");
}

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

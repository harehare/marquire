// Reads the inline Markdown that mq-db keeps for a block. It only has to know the canonical form mq-db writes.

export type Span =
  | string
  | { tag: "code"; text: string }
  | { tag: "em" | "strong" | "del"; children: Span[] }
  | { tag: "link"; url: string; children: Span[] }
  | { tag: "image"; url: string; alt: string };

const INLINE_TAG = /^<\/?(a|abbr|b|br|cite|code|del|em|i|img|ins|kbd|mark|q|s|small|span|strong|sub|sup|u)\b[^<>]*>|^<!--[\s\S]*?-->/i;
const AUTOLINK = /^<([a-z][a-z\d+.-]+:[^\s<>]*|[^\s<>@]+@[^\s<>]+\.[^\s<>]+)>/i;
const PUNCT = /[!-/:-@[-`{-~]/;

const run = (s: string, at: number) => {
  let n = 1;
  while (s[at + n] === s[at]) n++;
  return n;
};

// Where a code span opened at `at` ends, or -1.
function codeEnd(s: string, at: number, n: number): number {
  for (let i = at + n; i < s.length; i++) {
    if (s[i] !== "`") continue;
    const m = run(s, i);

    if (m === n) return i;
    i += m - 1;
  }
  return -1;
}

// The next position after whatever cannot hold a delimiter, or `at` itself.
function skip(s: string, at: number): number {
  if (s[at] === "\\") return at + 2;

  if (s[at] !== "`") return at;
  const n = run(s, at);
  const end = codeEnd(s, at, n);
  return (end < 0 ? at : end) + n;
}

function closing(s: string, from: number, mark: string, n: number): number {
  let longer = -1;

  for (let i = from; i < s.length; i++) {
    const next = skip(s, i);

    if (next !== i) { i = next - 1; continue; }

    if (s[i] !== mark) continue;
    const m = run(s, i);

    if (i > from && !/\s/.test(s[i - 1])) {
      if (m === n) return i;

      // A run that also closes something inside: its last marks are ours.
      if (m > n && longer < 0) longer = i + m - n;
    }
    i += m - 1;
  }
  return longer;
}

function bracket(s: string, at: number): number {
  let depth = 0;

  for (let i = at; i < s.length; i++) {
    const next = skip(s, i);

    if (next !== i) { i = next - 1; continue; }

    if (s[i] === "[") depth++;
    else if (s[i] === "]" && --depth === 0) return i;
  }
  return -1;
}

const unescape = (s: string) => s.replace(/\\([!-/:-@[-`{-~])/g, "$1");

const DESTINATION = /^\(\s*(<[^<>]*>|(?:\\.|[^\s()\\]|\((?:\\.|[^()\\])*\))*)(?:\s+(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\((?:\\.|[^)\\])*\)))?\s*\)/;

// The link or image whose "[" is at `at`, or null. refs holds the document's definitions.
function link(s: string, at: number, refs: ReadonlyMap<string, string>): { label: string; url: string; end: number } | null {
  const close = bracket(s, at);

  if (close < 0 || s[at + 1] === "^") return null;
  const label = s.slice(at + 1, close);
  const inline = DESTINATION.exec(s.slice(close + 1));

  if (inline) return { label, url: unescape(inline[1].replace(/^<|>$/g, "")), end: close + 1 + inline[0].length };
  const second = /^\[([^\]]*)\]/.exec(s.slice(close + 1));
  const url = refs.get((second?.[1] || label).toLowerCase());
  return url === undefined ? null : { label, url, end: close + 1 + (second?.[0].length ?? 0) };
}

export function inline(s: string, refs: ReadonlyMap<string, string> = new Map()): Span[] {
  const out: Span[] = [];
  let text = "";
  const push = (span: Span) => {
    if (text) out.push(text);
    text = "";
    out.push(span);
  };

  for (let i = 0; i < s.length;) {
    const c = s[i];

    if (c === "\\" && (s[i + 1] === "\n" || PUNCT.test(s[i + 1] ?? ""))) {
      text += s[i + 1];
      i += 2;
      continue;
    }

    if (c === "`") {
      const n = run(s, i), end = codeEnd(s, i, n);

      if (end >= 0) {
        let code = s.slice(i + n, end);

        if (/^ .*[^ ].* $/s.test(code)) code = code.slice(1, -1);
        push({ tag: "code", text: code });
      } else text += s.slice(i, i + n);
      i = end >= 0 ? end + n : i + n;
      continue;
    }

    if (c === "[" || (c === "!" && s[i + 1] === "[")) {
      const image = c === "!", l = link(s, image ? i + 1 : i, refs);

      if (l) {
        push(image ? { tag: "image", url: l.url, alt: unescape(l.label) } : { tag: "link", url: l.url, children: inline(l.label, refs) });
        i = l.end;
        continue;
      }
    }

    if (c === "<") {
      const auto = AUTOLINK.exec(s.slice(i));

      if (auto) {
        const url = auto[1].includes(":") ? auto[1] : `mailto:${auto[1]}`;
        push({ tag: "link", url, children: [auto[1]] });
        i += auto[0].length;
        continue;
      }
      const html = INLINE_TAG.exec(s.slice(i));

      if (html) { // never read as HTML: only the line break means something
        if (/^<br/i.test(html[0])) text += "\n";
        i += html[0].length;
        continue;
      }
    }

    if (c === "*" || c === "_" || c === "~") {
      const n = run(s, i);
      const opens = n <= (c === "~" ? 2 : 3) && /\S/.test(s[i + n] ?? "") && !(c === "_" && /[\p{L}\p{N}]/u.test(s[i - 1] ?? ""));
      const end = opens ? closing(s, i + n, c, n) : -1;

      if (end >= 0) {
        const children = inline(s.slice(i + n, end), refs);
        push(c === "~" ? { tag: "del", children } : n === 3 ? { tag: "strong", children: [{ tag: "em", children }] } : { tag: n === 2 ? "strong" : "em", children });
        i = end + n;
      } else {
        text += s.slice(i, i + n);
        i += n;
      }
      continue;
    }
    text += c;
    i++;
  }

  if (text) out.push(text);
  return out;
}

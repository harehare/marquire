// SQL completion and colouring, as pure functions over text. The editor component draws them as
// React elements, so nothing typed is ever read as markup.

export type Schema = Record<string, [string, string][]>;

export const SQL_KEYWORDS = ["SELECT", "SELECT DISTINCT", "FROM", "WHERE", "GROUP BY", "ORDER BY", "HAVING", "LIMIT", "OFFSET", "AS", "AND", "OR", "NOT", "IN", "LIKE", "BETWEEN",
  "IS NULL", "IS NOT NULL", "JOIN", "LEFT JOIN", "INNER JOIN", "CROSS JOIN", "ON", "UNION", "UNION ALL", "EXCEPT", "INTERSECT", "WITH", "ASC", "DESC", "CASE", "WHEN", "THEN", "ELSE", "END",
  "OVER", "PARTITION BY", "EXISTS", "EXPLAIN", "SHOW TABLES", "DESCRIBE", "SUMMARIZE", "INSERT INTO", "VALUES", "UPDATE", "SET", "DELETE FROM", "CREATE TABLE", "CREATE VIEW", "DROP TABLE", "TRUE", "FALSE", "NULL"];
export const SQL_FUNCTIONS = ["count", "sum", "min", "max", "avg", "group_concat", "string_agg", "row_number", "rank", "dense_rank", "lag", "lead",
  "abs", "ascii", "bm25", "ceil", "char_length", "chr", "coalesce", "concat", "concat_ws", "cosine_similarity", "current_date", "current_timestamp", "date_add", "date_diff", "date_sub", "date_trunc",
  "dot_product", "exp", "floor", "greatest", "ifnull", "initcap", "instr", "json_extract", "l2_distance", "least", "left", "length", "ln", "log", "lower", "lpad", "ltrim", "match", "mod", "now",
  "nullif", "pow", "regexp_extract", "regexp_like", "regexp_replace", "repeat", "replace", "reverse", "right", "round", "rpad", "rtrim", "score", "split_part", "sqrt", "strftime", "trim", "typeof", "under", "upper"];

// What every store has; replaced by the real schema once the console has read it.
export const SQL_BUILTIN_TABLES: Schema = {
  documents: [["id", "integer"], ["path", "text"], ["title", "text"], ["tags", "text"], ["block_count", "integer"], ["max_heading_depth", "integer"], ["code_languages", "text"], ["frontmatter_keys", "text"], ["properties", "text"]],
  blocks: [["id", "integer"], ["document_id", "integer"], ["block_type", "text"], ["content", "text"], ["pre", "integer"], ["post", "integer"], ["depth", "integer"], ["lang", "text"], ["properties", "text"], ["content_hash", "text"], ["anchor", "text"]],
  links: [["document_id", "integer"], ["block_id", "integer"], ["kind", "text"], ["url", "text"], ["text", "text"], ["title", "text"]],
};

const TABLE_CONTEXT = new Set(["FROM", "JOIN", "INTO", "UPDATE", "TABLE", "VIEW", "DESCRIBE"]);
const NOT_AN_ALIAS = new Set(["WHERE", "JOIN", "LEFT", "RIGHT", "INNER", "CROSS", "OUTER", "ON", "GROUP", "ORDER", "LIMIT", "OFFSET", "HAVING", "UNION", "EXCEPT", "INTERSECT", "SET", "USING"]);

export type SuggestionKind = "column" | "keyword" | "function" | "table";
const KIND_WEIGHT: Record<SuggestionKind, number> = { column: 0, keyword: 1, function: 2, table: 3 };

export interface Suggestion { label: string; insert: string; kind: SuggestionKind; detail: string; caret?: number }
export interface Suggestions { start: number; end: number; items: Suggestion[] }

// Where is the cursor, and what could go there? Pure: it only reads the text and the schema.
export function sqlSuggestions(text: string, pos: number, tables: Schema, force = false): Suggestions | null {
  const before = text.slice(0, pos);

  if ((before.match(/'/g) || []).length % 2 === 1) return null; // inside a string literal
  const dotted = /([A-Za-z_][A-Za-z0-9_]*)\.([A-Za-z0-9_]*)$/.exec(before);
  const word = dotted ? dotted[2] : (/([A-Za-z_][A-Za-z0-9_]*)$/.exec(before) || ["", ""])[1];
  const start = pos - word.length;
  // Tables named in FROM/JOIN, with their aliases.
  const refs = new Map<string, string>();

  for (const m of text.matchAll(/\b(?:FROM|JOIN)\s+([A-Za-z_][\w.]*)(?:\s+(?:AS\s+)?([A-Za-z_]\w*))?/gi)) {
    const t = m[1].toLowerCase();
    refs.set(t, t);

    if (m[2] && !NOT_AN_ALIAS.has(m[2].toUpperCase())) refs.set(m[2].toLowerCase(), t);
  }
  const colsOf = (t: string): Suggestion[] => (tables[t] || []).map(([name, type]) => ({ label: name, insert: name, kind: "column", detail: type }));
  let items: Suggestion[];

  if (dotted) {
    const t = refs.get(dotted[1].toLowerCase()) || dotted[1].toLowerCase();
    items = colsOf(t);
  } else {
    const prev = (/(\b[A-Za-z_]+)\s*$/.exec(before.slice(0, start)) || ["", ""])[1].toUpperCase();

    if (!word && !force && !TABLE_CONTEXT.has(prev)) return null; // do not open a list on every space

    if (TABLE_CONTEXT.has(prev)) items = Object.keys(tables).map((t) => ({ label: t, insert: t, kind: "table", detail: `${tables[t].length} columns` }));
    else {
      const known = [...new Set(refs.values())].filter((t) => tables[t]);
      const seen = new Set<string>();
      const cols = (known.length ? known : Object.keys(tables)).flatMap((t) => colsOf(t).map((c) => ({ ...c, detail: `${t}.${c.detail}` })))
        .filter((c) => !seen.has(c.label) && seen.add(c.label));
      items = [...cols,
        ...SQL_KEYWORDS.map((k): Suggestion => ({ label: k, insert: k + " ", kind: "keyword", detail: "" })),
        ...SQL_FUNCTIONS.map((f): Suggestion => ({ label: f, insert: f + "()", kind: "function", detail: "", caret: -1 })),
        ...Object.keys(tables).map((t): Suggestion => ({ label: t, insert: t, kind: "table", detail: "table" }))];
    }
  }
  const q = word.toLowerCase();
  const score = (label: string) => { const l = label.toLowerCase(); return l.startsWith(q) ? 0 : l.split(/[_ ]/).some((p) => p.startsWith(q)) ? 1 : l.includes(q) ? 2 : 9; };
  const out = items.map((i) => ({ ...i, s: q ? score(i.label) : 0 })).filter((i) => i.s < 9 && i.label.toLowerCase() !== q)
    .sort((a, b) => a.s - b.s || KIND_WEIGHT[a.kind] - KIND_WEIGHT[b.kind] || a.label.localeCompare(b.label)).slice(0, 8)
    .map((i): Suggestion => ({ label: i.label, insert: i.insert, kind: i.kind, detail: i.detail, caret: i.caret }));
  return out.length ? { start, end: pos, items: out } : null;
}

const SQL_WORDS = new Set(SQL_KEYWORDS.flatMap((k) => k.split(" ")).concat(["JOIN", "OUTER", "RIGHT", "FULL", "USING", "NATURAL", "ALL", "ANY", "SOME", "INTO", "TABLE", "VIEW", "INDEX", "TEMP", "IF", "REPLACE", "BEGIN", "COMMIT", "ROLLBACK", "ATTACH", "DATABASE", "DETACH", "UNIQUE", "PRIMARY", "KEY", "DEFAULT"]));
const SQL_FN_SET = new Set(SQL_FUNCTIONS);
const SQL_TOKEN = /(--[^\n]*|\/\*[\s\S]*?(?:\*\/|$))|('(?:[^']|'')*'?)|("(?:[^"]|"")*"?)|(\b\d+(?:\.\d+)?\b)|([A-Za-z_][A-Za-z0-9_]*)|([\s\S])/g;

export type TokenType = "comment" | "string" | "ident" | "number" | "keyword" | "function" | "word" | "other";

// Split text into [type, text] pairs; the texts joined are the text again. Types: comment, string,
// ident (a quoted name), number, keyword, function, word (a plain name) and other.
export function sqlTokens(text: string): [TokenType, string][] {
  const out: [TokenType, string][] = [];

  for (const m of text.matchAll(SQL_TOKEN)) {
    const s = m[0];

    if (m[1]) out.push(["comment", s]);
    else if (m[2]) out.push(["string", s]);
    else if (m[3]) out.push(["ident", s]);
    else if (m[4]) out.push(["number", s]);
    else if (m[5]) {
      const rest = text.slice(m.index + s.length), call = /^\s*\(/.test(rest), lower = s.toLowerCase();
      out.push([call && (SQL_FN_SET.has(lower) || !SQL_WORDS.has(s.toUpperCase())) ? "function" : SQL_WORDS.has(s.toUpperCase()) ? "keyword" : "word", s]);
    } else out.push(["other", s]);
  }
  return out;
}

// Where a parse error of the database ("... at Line: 2, Column: 5", counted in characters) is in
// the statement that was sent, as a textarea counts. null if the message does not say.
export function errorOffset(message: string, sql: string): number | null {
  const m = /Line: (\d+), Column: (\d+)/.exec(message);

  if (!m) return null;
  const lines = sql.split("\n"), line = Number(m[1]) - 1;

  if (line < 0 || line >= lines.length) return null;
  const before = lines.slice(0, line).reduce((n, l) => n + l.length + 1, 0);
  return before + Array.from(lines[line]).slice(0, Math.max(0, Number(m[2]) - 1)).join("").length;
}

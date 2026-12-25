import { errorOffset } from "./sql";
import { highlightMarkdown, hitsMarkdown, snippet } from "./search";
import { SQL_BUILTIN_TABLES, sqlSuggestions, sqlTokens } from "./sql";
import { extractTable, toCsv, toMarkdown, toTsv } from "./table";
import { ApiError, describeError } from "../api/client";
import { ago, device, human, plural, shortIds } from "./format";

describe("sql", () => {
  it("offers tables after FROM", () => {
    const r = sqlSuggestions("SELECT * FROM ", 14, SQL_BUILTIN_TABLES);
    expect(r?.items.map((i) => i.label)).toEqual(expect.arrayContaining(["documents", "blocks", "links"]));
  });
  it("offers the columns of an alias after a dot", () => {
    const text = "SELECT b. FROM blocks b";
    const r = sqlSuggestions(text, 9, SQL_BUILTIN_TABLES);
    expect(r?.items.every((i) => i.kind === "column")).toBe(true);
    expect(r?.items.map((i) => i.label)).toContain("block_type");
  });
  it("stays quiet inside a string", () => {
    expect(sqlSuggestions("SELECT 'sel", 11, SQL_BUILTIN_TABLES)).toBeNull();
  });
  it("tokenizes without losing text", () => {
    const text = "SELECT count(*), 'a''b' -- hi\nFROM t";
    expect(sqlTokens(text).map(([, s]) => s).join("")).toBe(text);
    expect(sqlTokens("count(x)")[0][0]).toBe("function");
  });
});

describe("table", () => {
  it("reads rows as objects and as arrays", () => {
    expect(extractTable([{ a: 1, b: 2 }, { a: 3 }])).toEqual({ cols: ["a", "b"], rows: [[1, 2], [3, undefined]] });
    expect(extractTable({ columns: ["x"], rows: [[1]] })).toEqual({ cols: ["x"], rows: [[1]] });
    expect(extractTable("nope")).toBeNull();
  });
  it("defuses spreadsheet formulas and quotes CSV", () => {
    expect(toCsv({ cols: ["a"], rows: [["=1+1"], ["x,y"], [-5]] })).toBe("a\r\n'=1+1\r\n\"x,y\"\r\n-5\r\n");
  });
});

describe("format", () => {
  it("formats", () => {
    expect(human(1500)).toBe("1.5 KB");
    expect(shortIds("tokens/01a26510-cc1e-72ab-87c7-314815c370d4")).toBe("tokens/01a26510…");
    expect(device("Mozilla/5.0 (Macintosh; Intel Mac OS X) Firefox/120")).toBe("Firefox on macOS");
  });
});

describe("snippet", () => {
  const shown = (content: string, query: string, window?: number) => snippet(content, query, window).map((s) => s.hit ? `[${s.text}]` : s.text).join("");

  it("marks each word, whatever its case", () => {
    expect(shown("Error handling\nof errors", "error HANDLING")).toBe("[Error] [handling] of [error]s");
  });

  it("finds a word inside a run of Japanese", () => {
    expect(shown("起きたときの手順。", "手順")).toBe("起きたときの[手順]。");
  });

  it("windows a long block around the first match", () => {
    const got = shown("a".repeat(100) + " needle " + "b".repeat(100), "needle", 40);
    expect(got).toContain("[needle]");
    expect(got.startsWith("…")).toBe(true);
    expect(got.endsWith("…")).toBe(true);
  });
});

describe("hitsMarkdown", () => {
  const hit = (path: string, block_type: string, content: string, pre: number, extra: { depth?: number; lang?: string } = {}) =>
    ({ path, section: "", block_type, content, pre, depth: 0, lang: "", ...extra });

  it("groups by document, best first, with each document in reading order", () => {
    const got = hitsMarkdown([
      hit("b.md", "list", "second", 5), hit("a.md", "paragraph", "other", 1), hit("b.md", "heading", "Title", 1, { depth: 1 }),
    ]);
    expect(got).toBe("# b.md\n\n## Title\n\n- second\n\n# a.md\n\nother\n");
  });

  it("keeps a code block closed when it holds a fence", () => {
    expect(hitsMarkdown([hit("a.md", "code", "```js\nx\n```", 1, { lang: "md" })])).toBe("# a.md\n\n````md\n```js\nx\n```\n````\n");
  });

  it("quotes every line of a quote", () => {
    expect(hitsMarkdown([hit("a.md", "blockquote", "one\ntwo", 1)])).toBe("# a.md\n\n> one\n> two\n");
  });
});

describe("hitsMarkdown lists", () => {
  it("keeps neighbouring items in one list", () => {
    const item = (content: string, pre: number) => ({ path: "a.md", section: "", block_type: "list", content, pre, depth: 0, lang: "" });
    expect(hitsMarkdown([item("one", 1), item("two", 2)])).toBe("# a.md\n\n- one\n- two\n");
  });
});

describe("highlightMarkdown", () => {
  const text = "# a.md\n\n- see `x` and [docs](u)\n\n````md\n```\n# not a heading\n````\n\nSee 𝒳 SEE";

  it("loses no text", () => {
    expect(highlightMarkdown(text, "see").map((s) => s.text).join("")).toBe(text);
  });
  it("colours the syntax, leaving what a fence holds as code", () => {
    const got = highlightMarkdown(text, "");
    expect(got).toContainEqual({ kind: "head", text: "# a.md", hit: false });
    expect(got).toContainEqual({ kind: "code", text: "# not a heading", hit: false });
    expect(got).toContainEqual({ kind: "link", text: "[docs](u)", hit: false });
  });
  it("marks the words of the query, ignoring case", () => {
    expect(highlightMarkdown(text, "see").filter((s) => s.hit).map((s) => s.text)).toEqual(["see", "See", "SEE"]);
  });
});

describe("figures", () => {
  it("says how long ago", () => {
    const now = Date.parse("2026-01-10T12:00:00Z");
    expect([5, 180, 7200, 3 * 86400].map((s) => ago(new Date(now - s * 1000).toISOString(), now))).toEqual(["just now", "3 min ago", "2 h ago", "3 d ago"]);
    expect(ago(new Date(now + 5000).toISOString(), now)).toBe("just now"); // a clock that is ahead
  });
  it("counts in words", () => {
    expect([plural(1, "query", "queries"), plural(2, "query", "queries"), plural(0, "document")]).toEqual(["1 query", "2 queries", "0 documents"]);
  });
});

it("explains a change made at the same moment without protocol words", () => {
  expect(describeError(new ApiError({ title: "Precondition Failed", detail: "retry with the new ETag" }, 412))).toMatch(/^Someone changed this/);
});

describe("copying a result", () => {
  const t = { cols: ["a|b", "n"], rows: [["x\ty\nz", 1], ["=1+1", null], ["c\\|d", 2]] };
  it("keeps cells apart and formulas inert for a spreadsheet", () => expect(toTsv(t)).toBe("a|b\tn\nx y z\t1\n'=1+1\t\nc\\|d\t2"));
  it("escapes what would end a Markdown cell", () => expect(toMarkdown(t)).toBe("| a\\|b | n |\n| --- | --- |\n| x\ty z | 1 |\n| =1+1 |  |\n| c\\\\\\|d | 2 |\n"));
});

describe("errorOffset", () => {
  it("finds the place the database names, counting characters", () => {
    expect(errorOffset("found: ? at Line: 1, Column: 5", "a😀b ?")).toBe(5);
    expect(errorOffset("at Line: 2, Column: 3", "SELECT\n  x")).toBe(9);
    expect(errorOffset("unknown table: nope", "SELECT 1")).toBeNull();
    expect(errorOffset("at Line: 9, Column: 1", "SELECT 1")).toBeNull();
  });
});

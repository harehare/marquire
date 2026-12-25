import { layout, linksOf, pieces, resolveLink, toBlock, type List } from "./document";
import { folderTree } from "./tree";

let n = 0;
const block = (block_type: string, content = "", properties: unknown = {}) => toBlock({ pre: ++n, block_type, content, depth: 0, lang: null, properties });
const item = (content: string, level: number, ordered = false) => block("list", content, { level, ordered });
const words = (l: List): unknown[] => l.items.map((i) => (i.children.length ? [i.block.content, ...i.children.map(words)] : i.block.content));

describe("layout", () => {
  it("nests lists by level, and starts another when the kind changes", () => {
    const parts = layout([item("a", 0), item("b", 1), item("c", 2, true), item("d", 0), item("1", 0, true)]);
    expect(parts.map((p) => p.kind === "list" && [p.list.ordered, words(p.list)])).toEqual([[false, [["a", [["b", ["c"]]]], "d"]], [true, ["1"]]]);
  });
  it("goes on counting after code in the middle of a list, and only then", () => {
    const starts = (between: string) => layout([item("one", 0, true), block(between, "x"), item("two", 0, true)]).flatMap((p) => (p.kind === "list" ? p.list.start : []));
    expect(starts("code")).toEqual([1, 2]);
    expect(starts("paragraph")).toEqual([1, 1]);
  });
  it("puts cells back into rows, and tells two tables apart", () => {
    const cell = (row: number, column: number) => block("table_cell", `${row}.${column}`, { row, column });
    const one = () => [cell(0, 0), cell(0, 1), block("table_align"), cell(1, 0), cell(1, 1)];
    const tables = layout([...one(), ...one()]).map((p) => p.kind === "table" && p.rows.map((r) => r.map((c) => c.content)));
    expect(tables).toEqual([[["0.0", "0.1"], ["1.0", "1.1"]], [["0.0", "0.1"], ["1.0", "1.1"]]]);
  });
  it("joins a sentence that a tag cut, but not one that a block of HTML follows", () => {
    const text = (html: string) => layout([block("paragraph", "press "), block("html", html), block("paragraph", "K")]).map((p) => p.kind === "block" && p.block.content);
    expect(text("<kbd>")).toEqual(["press K"]);
    expect(text("<div>x</div>")).toEqual(["press ", "<div>x</div>", "K"]);
  });
  it("starts deep without a parent", () => {
    expect(layout([item("a", 3)]).map((p) => p.kind === "list" && words(p.list))).toEqual([["a"]]);
  });
});

describe("links", () => {
  it("puts links back where their words are, in order", () => {
    const b = block("paragraph", "see api and api", { links: [["link", "a.md", "api", ""], ["link", "b.md", "api", ""], ["link", "c.md", "gone", ""]] });
    expect(pieces(b.content, linksOf(b)).map((p) => [p.text, p.link?.[1]])).toEqual([["see ", undefined], ["api", "a.md"], [" and ", undefined], ["api", "b.md"]]);
  });
  it("finds the document a link names", () => {
    const known = new Set(["guides/a.md", "reference/api.md", "ops/index.md", "日本.md"]);
    const to = (url: string) => resolveLink(url, "guides/a.md", known);
    expect(to("../reference/api.md#errors")).toEqual({ kind: "document", path: "reference/api.md", anchor: "errors" });
    expect(to("../reference/api")).toMatchObject({ path: "reference/api.md" });
    expect(to("/ops/")).toMatchObject({ path: "ops/index.md" });
    expect(to("../%E6%97%A5%E6%9C%AC.md")).toMatchObject({ path: "日本.md" });
    expect(to("#steps")).toEqual({ kind: "document", path: "guides/a.md", anchor: "steps" });
    expect(to("gone.md")).toEqual({ kind: "missing" });
    expect(to("https://example.com/x.md")).toEqual({ kind: "web", url: "https://example.com/x.md" });
  });
  it("never leads to a script", () => {
    for (const url of ["javascript:alert(1)", "JavaScript:alert(1)", "data:text/html,x", "vbscript:x", "//evil.example"]) expect(resolveLink(url, "a.md", null).kind).toBe("none");
  });
});

it("groups documents by folder, joining those that hold only another", () => {
  const t = folderTree(["docs/guides/a10.md", "docs/guides/a2.md", "README.md", "x/1.md", "x/y/2.md"].map((path) => ({ path })));
  expect(t.folders.map((f) => [f.name, f.count, f.files.map((x) => x.name)])).toEqual([["docs/guides", 2, ["a2.md", "a10.md"]], ["x", 2, ["1.md"]]]);
  expect(t.folders[1].folders[0].path).toBe("x/y");
  expect(t.files.map((f) => f.name)).toEqual(["README.md"]);
});

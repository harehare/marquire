import { diffDocs, diffIsEmpty } from "./diff";

const docs = (o: Record<string, string[]>) => new Map(Object.entries(o));

describe("diffDocs", () => {
  it("lists added, removed and changed documents, and counts the rest as unchanged", () => {
    const d = diffDocs(docs({ "a.md": ["1", "2"], "b.md": ["3"], "c.md": ["4"] }), docs({ "a.md": ["1", "2"], "c.md": ["4", "5"], "d.md": ["6", "7"] }));
    expect(d.added).toEqual([{ path: "d.md", before: 0, after: 2, changed: 2 }]);
    expect(d.removed).toEqual([{ path: "b.md", before: 1, after: 0, changed: 1 }]);
    expect(d.changed).toEqual([{ path: "c.md", before: 1, after: 2, changed: 1 }]);
    expect(d.unchanged).toBe(1);
  });

  it("does not count a moved block, and counts a block turned into another as two", () => {
    expect(diffIsEmpty(diffDocs(docs({ "a.md": ["1", "2"] }), docs({ "a.md": ["2", "1"] })))).toBe(true);
    expect(diffDocs(docs({ "a.md": ["1", "2"] }), docs({ "a.md": ["1", "3"] })).changed[0].changed).toBe(2);
  });

  it("counts a repeated block", () => {
    expect(diffDocs(docs({ "a.md": ["1", "1"] }), docs({ "a.md": ["1"] })).changed[0].changed).toBe(1);
  });
});

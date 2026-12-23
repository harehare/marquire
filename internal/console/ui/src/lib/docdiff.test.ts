import { diffLines, hunks } from "./docdiff";

const show = (a: string[], b: string[]) => diffLines(a, b).map((l) => l.op + l.text).join("|");

describe("diffLines", () => {
  it("aligns what the two have in common", () => {
    expect(show(["a", "b", "c"], ["a", "B", "c"])).toBe(" a|-b|+B| c");
    expect(show([], ["x"])).toBe("+x");
    expect(show(["x"], [])).toBe("-x");
    expect(show(["1", "2", "3"], ["2", "3", "1"])).toBe("-1| 2| 3|+1");
    expect(show(["a", "a"], ["a"])).toBe(" a|-a");
  });

  it("keeps only the lines near a change, and marks what is left out", () => {
    const a = Array.from({ length: 20 }, (_, i) => String(i));
    const b = a.map((t) => (t === "2" || t === "17" ? t + "!" : t));
    const out = hunks(diffLines(a, b), 1).map((l) => (l ? l.op + l.text : "…"));
    expect(out).toEqual([" 1", "-2", "+2!", " 3", "…", " 16", "-17", "+17!", " 18"]);
  });
});

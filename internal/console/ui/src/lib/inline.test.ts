import { inline } from "./inline";

const em = (...children: unknown[]) => ({ tag: "em", children });
const strong = (...children: unknown[]) => ({ tag: "strong", children });
const link = (url: string, ...children: unknown[]) => ({ tag: "link", url, children });
const code = (text: string) => ({ tag: "code", text });

describe("inline", () => {
  it("reads emphasis, nested too", () => {
    expect(inline("*a* **b** ***c*** *d **e** f* ~~g~~")).toEqual([em("a"), " ", strong("b"), " ", strong(em("c")), " ", em("d ", strong("e"), " f"), " ", { tag: "del", children: ["g"] }]);
    expect(inline("**a *b***")).toEqual([strong("a ", em("b"))]);
  });
  it("leaves alone what only looks like markup", () => {
    expect(inline("2 \\* 3 a_b_c \\[n\\] [o] \\*s\\* x[^1] a ** b <T>")).toEqual(["2 * 3 a_b_c [n] [o] *s* x[^1] a ** b <T>"]);
  });
  it("reads code first", () => {
    expect(inline("``h`i`` `**x**` *`a*b`*")).toEqual([code("h`i"), " ", code("**x**"), " ", em(code("a*b"))]);
  });
  it("reads links and images", () => {
    expect(inline('[**j**](<k l> "m") ![s](t) [p](a_(b).md) <u@v.co> <http://x.y>')).toEqual([
      link("k l", strong("j")), " ", { tag: "image", url: "t", alt: "s" }, " ", link("a_(b).md", "p"), " ", link("mailto:u@v.co", "u@v.co"), " ", link("http://x.y", "http://x.y"),
    ]);
  });
  it("follows references to their definitions", () => {
    expect(inline("[u] [the U][u]", new Map([["u", "w.md"]]))).toEqual([link("w.md", "u"), " ", link("w.md", "the U")]);
  });
  it("drops tags, breaking the line at br", () => {
    expect(inline("<kbd>p</kbd> q<br>r\\\ns <img src=x onerror=y>")).toEqual(["p q\nr\ns "]);
  });
});

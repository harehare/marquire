import { renderToStaticMarkup } from "react-dom/server";
import { toBlock } from "../lib/document";
import { Markdown } from "./markdown";

it("shows the markup mq-db kept, with references followed", () => {
  const block = (pre: number, block_type: string, content: string, properties: object) => toBlock({ pre, block_type, content, depth: 0, lang: null, properties });
  const blocks = [block(1, "paragraph", "see it now", { markdown: "**see** [it][r] *now*" }), block(2, "definition", "r", { url: "https://example.com/" })];
  const html = renderToStaticMarkup(<Markdown blocks={blocks} path="a.md" known={null} onOpen={() => {}} />);

  expect(html).toContain('<strong>see</strong> <a href="https://example.com/" target="_blank" rel="noreferrer">it</a> <em>now</em>');
});

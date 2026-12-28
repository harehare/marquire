import type { ReactNode } from "react";
import { inline, type Span } from "../lib/inline";
import { definitions, layout, linksOf, pieces, resolveLink, type Block, type List } from "../lib/document";

interface Ctx { path: string; known: ReadonlySet<string> | null; onOpen: (path: string, anchor: string) => void }
type Inner = Ctx & { refs: ReadonlyMap<string, string> };

function LinkTo({ url, ctx, children }: { url: string; ctx: Ctx; children: ReactNode }) {
  const to = resolveLink(url, ctx.path, ctx.known);

  if (to.kind === "web") return <a href={to.url} target="_blank" rel="noreferrer">{children}</a>;

  if (to.kind === "document") return <button className="link" type="button" title={url} onClick={() => ctx.onOpen(to.path, to.anchor)}>{children}</button>;
  return <span className={to.kind === "missing" ? "md-missing" : undefined} title={to.kind === "missing" ? `${url} is not in this database` : url}>{children}</span>;
}

const spans = (list: Span[], ctx: Ctx): ReactNode => list.map((s, i) => {
  if (typeof s === "string") return s;

  if (s.tag === "code") return <code key={i} className="mono">{s.text}</code>;

  if (s.tag === "image") return <span key={i} className="md-image" title={s.url}>{s.alt}</span>;

  if (s.tag === "link") return <LinkTo key={i} url={s.url} ctx={ctx}>{spans(s.children, ctx)}</LinkTo>;
  const Tag = s.tag;
  return <Tag key={i}>{spans(s.children, ctx)}</Tag>;
});

// An mq-db that keeps no inline Markdown gives only the words and the links among them.
function Text({ b, ctx }: { b: Block; ctx: Inner }) {
  if (typeof b.props.markdown === "string") return spans(inline(b.props.markdown, ctx.refs), ctx);
  return pieces(b.content, linksOf(b)).map((p, i) => {
    if (!p.link) return p.text;
    const [kind, url] = p.link;

    if (kind === "image") return <span key={i} className="md-image" title={url}>{p.text}</span>;
    return <LinkTo key={i} url={url} ctx={ctx}>{p.text}</LinkTo>;
  });
}

const Items = ({ list, ctx }: { list: List; ctx: Inner }): ReactNode => {
  const items = list.items.map(({ block: b, children }) => {
    const task = typeof b.props.checked === "boolean";
    return (
      <li key={b.pre} data-pre={b.pre} className={task ? "task" : undefined}>
        {task && <input type="checkbox" checked={b.props.checked === true} disabled readOnly aria-label={b.content} />}
        <Text b={b} ctx={ctx} />
        {children.map((l, i) => <Items key={i} list={l} ctx={ctx} />)}
      </li>
    );
  });
  return list.ordered ? <ol start={list.start}>{items}</ol> : <ul>{items}</ul>;
};

const show = (v: unknown): string => (Array.isArray(v) ? v.map(show).join(", ") : v !== null && typeof v === "object" ? JSON.stringify(v) : String(v ?? ""));

function FrontMatter({ b }: { b: Block }) {
  const entries = Object.entries(b.props);

  if (!entries.length) return <pre className="mono">{b.content}</pre>;
  return <dl className="md-front">{entries.map(([k, v]) => <div key={k}><dt>{k}</dt><dd>{show(v)}</dd></div>)}</dl>;
}

function One({ b, ctx }: { b: Block; ctx: Inner }) {
  switch (b.type) {
    case "heading": {
      const H = `h${Math.min(Math.max(b.depth, 1), 6)}` as "h1";
      return <H data-pre={b.pre} data-slug={String(b.props.slug ?? "")}><Text b={b} ctx={ctx} /></H>;
    }
    case "yaml": case "toml": return <FrontMatter b={b} />;
    case "code": return <div data-pre={b.pre} className="md-block">{b.lang && <span className="md-lang">{b.lang}</span>}<pre className="mono" tabIndex={0}>{b.content}</pre></div>;
    case "html": return <pre data-pre={b.pre} className="mono md-html">{b.content}</pre>;
    case "math": return <pre data-pre={b.pre} className="mono">{b.content}</pre>;
    case "blockquote": return <blockquote data-pre={b.pre}><Text b={b} ctx={ctx} /></blockquote>;
    case "horizontal_rule": return <hr />;
    case "footnote": return <p data-pre={b.pre} className="muted">[{String(b.props.ident ?? "")}] <Text b={b} ctx={ctx} /></p>;
    default: return b.content ? <p data-pre={b.pre}><Text b={b} ctx={ctx} /></p> : null;
  }
}

// A document as it reads. Text nodes only: nothing in it is treated as HTML.
export function Markdown({ blocks, ...rest }: Ctx & { blocks: Block[] }) {
  const ctx: Inner = { ...rest, refs: definitions(blocks) };
  return layout(blocks).map((p, i) => {
    if (p.kind === "block") return <One key={i} b={p.block} ctx={ctx} />;

    if (p.kind === "list") return <Items key={i} list={p.list} ctx={ctx} />;
    const [head, ...rows] = p.rows;
    return (
      <div key={i} className="md-table">
        <table>
          <thead><tr>{head.map((c) => <th key={c.pre} data-pre={c.pre}><Text b={c} ctx={ctx} /></th>)}</tr></thead>
          <tbody>{rows.map((r) => <tr key={r[0].pre}>{r.map((c) => <td key={c.pre} data-pre={c.pre}><Text b={c} ctx={ctx} /></td>)}</tr>)}</tbody>
        </table>
      </div>
    );
  });
}

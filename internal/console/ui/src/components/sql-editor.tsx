import { forwardRef, useId, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { sqlSuggestions, sqlTokens, type Schema, type Suggestions } from "../lib/sql";

export interface SqlEditorHandle {
  focus: () => void;
  // The text selected in the box, trimmed, and where it starts: when there is one, that is what runs.
  selection: () => { text: string; start: number };
  // Puts the caret at a place in the text, without selecting anything or scrolling the page.
  caret: (at: number) => void;
  insert: (text: string) => void;
}

interface Props {
  value: string;
  onChange: (value: string) => void;
  tables: Schema;
  onRun: () => void;
}

// Position of the caret inside the textarea, measured on a hidden copy of its text.
function caretOffset(ta: HTMLTextAreaElement, pos: number) {
  const cs = getComputedStyle(ta), mirror = document.createElement("div");

  for (const p of ["fontFamily", "fontSize", "fontWeight", "lineHeight", "letterSpacing", "paddingTop", "paddingRight", "paddingBottom", "paddingLeft",
    "borderTopWidth", "borderRightWidth", "borderBottomWidth", "borderLeftWidth", "boxSizing", "tabSize"] as const) mirror.style[p] = cs[p];
  Object.assign(mirror.style, { position: "absolute", visibility: "hidden", whiteSpace: "pre-wrap", overflowWrap: "break-word", width: ta.offsetWidth + "px", top: "0", left: "0" });
  const mark = document.createElement("span");
  mark.textContent = "​";
  mirror.append(document.createTextNode(ta.value.slice(0, pos)), mark);
  ta.parentElement!.append(mirror);
  const r = { left: mark.offsetLeft, top: mark.offsetTop - ta.scrollTop, line: parseFloat(cs.lineHeight) || 20 };
  mirror.remove();
  return r;
}

// A textarea with SQL colours painted by a <pre> behind it, and completion. The text stays in the
// <textarea> (so typing, selection, IME and completion are the browser's own). Everything drawn
// is a React element: nothing typed is read as markup.
export const SqlEditor = forwardRef<SqlEditorHandle, Props>(function SqlEditor({ value, onChange, tables, onRun }, ref) {
  const ta = useRef<HTMLTextAreaElement>(null);
  const layer = useRef<HTMLPreElement>(null);
  const box = useRef<HTMLUListElement>(null);
  const caret = useRef<number | null>(null);
  const listId = "suggest-" + useId();
  const [cur, setCur] = useState<Suggestions | null>(null);
  const [active, setActive] = useState(0);
  const [at, setAt] = useState({ left: 0, top: 0 });

  useImperativeHandle(ref, () => ({
    focus: () => ta.current?.focus(),
    selection: () => {
      const t = ta.current!, raw = t.value.slice(t.selectionStart, t.selectionEnd);
      return { text: raw.trim(), start: t.selectionStart + raw.length - raw.trimStart().length };
    },
    caret: (at) => { const t = ta.current!; t.focus({ preventScroll: true }); t.setSelectionRange(at, at); },
    insert: (text) => {
      const t = ta.current!;
      const start = t.selectionStart, end = t.selectionEnd;
      caret.current = start + text.length;
      onChange(t.value.slice(0, start) + text + t.value.slice(end));
      t.focus();
    },
  }), [onChange]);

  useLayoutEffect(() => {
    if (caret.current !== null && ta.current) { ta.current.setSelectionRange(caret.current, caret.current); caret.current = null; }
  }, [value]);

  // Keep the popup inside the box, now that it has a width.
  useLayoutEffect(() => {
    const t = ta.current, b = box.current;

    if (!cur || !t || !b) return;
    const left = Math.max(0, Math.min(at.left, t.offsetLeft + t.offsetWidth - b.offsetWidth));

    if (left !== at.left) setAt((a) => ({ ...a, left }));
  }, [cur, at.left]);

  useLayoutEffect(() => {
    box.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: "nearest" });
  }, [active, cur]);

  const nodes = useMemo(() => {
    const kids: ReactNode[] = [];

    for (const [type, s] of sqlTokens(value)) {
      if (type === "word" || type === "other") { // plain text: merge with the previous plain run
        const last = kids[kids.length - 1];
        if (typeof last === "string") kids[kids.length - 1] = last + s; else kids.push(s);
      } else kids.push(<span key={kids.length} className={"tok-" + type}>{s}</span>);
    }

    if (value.endsWith("\n")) kids.push("​"); // a final empty line, as the textarea shows it
    return kids;
  }, [value]);

  const close = () => setCur(null);
  const open = (t: HTMLTextAreaElement, force: boolean) => {
    if (t.selectionStart !== t.selectionEnd) return close();
    const r = sqlSuggestions(t.value, t.selectionStart, tables, force);

    if (!r) return close();
    const c = caretOffset(t, r.start);
    setCur(r); setActive(0);
    setAt({ left: c.left + t.offsetLeft, top: t.offsetTop + c.top + c.line + 2 });
  };
  const accept = (i: number) => {
    const t = ta.current!, it = cur!.items[i], { start, end } = cur!;
    caret.current = start + it.insert.length + (it.caret || 0);
    onChange(t.value.slice(0, start) + it.insert + t.value.slice(end));
    close(); t.focus();
  };
  const keys = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if ((e.ctrlKey || e.metaKey) && e.key === " ") { e.preventDefault(); open(e.currentTarget, true); return; }

    if ((e.metaKey || e.ctrlKey) && e.key === "Enter") { e.preventDefault(); onRun(); return; }

    if (!cur) return;

    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setActive((active + (e.key === "ArrowDown" ? 1 : cur.items.length - 1)) % cur.items.length);
    } else if (e.key === "Enter" || e.key === "Tab") { e.preventDefault(); accept(active); }
    else if (e.key === "Escape") { e.preventDefault(); close(); }
    else if (e.key === "ArrowLeft" || e.key === "ArrowRight" || e.key === "Home" || e.key === "End") close();
  };
  const syncScroll = () => {
    if (layer.current && ta.current) { layer.current.scrollTop = ta.current.scrollTop; layer.current.scrollLeft = ta.current.scrollLeft; }
  };

  return (
    <div className="editor hl-on">
      <pre ref={layer} className="hl-layer" aria-hidden="true">{nodes}</pre>
      <textarea ref={ta} className="mono" rows={7} spellCheck={false} autoComplete="off" autoCapitalize="off" aria-label="Query" placeholder="SELECT path FROM documents LIMIT 10"
        value={value} onChange={(e) => { onChange(e.target.value); open(e.target, false); }} onKeyDown={keys} onScroll={syncScroll} onBlur={close} onClick={close}
        aria-autocomplete="list" aria-controls={listId} aria-activedescendant={cur ? `${listId}-${active}` : undefined} />
      <ul ref={box} className="suggest" id={listId} role="listbox" hidden={!cur} style={{ left: at.left, top: at.top }}>
        {cur?.items.map((it, i) => (
          <li key={it.kind + it.label} id={`${listId}-${i}`} role="option" aria-selected={i === active} className={"suggest-item " + it.kind}
            onMouseDown={(e) => { e.preventDefault(); accept(i); }}>
            <span className="mono">{it.label}</span>
            <span className="tag">{it.detail ? `${it.kind} · ${it.detail}` : it.kind}</span>
          </li>
        ))}
      </ul>
    </div>
  );
});

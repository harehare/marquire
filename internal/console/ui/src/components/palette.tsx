import { useEffect, useRef, useState, type KeyboardEvent } from "react";
import { useLocation, useNavigate } from "react-router";
import { useDatabases, useOrgs } from "../api/hooks";
import { useMe } from "../auth/session";
import { DATABASE_TABS } from "../pages/database/tabs";
import { ADMIN, databasePath, locate, NAV, orgPath, routePath, SETTINGS } from "../routes";
import { Modal } from "./dialog";

interface Place { key: string; label: string; hint: string; to: string; state?: object }

const MAX_SHOWN = 12;

// Every typed word has to be somewhere in the entry.
export const matches = (typed: string, text: string) => typed.toLowerCase().split(/\s+/).every((w) => text.toLowerCase().includes(w));

function Palette({ onClose }: { onClose: () => void }) {
  const me = useMe();
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const { detail } = locate(pathname);
  const dbs = useDatabases().data?.items ?? [];
  const orgs = useOrgs().data?.items ?? [];
  const input = useRef<HTMLInputElement>(null);
  const [typed, setTyped] = useState("");
  const [at, setAt] = useState(0);
  const tabs = (id: string, name: string): Place[] => DATABASE_TABS.map(([t, label]) => ({ key: id + t, label: `${name}: ${label}`, hint: "Section", to: databasePath(me.org.id, id) + "#" + t }));
  const here = dbs.find((d) => d.id === detail);
  const all: Place[] = [
    ...(here ? tabs(here.id, here.name) : []),
    ...dbs.map((d) => ({ key: d.id, label: d.name, hint: d.branch ? "Branch" : "Database", to: databasePath(me.org.id, d.id) })),
    ...[...NAV, ...SETTINGS, ...(me.platform_admin ? ADMIN : [])].map((r) => ({ key: r.view, label: r.label, hint: "Screen", to: routePath(r, me.org.id) })),
    ...orgs.filter((o) => o.id !== me.org.id).map((o) => ({ key: o.id, label: o.name, hint: "Organization", to: routePath(NAV[0], o.id) })),
    ...(typed.trim() ? dbs.filter((d) => d !== here).flatMap((d) => tabs(d.id, d.name)) : []),
  ];
  const words = typed.trim();
  const shown = all.filter((p) => matches(words, p.label + " " + p.hint)).slice(0, MAX_SHOWN);

  if (words) shown.push({ key: "search-all", label: `Search every database for “${words}”`, hint: "Search", to: orgPath(me.org.id, "/search?q=" + encodeURIComponent(words)), state: { run: true } });
  const go = (p?: Place) => { if (p) { onClose(); void navigate(p.to, { state: p.state }); } };

  const keys = (e: KeyboardEvent) => {
    if (e.nativeEvent.isComposing) return; // Enter picks a word in an IME

    if (e.key === "Enter") { e.preventDefault(); go(shown[at]); }
    else if ((e.key === "ArrowDown" || e.key === "ArrowUp") && shown.length) { e.preventDefault(); setAt((at + (e.key === "ArrowDown" ? 1 : -1) + shown.length) % shown.length); }
  };
  return (
    <Modal onClose={onClose} label="Go to" initialFocus={input}>
      <input ref={input} type="text" role="combobox" aria-expanded="true" aria-controls="palette-list" aria-activedescendant={shown[at] && "palette-" + at} aria-label="go to" placeholder="A database, a section, a screen, or words to search for"
        autoComplete="off" value={typed} onChange={(e) => { setTyped(e.target.value); setAt(0); }} onKeyDown={keys} />
      <ul id="palette-list" className="palette" role="listbox" aria-label="places">
        {shown.map((p, i) => (
          <li key={p.key} id={"palette-" + i} role="option" aria-selected={i === at} className="suggest-item" onMouseMove={() => setAt(i)} onClick={() => go(p)}>
            <span>{p.label}</span><span className="tag">{p.hint}</span>
          </li>
        ))}
      </ul>
    </Modal>
  );
}

const APPLE = /Mac|iPhone|iPad/.test(navigator.userAgent);

// A jump to any database, section or screen, with ⌘K or Ctrl+K.
export function GoTo() {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const keys = (e: globalThis.KeyboardEvent) => {
      if (e.key.toLowerCase() !== "k" || !(APPLE ? e.metaKey : e.ctrlKey) || e.shiftKey || e.altKey) return;
      e.preventDefault();

      if (!document.querySelector("dialog[open]")) setOpen(true);
    };
    document.addEventListener("keydown", keys);
    return () => document.removeEventListener("keydown", keys);
  }, []);
  return (
    <>
      <button className="goto" type="button" onClick={() => setOpen(true)}><span>Go to…</span><kbd>{APPLE ? "⌘K" : "Ctrl K"}</kbd></button>
      {open && <Palette onClose={() => setOpen(false)} />}
    </>
  );
}

// Search, copy buttons and "Try it" for the reference. The page is complete without this file.
"use strict";
const $ = (sel, from = document) => from.querySelector(sel), $$ = (sel, from = document) => [...from.querySelectorAll(sel)];
const stored = (s, key) => { try { return s.getItem(key); } catch { return null; } };
const el = (tag, props = {}, ...kids) => { const e = Object.assign(document.createElement(tag), props); e.append(...kids); return e; };

const theme = stored(localStorage, "marquire.theme"); // chosen in the console
if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme;

// Search: every word has to be in an entry.
const box = $("#search"), count = $("#count");
const entries = $$("main article").map((article) => ({
  article, link: $(`.side a[href="#${article.id}"]`)?.parentElement,
  text: (article.id + " " + $$("h3, .summary, .about", article).map((e) => e.textContent).join(" ")).toLowerCase(),
}));
function filter() {
  const words = box.value.toLowerCase().split(/\s+/).filter(Boolean);
  let shown = 0;
  for (const e of entries) {
    const hit = words.every((w) => e.text.includes(w));
    e.article.hidden = !hit;
    if (e.link) e.link.hidden = !hit;
    if (hit) shown++;
  }
  for (const s of $$("main section")) s.hidden = words.length > 0 && !$("article:not([hidden])", s);
  for (const li of $$(".side > ul > li")) li.hidden = words.length > 0 && !$("li:not([hidden])", li);
  count.textContent = !words.length ? "" : shown ? `${shown} found` : "Nothing matches.";
}
box.addEventListener("input", () => { filter(); if (box.value) scrollTo(0, 0); });
box.addEventListener("keydown", (e) => { if (e.key === "Escape") { box.value = ""; filter(); } });
addEventListener("keydown", (e) => {
  if (e.key === "/" && !e.ctrlKey && !e.metaKey && !/^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName)) { e.preventDefault(); box.focus(); box.select(); }
});
// A link to something the search hides shows everything again.
addEventListener("click", (e) => {
  const id = e.target.closest?.('a[href^="#"]')?.hash.slice(1), to = id && document.getElementById(id);
  if (to?.closest("[hidden]")) { box.value = ""; filter(); }
});

// Copy.
for (const pre of $$("main pre")) {
  const b = el("button", { type: "button", className: "copy", textContent: "Copy" });
  b.addEventListener("click", async () => {
    try { await navigator.clipboard.writeText($("code", pre).textContent); b.textContent = "Copied"; } catch { b.textContent = "Select the text to copy it"; }
    setTimeout(() => { b.textContent = "Copy"; }, 1500);
  });
  pre.before(el("div", { className: "copy-row" }, b));
}

// The language opened in one place is open everywhere.
function language(lang) {
  for (const d of $$("details[data-lang]")) d.open = d.dataset.lang === lang;
}
const LANG = "marquire.api-language", lang = stored(localStorage, LANG);
if (lang && $(`details[data-lang="${CSS.escape(lang)}"]`)) language(lang);
addEventListener("click", (e) => {
  const d = e.target.closest?.("summary")?.parentElement;
  if (!d?.dataset.lang || d.open) return;
  e.preventDefault();
  const top = d.getBoundingClientRect().top;
  language(d.dataset.lang);
  scrollBy(0, d.getBoundingClientRect().top - top); // what opened above moved it
  try { localStorage.setItem(LANG, d.dataset.lang); } catch { /* not kept */ }
});

// Try it: reads only, as whoever is signed in to the console in this tab.
const MAX = 100_000;
const get = (path, session) => fetch("/v1" + path, { headers: session ? { "X-Marquire-Session": session } : {}, cache: "no-store", redirect: "error" });
const known = {}; // the caller's own databases and organizations, to choose from
const LISTS = { DATABASE_ID: "/databases?page_size=100", ORG_ID: "/orgs?page_size=100" };
async function suggest(input, session) {
  const kind = input.placeholder;
  if (!LISTS[kind] || !session) return;
  known[kind] ??= get(LISTS[kind], session).then(async (r) => (r.ok ? (await r.json()).items : []), () => []);
  const items = await known[kind], id = "list-" + kind;
  if (!document.getElementById(id)) document.body.append(el("datalist", { id }, ...items.map((x) => el("option", { value: x.id, label: x.name }))));
  input.setAttribute("list", id);
  if (!input.value && items[0]) input.value = items[0].id;
}
for (const form of $$("form.try")) {
  const open = el("button", { type: "button", className: "try-open", textContent: "Try it" }), out = $(".try-out", form), send = $("button[type=submit]", form);
  const isPublic = "public" in form.dataset;
  form.before(open);
  open.addEventListener("click", () => {
    open.remove(); form.hidden = false;
    const session = stored(sessionStorage, "marquire.session");
    if (!isPublic && !session) {
      form.replaceChildren(el("p", {}, el("a", { href: "/login", textContent: "Sign in to the console" }), " in this tab, then come back: the request is made as you."));
      return;
    }
    for (const input of $$("input", form)) void suggest(input, session);
    ($("input", form) ?? send).focus();
  });
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    let path = form.dataset.path;
    const query = new URLSearchParams();
    for (const i of $$("input", form)) {
      if (i.dataset.in === "path") path = path.replace(`{${i.name}}`, encodeURIComponent(i.value.trim()));
      else if (i.value.trim()) query.set(i.name, i.value.trim());
    }
    const q = query.toString(), start = performance.now();
    send.disabled = true; out.replaceChildren("Reading…");
    try {
      const res = await get(path + (q ? "?" + q : ""), isPublic ? null : stored(sessionStorage, "marquire.session"));
      let text = await res.text();
      const ms = Math.round(performance.now() - start);
      try { text = JSON.stringify(JSON.parse(text), null, 2); } catch { /* as it is */ }
      const cut = text.length > MAX;
      out.replaceChildren(
        el("p", { className: res.ok ? "good" : "bad", textContent: `${res.status} · ${ms} ms${cut ? " · only the beginning is shown" : ""}` }),
        el("pre", { tabIndex: 0 }, el("code", { textContent: cut ? text.slice(0, MAX) : text })));
      if (res.status === 401) out.append(el("p", {}, "The sign-in has ended. ", el("a", { href: "/login", textContent: "Sign in again" }), "."));
    } catch { out.replaceChildren(el("p", { className: "bad", textContent: "Could not reach the service." })); }
    send.disabled = false;
  });
}
document.documentElement.classList.add("js");

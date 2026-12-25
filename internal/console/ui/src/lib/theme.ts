export type Theme = "system" | "light" | "dark";
export const THEMES: [Theme, string][] = [["system", "System"], ["light", "Light"], ["dark", "Dark"]];

const KEY = "marquire.theme";

export function savedTheme(): Theme {
  try { const t = localStorage.getItem(KEY); return t === "light" || t === "dark" ? t : "system"; } catch { return "system"; }
}

// The colours follow color-scheme (light-dark() in app.css).
export function applyTheme(t: Theme) {
  document.documentElement.style.colorScheme = t === "system" ? "" : t;
}

export function saveTheme(t: Theme) {
  applyTheme(t);

  try { if (t === "system") localStorage.removeItem(KEY); else localStorage.setItem(KEY, t); } catch { /* it holds until the page closes */ }
}

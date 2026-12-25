export const human = (n: number) => (n >= 1e9 ? (n / 1e9).toFixed(1) + " GB" : n >= 1e6 ? (n / 1e6).toFixed(1) + " MB" : n >= 1e3 ? (n / 1e3).toFixed(1) + " KB" : n + " B");
export const num = (n: number) => n.toLocaleString();
export const hours = (s: number) => (s >= 3600 ? (s / 3600).toFixed(1) + " h" : Math.round(s / 60) + " min");
export const fmt = (t?: string | null) => (t ? new Date(t).toLocaleString() : "—");
// "3 min ago"; the full time belongs in a tooltip.
export function ago(t: string, now = Date.now()): string {
  const s = Math.max(0, (now - Date.parse(t)) / 1000);

  if (s < 60) return "just now";

  if (s < 3600) return Math.floor(s / 60) + " min ago";

  if (s < 86400) return Math.floor(s / 3600) + " h ago";
  return s < 7 * 86400 ? Math.floor(s / 86400) + " d ago" : new Date(t).toLocaleDateString();
}
export const plural = (n: number, one: string, many = one + "s") => `${num(n)} ${n === 1 ? one : many}`;
export const stamp = () => new Date().toISOString().replace(/[:T]/g, "-").slice(0, 19);

// "tokens/01a26510-cc1e-72ab-87c7-314815c370d4" is read by its kind and first characters.
export const shortIds = (s: string) => s.replace(/\b([0-9a-f]{8})-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/g, "$1…");

// "Firefox on macOS" from a User-Agent, or the start of it for clients that are not browsers
// (the CLI, SDKs). The full text is the cell's tooltip.
export function device(ua?: string): string {
  if (!ua) return "Unknown client";
  const browser = [["Edg/", "Edge"], ["OPR/", "Opera"], ["Firefox/", "Firefox"], ["Chrome/", "Chrome"], ["Safari/", "Safari"]].find(([k]) => ua.includes(k))?.[1];
  const os = [["iPhone", "iOS"], ["iPad", "iPadOS"], ["Android", "Android"], ["Mac OS X", "macOS"], ["Macintosh", "macOS"], ["Windows", "Windows"], ["Linux", "Linux"]].find(([k]) => ua.includes(k))?.[1];

  if (browser) return os ? `${browser} on ${os}` : browser;
  return ua.length > 40 ? ua.slice(0, 40) + "…" : ua;
}

export const DB_NAME_PATTERN = "[a-z]([a-z0-9\\-]{0,61}[a-z0-9])?";

/** A duration given in milliseconds. */
export const millis = (n: number) => (n >= 60000 ? (n / 60000).toFixed(1) + " min" : n >= 1000 ? (n / 1000).toFixed(2) + " s" : n >= 10 ? Math.round(n) + " ms" : n.toFixed(1) + " ms");

// Whether a database is so new that its first measurement, taken about once a minute, may be to come.
export const isNew = (d: { create_time: string }) => Date.now() - Date.parse(d.create_time) < 5 * 60_000;

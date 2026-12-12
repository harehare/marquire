// Per-database history and saved queries live in this browser (localStorage), never on the server.
export const mem = {
  get<T>(k: string): T[] {
    try { return JSON.parse(localStorage.getItem(k) || "null") || []; } catch { return []; }
  },
  set(k: string, v: unknown) {
    try { localStorage.setItem(k, JSON.stringify(v)); } catch { /* storage full or blocked: keep working without it */ }
  },
};

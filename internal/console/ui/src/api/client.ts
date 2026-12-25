// The API on the same origin (/v1). The token lives in sessionStorage: per tab, gone when the tab closes.

const TOKEN = "marquire.token";
const TOKEN_ID = "marquire.tokenId";

export const tokenStore = {
  get token(): string | null { return sessionStorage.getItem(TOKEN); },
  // The id of the console's own token, so a switch to another organization can revoke it.
  get tokenId(): string | null { return sessionStorage.getItem(TOKEN_ID); },
  set(token: string | null, id: string | null = null) {
    if (token) sessionStorage.setItem(TOKEN, token); else sessionStorage.removeItem(TOKEN);

    if (id) sessionStorage.setItem(TOKEN_ID, id); else sessionStorage.removeItem(TOKEN_ID);
  },
};

export interface Problem {
  type?: string;
  title?: string;
  detail?: string;
  error?: string;
  errors?: { field: string; message: string }[];
  retry_after_seconds?: number;
}

export class ApiError extends Error {
  constructor(readonly problem: Problem, readonly status: number) {
    super(problem.detail || problem.title || problem.error || "request failed");
  }

  get kind(): string { return this.problem.type || ""; }
}

// The one place that learns the token was refused: the session provider signs out.
let unauthorized: () => void = () => {};
export const onUnauthorized = (fn: () => void) => { unauthorized = fn; };

export interface Result<T> { data: T; headers: Headers }

export async function request<T>(method: string, path: string, body?: unknown, extra?: Record<string, string>): Promise<Result<T>> {
  const headers: Record<string, string> = { ...extra };
  const token = tokenStore.token;
  let payload: BodyInit | undefined;

  if (body instanceof Blob) payload = body; // the caller names its Content-Type
  else if (body !== undefined) { headers["Content-Type"] = "application/json"; payload = JSON.stringify(body); }

  if (token) headers["Authorization"] = "Bearer " + token;
  const res = await fetch("/v1" + path, { method, headers, body: payload });
  const text = await res.text();
  let data: unknown = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = { title: text }; }

  if (!res.ok) {
    const problem = (data && typeof data === "object" ? data : { title: res.statusText }) as Problem;

    if (res.status === 401 && token && !/mfa|credentials/.test(problem.type || "")) unauthorized();
    throw new ApiError(problem, res.status);
  }
  return { data: data as T, headers: res.headers };
}

export async function api<T = unknown>(method: string, path: string, body?: unknown, extra?: Record<string, string>): Promise<T> {
  return (await request<T>(method, path, body, extra)).data;
}

export const idempotencyKey = (): Record<string, string> => ({ "Idempotency-Key": crypto.randomUUID() });

// What a person should read for any failure: the message, field errors and a retry hint.
export function describeError(e: unknown): string {
  if (!(e instanceof ApiError)) return e instanceof Error ? e.message : String(e);

  if (e.status === 412) return "Someone changed this at the same moment, so nothing was done. Look at how it is now and try again.";

  // A session keeps what the role allowed when it began.
  if (e.status === 403 && e.message.startsWith("token lacks scope")) return "Your sign-in does not allow this. If your role was changed, log out and in again.";
  const fields = e.problem.errors?.map((x) => `${x.field}: ${x.message}`).join("; ");
  return e.message + (fields ? ` (${fields})` : "") + (e.problem.retry_after_seconds ? ` Try again in ${e.problem.retry_after_seconds}s.` : "");
}

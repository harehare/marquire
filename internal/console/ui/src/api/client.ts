// The API on the same origin (/v1). The session's token is in a cookie that scripts cannot read;
// sessionStorage keeps which session this tab uses, so tabs can be in different organizations.

const SESSION = "marquire.session";

for (const old of ["marquire.token", "marquire.tokenId"]) sessionStorage.removeItem(old); // the token itself used to be here

export const sessionStore = {
  get id(): string | null { return sessionStorage.getItem(SESSION); },
  set(id: string | null) { if (id) sessionStorage.setItem(SESSION, id); else sessionStorage.removeItem(SESSION); },
};

// What every request carries: another site cannot send it, and without it the cookie does nothing.
export const sessionHeader = (): Record<string, string> => ({ "X-Marquire-Session": sessionStore.id ?? "new" });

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

// Asks the person to show that it is them, and says whether they did.
let confirmIdentity: () => Promise<boolean> = async () => false;
export const onConfirmationRequired = (fn: () => Promise<boolean>) => { confirmIdentity = fn; };

export interface Result<T> { data: T; headers: Headers }

export async function request<T>(method: string, path: string, body?: unknown, extra?: Record<string, string>): Promise<Result<T>> {
  const headers: Record<string, string> = { ...extra, ...sessionHeader() };
  const signedIn = sessionStore.id !== null;
  let payload: BodyInit | undefined;

  if (body instanceof Blob) payload = body; // the caller names its Content-Type
  else if (body !== undefined) { headers["Content-Type"] = "application/json"; payload = JSON.stringify(body); }

  const res = await fetch("/v1" + path, { method, headers, body: payload });
  const text = await res.text();
  let data: unknown = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = { title: text }; }

  if (!res.ok) {
    const problem = (data && typeof data === "object" ? data : { title: res.statusText }) as Problem;

    if (res.status === 401 && signedIn && !/mfa|credentials/.test(problem.type || "")) unauthorized();

    if (problem.type?.endsWith(":confirmation-required") && await confirmIdentity()) return request(method, path, body, extra);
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

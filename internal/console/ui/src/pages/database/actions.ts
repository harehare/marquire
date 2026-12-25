import { api, idempotencyKey, request } from "../../api/client";
import type { Database } from "../../api/types";

// Both name the version they were made against, and carry a key so they run once.
const guarded = async (id: string) => ({ "If-Match": (await request<Database>("GET", "/databases/" + id)).headers.get("ETag") ?? "", ...idempotencyKey() });

export const patchDatabase = async (id: string, patch: { config: Database["config"] }) => api("PATCH", "/databases/" + id, patch, await guarded(id));
export const deleteDatabase = async (id: string) => api("DELETE", "/databases/" + id, undefined, await guarded(id));

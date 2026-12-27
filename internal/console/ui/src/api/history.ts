import { useQuery } from "@tanstack/react-query";
import { api } from "./client";
import type { List } from "./types";

export interface Version { version: string; time: string; kind: "write" | "restore" | "delete" | "found"; size: number }
export interface DeletedDocument { path: string; delete_time: string }

const at = (id: string) => `/databases/${id}/documents`;
const q = encodeURIComponent;

// Keyed like the other reads that count as queries (see docs.ts).
export const useVersions = (id: string, path: string) => useQuery({
  queryKey: ["sql", id, "history", path], staleTime: Infinity, gcTime: 0, retry: false,
  queryFn: async () => (await api<List<Version>>("GET", `${at(id)}/history?path=${q(path)}`)).items,
});

export const useDeletedDocuments = (id: string, enabled: boolean) => useQuery({
  queryKey: ["sql", id, "deleted"], enabled, staleTime: Infinity, retry: false,
  queryFn: async () => (await api<List<DeletedDocument>>("GET", `${at(id)}/deleted`)).items,
});

export const readVersion = async (id: string, path: string, v?: Version) =>
  !v || v.kind === "delete" ? "" : (await api<{ content: string }>("GET", `${at(id)}/content?path=${q(path)}&version=${q(v.version)}`)).content;

export const restoreDocument = (id: string, path: string, version?: string) => api("POST", `${at(id)}/restore`, { path, ...(version ? { version } : {}) });
export const clearHistory = (id: string) => api("DELETE", `${at(id)}/history?all=true`);

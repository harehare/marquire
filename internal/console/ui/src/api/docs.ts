import { useQuery } from "@tanstack/react-query";
import { api } from "./client";
import { toBlock, type Block } from "../lib/document";
import { selectFrom, selectObjects, selectRows } from "./query";
import type { ImportResult } from "./types";

export const MAX_DOC_BYTES = 900 * 1024; // the gateway refuses a request body over 1 MiB, JSON escaping included
export const MAX_LISTED = 1000; // paths shown in the documents tab
export const MAX_ARCHIVE_BYTES = 32 * 1024 * 1024; // what one import accepts
export const isArchive = (f: File) => /\.(zip|tar\.gz|tgz)$/i.test(f.name);

export interface Doc { path: string; title: string; tags: string[]; blocks: number; langs: string[] }

const parseList = (v: unknown): string[] => {
  try { const x = typeof v === "string" ? JSON.parse(v) : v; return Array.isArray(x) ? x.map(String) : []; } catch { return []; }
};

// Sends an archive of Markdown files; the service unpacks it and puts each file in as a document.
export const importArchive = (id: string, file: File, strip: boolean) =>
  api<ImportResult>("POST", `/databases/${id}/import` + (strip ? "?strip=1" : ""), file, { "Content-Type": "application/gzip" });

export const putDocument = (id: string, path: string, content: string) => api("PUT", `/databases/${id}/documents`, { path, content });
export const deleteDocument = (id: string, path: string) => api("DELETE", `/databases/${id}/documents?path=${encodeURIComponent(path)}`);

// The queries below count against the monthly allowance, so each is read once and kept until
// something changes the documents (invalidate ["sql", id]) or Refresh is pressed. Their keys start
// with "sql" so a routine refresh of the screen leaves them alone.

// What the database holds, one entry per document.
export function useDocs(id: string, enabled: boolean) {
  return useQuery({
    queryKey: ["sql", id, "docs"], enabled, staleTime: Infinity,
    queryFn: async (): Promise<Doc[]> => {
      const rows = await selectRows(id, `SELECT path, title, tags, block_count, code_languages FROM documents ORDER BY path LIMIT ${MAX_LISTED + 1}`);
      return rows.filter((x) => x[0]).map(([path, title, tags, blocks, langs]) => ({
        path: String(path), title: String(title || ""), tags: parseList(tags), blocks: Number(blocks) || 0, langs: parseList(langs),
      }));
    },
  });
}

// How many blocks of each kind and language.
export function useBlockCounts(id: string, enabled: boolean) {
  return useQuery({
    queryKey: ["sql", id, "blocks"], enabled, staleTime: Infinity,
    queryFn: () => selectRows(id, "SELECT block_type, lang, COUNT(*) AS n FROM blocks GROUP BY block_type, lang"),
  });
}

const sqlText = (v: string) => "'" + v.replace(/'/g, "''") + "'";

// The blocks of one document, in reading order.
export const documentBlocks = async (id: string, path: string): Promise<Block[]> =>
  (await selectObjects(id, `SELECT b.pre, b.block_type, b.content, b.depth, b.lang, b.properties FROM blocks b JOIN documents d ON d.id = b.document_id WHERE d.path = ${sqlText(path)} ORDER BY b.pre`)).map(toBlock);

// The documents that link to this one. An mq-db without the links table has none to tell.
export const backlinks = (id: string, path: string): Promise<string[]> =>
  selectRows(id, `SELECT DISTINCT d.path AS path FROM links l JOIN documents d ON d.id = l.document_id JOIN documents t ON t.id = l.target_document_id WHERE t.path = ${sqlText(path)} AND d.path <> ${sqlText(path)} ORDER BY path LIMIT 50`)
    .then((rows) => rows.map((r) => String(r[0])), () => []);

export const MAX_HITS = 50;

export interface Hit { path: string; section: string; block_type: string; content: string; depth: number; lang: string; pre: number }

// The blocks that hold the words, best match first.
export const findBlocks = async (id: string, words: string): Promise<Hit[]> =>
  (await selectFrom<{ items: Hit[] }>(id, "search", { query: words, limit: MAX_HITS })).items;

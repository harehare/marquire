import { useQuery } from "@tanstack/react-query";
import { api } from "./client";
import type { Database, List } from "./types";

// Something is in flight when a database is being created or deleted: the screen polls until it settles.
export const databaseBusy = (d: Database) => d.state === "creating" || d.state === "deleting";

// Every database, for the sidebar and the screens.
export function useDatabases() {
  return useQuery({
    queryKey: ["databases"],
    queryFn: () => api<List<Database>>("GET", "/databases?page_size=100"),
    refetchInterval: (q) => (q.state.data?.items.some(databaseBusy) ? 1500 : false),
  });
}

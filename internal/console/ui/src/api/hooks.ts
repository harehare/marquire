import { useQuery } from "@tanstack/react-query";
import { api } from "./client";
import type { Database, InvitationPreview, List, OrgSummary } from "./types";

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

// The organizations of the person, for the switcher and the screens.
export const useOrgs = () => useQuery({ queryKey: ["orgs"], queryFn: () => api<List<OrgSummary>>("GET", "/orgs?page_size=100") });

// What an invitation is to, by the token in its link.
export const useInvitation = (token: string) => useQuery({
  queryKey: ["invitation", token], enabled: !!token, retry: false, staleTime: Infinity,
  queryFn: () => api<InvitationPreview>("POST", "/invitations/preview", { token }),
});

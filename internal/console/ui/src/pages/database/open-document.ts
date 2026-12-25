import { useLocation, useNavigate, useSearchParams } from "react-router";
import type { Place } from "./document-view";

// The open document lives in the address (?doc=guides/a.md#documents), so it can be linked to and Back works.
export function useOpenDocument() {
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const { state } = useLocation() as { state: { at?: Place } | null };
  return {
    path: params.get("doc"),
    at: state?.at,
    open: (path: string | null, at?: Place) => void navigate(
      { search: path ? "?doc=" + encodeURIComponent(path).replaceAll("%2F", "/") : "", hash: "documents" }, { state: { at } }),
  };
}

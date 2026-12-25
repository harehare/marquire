import { useQueryClient } from "@tanstack/react-query";
import { useCallback } from "react";
import { useFlash } from "../components/flash";

// Runs something the person asked for: shows its message or its error, then refreshes what is on
// screen. Reads that count against the monthly query allowance (key "sql") are left alone.
export function useAction() {
  const { say, fail, clear } = useFlash();
  const qc = useQueryClient();
  return useCallback(async (fn: () => Promise<unknown>, ok?: string): Promise<boolean> => {
    clear();
    let success = true;
    try {
      await fn();

      if (ok) say("ok", ok);
    } catch (e) { fail(e); success = false; }
    await qc.invalidateQueries({ predicate: (q) => q.queryKey[0] !== "sql" });
    return success;
  }, [say, fail, clear, qc]);
}

import type { Database } from "../api/types";

export interface Listed { db: Database; depth: number; source?: Database }

// The databases with each branch right after the one it was made from. A branch whose source is
// not in the list stays at the top level.
export function branchTree(list: Database[]): Listed[] {
  const byId = new Map(list.map((d) => [d.id, d]));
  const under = (id: string | undefined, depth: number): Listed[] => list
    .filter((d) => {
      const from = d.branch?.database_id;
      return (from && byId.has(from) ? from : undefined) === id;
    })
    .flatMap((d) => [{ db: d, depth, source: d.branch && byId.get(d.branch.database_id) }, ...under(d.id, depth + 1)]);
  return under(undefined, 0);
}

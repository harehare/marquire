export const ROLE_HELP: Record<string, string> = {
  member: "Uses every database: runs queries, changes documents, and creates databases, branches and backups. Cannot delete databases or change the organization.",
  admin: "Also deletes databases and brings them back, invites and removes people, and changes the organization's settings.",
  owner: "Also makes and removes owners. An organization always has at least one.",
};

const RANK = ["member", "admin", "owner"];

// The roles someone may give.
export const rolesFor = (mine: string) => (mine === "owner" ? RANK : mine === "admin" ? RANK.slice(0, 2) : []);
export const isRaise = (from: string, to: string) => RANK.indexOf(to) > RANK.indexOf(from);
export const aRole = (role: string) => (role === "member" ? "a " : "an ") + role;

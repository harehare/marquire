import type { Access, Database } from "../api/types";

export const ROLE_HELP: Record<string, string> = {
  member: "Uses the databases as far as their access goes: reads them, or also changes documents and makes branches and backups. Cannot delete databases or change the organization.",
  admin: "Reads and changes every database. Also deletes databases and brings them back, invites and removes people, and changes the organization's settings.",
  owner: "Also makes and removes owners. An organization always has at least one.",
};

// What members may do with a database, as the choices are worded.
export const ACCESS: Record<Access, string> = { write: "Read and write", read: "Read only", none: "No access" };

export const mayWrite = (d: Database) => d.access !== "read";

const RANK = ["member", "admin", "owner"];

// The roles someone may give.
export const rolesFor = (mine: string) => (mine === "owner" ? RANK : mine === "admin" ? RANK.slice(0, 2) : []);
export const aRole = (role: string) => (role === "member" ? "a " : "an ") + role;

# ADR-0038: Replicated databases: surviving a host and moving between hosts

- Status: accepted
- Date: 2026-12-12

## Context

A database lives on one agent's disk. Losing that host loses it, except for backups someone took and `--backup-url` copied ([ADR-0032](0032-backup-copies.md)), and even those restore only through the agent that made them, into a new database. There is no way to move a database, and nothing lists the agents.

The agent can already fetch a backup it does not hold from the copy, and keeps copying a backup's write-ahead log. A continuously kept copy is therefore most of what both surviving a host and moving need.

## Decisions

**1. Each database has a storage setting: `local` (default, today) or `replicated`.** `replicated` needs `--backup-url`. It can be changed at any time.

**2. A replica is a base backup plus the log, kept by the service.** The agent takes the base when replication is turned on, copies the log every few seconds to a minute, and takes a new base when the log has grown large. It is not one of the user's backups: it is not listed and does not count against the plan's limit.

**3. The host's disk stays what is read and written.** The object store is where a database can be rebuilt from, not where queries go. So `replicated` costs no query latency. Freeing the disk of idle databases is a later step, because it makes cold starts grow with size.

**4. Taking over is an operator's decision.** `marquire operator takeover <database> [--agent <id>]`, and later a button. The same database, with its id, name and tokens, is rebuilt from its replica on another agent. Nothing fails over on its own: a host that is only unreachable may still be serving and writing.

**5. An old host cannot come back and do harm.** Each takeover or move raises the database's epoch. The replica is written under the epoch, so late uploads from the old host are never read. An agent that finds it no longer holds a database stops its `mq-db` and sets the data aside instead of deleting it.

**6. Moving is a takeover with the source alive**: stop, copy the last of the log, rebuild on the target, then remove the source's data. The database is unavailable for that time, and nothing is lost.

**7. Operators see agents**: id, last contact, databases held, and free disk, which agents report.

## Takeover, as built

The command writes to the control plane's database, like other operator commands. It refuses while the source agent is still in touch (`--force` overrides), and chooses an agent as for a new database if none is named; there is always one named owner, never an open claim. An agent is told apart by the instance's epoch: it keeps the epoch beside its store, rebuilds when they differ, and never creates an empty store once the epoch is above 0. Reports carrying an older epoch are refused. A host that was taken over moves its data to `set-aside/` only when the control plane says another agent has the database, not merely because it is no longer listed. A backup made on a lost agent is served by the database's current one, from the copy.

## Move, as built

`marquire operator move <database>` asks the source agent to hand over. It copies once while still serving, so that a destination that does not work costs no downtime; then it stops `mq-db`, makes a fresh base and reports the hand-over, at which the control plane changes the owner under a new epoch in one step. A database that is not replicated can be moved too: the copy is made for the move and removed by the new host. Unlike decision 6, the source's data is not removed but set aside, as after a takeover, because nothing yet tells the source that the rebuild worked.

## Placement, as built

A new database is shown only to one agent: of those in touch with room, the one with the most free disk for each database it would then hold. Databases waiting together are placed one after another, so they spread. If it is still unclaimed after 30 seconds, every agent is shown it, as before: an agent may know of a limit the control plane does not. Move and takeover without a named agent choose the same way. The choice does not know which `mq-db` versions an agent has.

## What is lost

A takeover after a sudden failure loses the writes since the last copy. The console shows when a database was last copied. A database left `local` is as exposed as today.

## Order of work

1. The list of agents (API and admin page).
2. The `replicated` setting and the replica.
3. Takeover.
4. Move.
5. Placement by free disk and count, in place of first come.

## Not decided here

Removing local data of idle databases; automatic failover; more than one gateway.

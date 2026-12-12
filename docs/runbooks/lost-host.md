# A database host is lost

Replicated databases ([ADR-0038](../adr/0038-replicated-databases.md)) can be rebuilt on another agent. Others can only be restored from backups that reached `--backup-url`.

1. **Make sure the host is really gone.** A host that is only unreachable may still be serving and writing; what it writes after the takeover is not carried over.
2. Check that another agent is in touch and has room (admin page, "Database hosts"). It needs the same `--backup-url` and the database's `mq-db` version.
3. On the control plane's server, for each database (the admin API and the console show ids):

   ```sh
   marquire operator takeover <database-id> [-agent <id>]
   ```

   Pass the same `-data` or `-db` as `serve` uses. The command prints the time of the copy it rebuilds from: writes after it are lost. `-force` takes over from an agent that is still in touch.
4. The database keeps its id, name and tokens. The first request waits for the rebuild.
5. If the old host comes back, its agent stops the database and moves its data to `set-aside/<database-id>.<time>/` in its data directory. Nothing is deleted; remove it when you are sure nothing in it is needed.

## The server is made anew under the same agent name

Nothing to run: restore the control plane's database, give the agent the same `--backup-url`, and it rebuilds each replicated database it holds, because it has no store for one that has a copy. This includes the single-server setup. Databases that are not replicated start **empty**; restore them from backups.

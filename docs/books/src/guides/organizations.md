# Organizations and Members

An organization has its own databases, members and [limits](../reference/limits.md). You get one when you sign up. Make another for each team in the console, under **Settings → Organization → Your organizations**, or with `marquire org create <name>`.

## Roles

| | member | admin | owner |
| --- | --- | --- | --- |
| Query, and change documents | yes | yes | yes |
| Create databases and branches, take and restore backups | yes | yes | yes |
| Delete databases and bring them back, rotate keys | | yes | yes |
| Invite and remove people, and change the settings | | yes | yes |
| Make and remove owners | | | yes |

Roles are for the whole organization: every member reaches every database in it. To keep people apart, use separate organizations. To narrow what a program reaches, limit its [token](tokens.md).

## Invite people

```sh
marquire invite create teammate@example.com -role member
marquire invite ls
```

The mail has a link that opens the invitation in the console, if the service knows its [public address](../reference/configuration.md) (`MARQUIRE_PUBLIC_URL`), and a token for `marquire invite accept`. It is open for 7 days, and only for the address it was sent to. Someone without an account signs up first and confirms that address. Inviting an address again replaces the invitation before.

## Change a role, remove someone, or leave

```sh
marquire member ls
marquire member role teammate@example.com admin
marquire member rm teammate@example.com
```

A change works from the next request on. After a promotion the member signs in again to use the new role, because a session or token never gains what it was not made with. Removing someone stops their sessions and tokens for the organization; the databases, and the queries they shared, stay.

Anyone can leave, with **Leave** in the list of members. An organization keeps at least one owner, so the last one makes someone else an owner first.

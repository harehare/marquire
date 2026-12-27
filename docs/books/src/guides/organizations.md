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

A change works from the next request on. Nobody has to sign in again. API tokens are the exception after a promotion: a token never gains scopes it was not made with, so make a new one. Removing someone stops their sessions and tokens for the organization; the databases, and the queries they shared, stay.

Anyone can leave, with **Leave** in the list of members. Leaving or being removed ends your sessions, API tokens, allowed applications and CI trusts for that organization; rejoining does not bring them back. An organization keeps at least one owner, so the last one makes someone else an owner first. Someone who is in no organization any more gets a new one of their own at the next sign-in.

## Mail when access changes

Every owner is mailed when someone removes a member or changes a member's role, the single sign-on provider, whether single sign-on or multi-factor authentication is required, or the [allowed addresses](../reference/operating.md). The mail says who did it, when and from which address, and what it was before where that matters. The member it is about gets it too. Leaving by oneself mails nobody. It is sent for changes made with an API token as well, and cannot be turned off. Only confirmed email addresses are mailed.

## Rename or delete an organization

```sh
marquire org rename new-name
marquire org delete new-name      # the name, to confirm
```

In the console, both are under **Settings → Organization → General**. A new name changes no address or token, which use the organization's ID.

Only an owner who signed in can delete an organization, and only once it has no databases. Databases that are [kept after deletion](../reference/operating.md) count until they are purged. Its backups are removed, every member is told by mail, and it cannot be undone.

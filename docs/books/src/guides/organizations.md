# Organizations and Members

An organization has its own databases, members and [limits](../reference/limits.md). You get one when you sign up. Make another for each team in the console, under **Settings → Organization → Your organizations**, or with `marquire org create <name>`.

## Roles

| | member | admin | owner |
| --- | --- | --- | --- |
| Query, and change documents | [as given](#access-to-each-database) | yes | yes |
| Create databases | if the default is `write` | yes | yes |
| Make branches, take and restore backups | with `write` access | yes | yes |
| Delete databases and bring them back, rotate keys | | yes | yes |
| Invite and remove people, and change the settings | | yes | yes |
| Make and remove owners | | | yes |

Roles are for the whole organization. What a member may do with one database is set apart from them, below. To narrow what a program reaches, limit its [token](tokens.md).

## Access to each database

A member has one of three kinds of access to a database:

| Access | |
| --- | --- |
| `write` | Reads and changes it, makes branches and backups |
| `read` | Queries, searches and reads documents. Every change is refused with `403`, and SQL can only read |
| `none` | Does not see it: it is in no list or search, and answers `404` |

The organization has a default, which is `write` until you change it. A member can be given another access on a database, more or less than the default. So to let people into chosen databases only, make the default `none` and give them access where they need it:

```sh
marquire member access none                            # the default; without an argument it is shown
marquire db access docs teammate@example.com read      # on one database
marquire db access docs teammate@example.com default   # back to the default
marquire db access docs                                # who may do what
```

In the console, the default is under **Settings → Organization → Members**, and the access to one database is in its **Settings** tab. Owners and admins set both, and have `write` on every database themselves.

- **It holds from the next request**, for a member's API tokens, connected applications and CI workflows too. These can do no more than the member can.
- **Branches follow the database they were made from.** One that is made standalone, and a database restored from a backup, start with the access given on their source.
- **New databases have the default.** With a default of `read` or `none`, only owners and admins create databases.
- **Reviews**: only someone with `write` access can approve a branch, and an approval no longer counts once they lose it.
- The month's totals on the usage page are the whole organization's. The rows of databases a member has no access to are left out.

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

Every owner is mailed when someone removes a member or changes a member's role, the default access to databases, the single sign-on provider, whether single sign-on or multi-factor authentication is required, or the [allowed addresses](../reference/operating.md). The mail says who did it, when and from which address, and what it was before where that matters. The member it is about gets it too. Leaving by oneself mails nobody. It is sent for changes made with an API token as well, and cannot be turned off. Only confirmed email addresses are mailed. A change to one member's access to one database is not mailed: it is in the organization's activity (`database.access`).

## Rename or delete an organization

```sh
marquire org rename new-name
marquire org delete new-name      # the name, to confirm
```

In the console, both are under **Settings → Organization → General**. A new name changes no address or token, which use the organization's ID.

Only an owner who signed in can delete an organization, and only once it has no databases. Databases that are [kept after deletion](../reference/operating.md) count until they are purged. Its backups are removed, every member is told by mail, and it cannot be undone.

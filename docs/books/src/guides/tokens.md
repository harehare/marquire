# Tokens and Scopes

A token belongs to one user in one organization. It has scopes, an optional expiry and an optional list of databases.

| Scope | For |
| --- | --- |
| `db:read` | Reading and querying |
| `db:write` | Uploading and deleting documents |
| `db:admin` | Managing databases |
| `org:admin` | Managing the organization |

What a token can actually do is its scopes intersected with your role and your [access to the database](organizations.md#access-to-each-database), checked on every request.

```sh
marquire token create ci -scope db:read -db docs -days 30
```

A token limited to databases reaches them and their [branches](branches.md), answers `404` for any other database, and cannot be combined with `org:admin`. The secret is shown once; only a hash is stored.

## Making one in the console

The console asks for your password, or an authentication code if you have multi-factor authentication on, before it makes or rotates a token, unless you signed in or confirmed in the last 10 minutes. If you sign in with GitHub, Google or your organization's provider and have neither, log out and in again. The command line and the API do not ask.

## Expiry

A token made with `-days` (or "Expires" in the console) stops working on that date. Seven days before, its owner gets one mail, which cannot be turned off; a token made to last seven days or less gets none, and neither do sessions. A token cannot be extended. The token that signing up through the API, an SDK or `marquire signup` returns lasts 90 days.

## Replace a token

`marquire token rotate <id>` (`POST /v1/tokens/{id}/rotate`) makes a new token with the same name, scopes, databases and addresses, which lasts as long as the old one was made to. The old one stops working at once. To change over without a gap, make a second token, switch what uses the first, and then revoke it.

## Tokens of other members

An owner or admin sees every member's API tokens (never their secrets), with `marquire token ls -all`, and can revoke one that leaked or is no longer needed, with `marquire token rm -member <id>`. Only an owner can revoke an owner's.

## Limit a token to addresses

A token that CI or a server holds can be limited to the addresses it runs from. A request with it from any other address gets `403` (`ip-not-allowed`), on the API, the query path and MCP, even if the secret leaks.

```sh
marquire token create ci -scope db:write -db docs -from 203.0.113.0/24,198.51.100.9
marquire token ls                  # the FROM column says where each may be used
```

- Addresses and CIDR ranges, at most 20. The organization's own [allowlist](api.md) still applies: a request must pass both.
- The address of the person who makes the token does not have to be on the list; it is the token's users who are limited.
- It is for API tokens. Sign-ins (sessions) are not limited this way, and a token cannot be changed afterwards: make a new one and revoke the old.
- The API takes `allowed_cidrs` in the body of `POST /v1/tokens`; the SDKs take it as `allowedCidrs` (TypeScript) and `TokenOptions.AllowedCIDRs` (Go). The console has an "Where it may be used from" field.

## What only a person can do

Approving a [review](branches.md#review-before-merging), allowing or removing an application (OAuth, such as an MCP client) and deleting the account need someone who **signed in**: with a password, GitHub, Google or your identity provider. An API token cannot, nor can a session made with one, so a leaked token does not reach them. The token `signup` returns is an API token; the console signs you in after signing up, and on the command line `marquire login` does.

## GitHub Actions without a stored secret

A workflow can sign in with the identity GitHub vouches for, instead of a token kept in the repository's secrets. A member of the organization makes a **CI trust**: which repository, which databases, which scopes.

```sh
marquire ci add acme/handbook -db myproject                     # prints the trust's ID
marquire ci add acme/handbook -db myproject -ref refs/heads/main -scope db:read,db:write
marquire ci ls
marquire ci rm <id>                                             # also revokes what was issued under it
```

In the workflow, give the job `id-token: write` and name the trust. The `marquire` commands then sign in by themselves:

```yaml
permissions:
  contents: read
  id-token: write
env:
  MARQUIRE_URL: https://marquire.example.com
  MARQUIRE_CI_TRUST: <id>
steps:
  - run: marquire upload -prune myproject ./docs
```

- The token lasts an hour, acts as the member who made the trust, and can do no more than they can. It is limited to the trust's databases and their branches, so it cannot make other tokens or trusts.
- **Any workflow of the repository** that has `id-token: write` can use a trust with no condition, much as any can read a repository secret. `-ref` accepts one ref only (pull requests have `refs/pull/N/merge`, so `refs/heads/main` shuts them out), and `-environment` accepts jobs of one GitHub environment, which can require a reviewer. Avoid `pull_request_target` workflows that run a fork's code.
- The repository's ID is remembered at first use: a repository that later takes the same name is refused.
- A trust ends with `marquire ci rm`, when its maker changes or resets their password, and stops working when they leave the organization. An organization can have 20.
- The service needs its public address (`MARQUIRE_PUBLIC_URL`), which has to be the `MARQUIRE_URL` the workflow uses, and it has to reach `token.actions.githubusercontent.com` to read GitHub's signing keys. GitHub Enterprise Server is not supported.
- An organization with an [IP allowlist](api.md) refuses GitHub's runners as it refuses any other address.
- From other code, `POST /v1/auth/github-actions` with `{"trust_id", "id_token"}` returns the token; the ID token's audience is the service's public address.

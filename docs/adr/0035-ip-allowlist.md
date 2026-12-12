# ADR-0035: IP allowlists

- Status: accepted
- Date: 2026-12-12

## Context

Organizations want their data reachable only from their own networks: an office, a VPN, a CI server. The API, the gateway and `/mcp` all resolve a token in one place (`authenticate`), so one check there covers them.

## Decisions

**1. Per organization first.** An owner or admin sets a list of CIDR ranges (IPv4 and IPv6, at most 50). Empty, the default, means anywhere. A request with a token of that organization, of any kind, from another address answers `403`, and says which address the service saw.

**2. The address is the one rate limits already use:** the peer, or `X-Forwarded-For` when the peer is in `--trusted-proxies`. Behind a proxy that is not listed there, every request appears to come from the proxy, so the settings page shows the address the service sees for the person editing.

**3. Nobody locks themselves out.** A list that does not contain the address of the request that saves it is refused. The operator can clear a list from the command line, for when an organization's addresses change.

**4. Signing in still works.** The list guards an organization's data, not the account: a person can sign in from anywhere and is refused when they act in that organization. A session (not a token) refused this way may still read `GET /me` and `GET /orgs`, move to another organization and sign out, so the console is not stuck.

**5. Changes are audited**, and the list takes effect on the next request. The gateway's memory of authenticated callers during a store outage must apply it too.

**6. Not covered:** the agent API (mutual TLS and its own token), `/healthz`, `/metrics`, the status page, and OAuth's own endpoints. The token exchange is not limited, so an application on a server (such as claude.ai) can finish connecting and is then refused at `/mcp` unless its addresses are allowed.

## Later, if asked for

A list per API token (for a CI server). A list for the whole service belongs in the proxy in front.

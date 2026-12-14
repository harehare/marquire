# Marquire

Marquire is serverless [mq-db](https://github.com/harehare/mq-db), managed. Sign up, create a token, create a database, upload Markdown and query it with SQL.

The name comes from *quire*, a bundle of sheets: it keeps your bundles of Markdown for you.

> **Under active development.** The API may change. The control plane, agent, gateway and web console work today.

## What it is for

A [knowledge base for each project](guides/knowledge-base.md), shared by a team:

- **AI assistants** search and read it over MCP.
- **People** search it in the web console or from a terminal.
- **CI and scripts** publish to it and query it through the API, for example to fail a build when a runbook lacks a rollback.

## What it does

- **Databases as a service.** Create, list and delete through an asynchronous, idempotent API (`202` plus an operation you can poll).
- **Scale to zero.** An idle database stops and wakes on the next query.
- **Accounts and organizations.** Email verification, invitations, roles, TOTP multi-factor authentication, sign-in with GitHub or Google.
- **Scoped API tokens**, optionally limited to chosen databases.
- **Web console, command line, TypeScript and Go clients, and an MCP server.**

Start with [Quick Start](start/quick-start.md). For the SQL you can write, see the [mq-db documentation](https://github.com/harehare/mq-db).

# A Project Knowledge Base

Keep one database per project. Your team searches it, their AI assistants read it over MCP, and CI keeps it up to date and checks it.

| Who | How | Token scopes |
| --- | --- | --- |
| People | The console's **Search** tab, or `marquire search` | None: they sign in |
| AI assistants | The [MCP server](mcp.md) | `db:read` |
| CI that checks or reads the docs | [Command line or API](api.md) | `db:read` |
| CI that publishes the docs | `marquire upload` | `db:read,db:write` |

## Set up

Put the team in one organization and create a database for each project. An owner or admin creates databases and invites members.

```sh
marquire db create myproject
marquire invite create teammate@example.com -role member
marquire upload myproject ./docs
```

Every member of the organization can read and write every database in it. To narrow what an assistant or a CI job can reach, limit its [token](tokens.md) to one database. To keep people apart, use separate organizations.

The free plan allows 3 databases and 3 members: see [plan limits](../reference/limits.md).

Keep the Markdown files in git. The database is for searching and querying them: it does not keep the source, and inline markup such as links is lost when a document is read back.

## Your team's assistants

Commit a `.mcp.json` to the project's repository:

```json
{
  "mcpServers": {
    "marquire": {
      "type": "http",
      "url": "https://marquire.example.com/mcp?db=myproject",
      "headers": { "Authorization": "Bearer ${MARQUIRE_MCP_TOKEN}" }
    }
  }
}
```

Each person creates their own token and sets it in their environment:

```sh
marquire token create -name mcp -scope db:read -db myproject -days 90
```

## Search

In the console, open the database and use the **Search** tab. From a terminal:

```sh
marquire search myproject rollback
```

Search is by words. There is no semantic (vector) search.

## Keep it up to date from CI

This GitHub Actions workflow publishes `docs/` on every push to `main`, then fails if a runbook has no `Rollback` heading.

`upload` creates and replaces documents but never deletes them, so the workflow removes deleted and renamed files itself.

```yaml
name: docs
on:
  push:
    branches: [main]
    paths: ["docs/**"]

jobs:
  publish:
    runs-on: ubuntu-latest
    env:
      MARQUIRE_URL: https://marquire.example.com
      MARQUIRE_TOKEN: ${{ secrets.MARQUIRE_TOKEN }}
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      - uses: actions/setup-go@v5
        with:
          go-version: stable
      - uses: actions/setup-node@v4
        with:
          node-version: 24
      - name: Install marquire
        run: |
          git clone --depth 1 https://github.com/harehare/marquire.git "$RUNNER_TEMP/marquire"
          make -C "$RUNNER_TEMP/marquire" build
          echo "$RUNNER_TEMP/marquire/bin" >> "$GITHUB_PATH"
      - name: Remove deleted documents
        run: |
          git -c core.quotepath=false diff --name-only --no-renames --diff-filter=D --relative=docs \
            ${{ github.event.before }} ${{ github.sha }} -- '*.md' '*.markdown' |
            while IFS= read -r path; do marquire rm-doc myproject "$path"; done
      - run: marquire upload myproject ./docs
      - name: Every runbook has a rollback
        run: |
          missing=$(marquire query myproject "SELECT path FROM documents
            WHERE path LIKE 'runbooks/%' AND id NOT IN (
              SELECT document_id FROM blocks
              WHERE block_type = 'heading' AND content = 'Rollback')")
          echo "$missing"
          echo "$missing" | jq -e 'length == 0'
```

A token belongs to the person who created it, and stops working when they leave the organization. Create the CI token like this and store it as a repository secret:

```sh
marquire token create -name ci -scope db:read,db:write -db myproject -days 90
```

Uploads and queries count against the monthly [limit](../reference/limits.md).

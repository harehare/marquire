# A Project Knowledge Base

Keep one database per project. Your team searches it, their AI assistants read it over MCP, and CI keeps it up to date and checks it.

| Who | How | Token scopes |
| --- | --- | --- |
| People | The console's **Search** tab, or `marquire search` | None: they sign in |
| AI assistants | The [MCP server](mcp.md) | `db:read` |
| CI that checks or reads the docs | [Command line or API](api.md) | `db:read` |
| CI that publishes the docs | `marquire upload` | `db:read,db:write` |

## Set up

Put the team in one organization and create a database for each project. An owner or admin invites the members: see [organizations and members](organizations.md).

```sh
marquire db create myproject
marquire invite create teammate@example.com -role member
marquire upload myproject ./docs
```

Every member of the organization can read and write every database in it, unless you [set their access](organizations.md#access-to-each-database): for all of them, or for one person on one database. To narrow what an assistant or a CI job can reach, limit its [token](tokens.md) to one database.

The free plan allows 3 databases and 3 members: see [plan limits](../reference/limits.md).

Keep the Markdown files in git. The database is for searching and querying them: it does not keep the source, so a document read back may be spelled differently. An mq-db of 0.5.1 or older also loses links and emphasis.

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
marquire token create mcp -scope db:read -db myproject -days 90
```

## Search

In the console, open the database and use the **Search** tab. From a terminal:

```sh
marquire search myproject rollback
```

Japanese and Chinese are indexed in pairs of characters, so words apart in a sentence are found. A database made by an earlier Marquire does not do this, and keeps its index as it was made: create a new database and upload the files to it.

Search is by words unless you turn on search by meaning, which finds "sign in fails" for "cannot log in":

```sh
marquire db semantic-search myproject on     # needs db:admin
```

- It needs an embeddings API, which the operator of the service sets ([configuration](../reference/configuration.md#search-by-meaning)). **The text of your documents and searches is sent there.**
- Matches by word and by meaning are merged into one ranking. If the API does not answer, search goes by word.
- Vectors are made in the background after a change. They are kept in the database, in the table `marquire_embeddings`, and take storage: about 7 KB for each block at 768 dimensions.
- Turning it off stops the sending and keeps the vectors. To free the space, run `DROP TABLE marquire_embeddings` and then `marquire db compact`.
- A branch or a restore starts with it off.
- In the [search log](insights.md#what-people-search-for), "found nothing" still means that no word matched.

## Keep it up to date from CI

This GitHub Actions workflow publishes `docs/` on every push to `main`, then fails if a runbook has no `Rollback` heading.

`upload -prune` makes the database mirror the folder: after uploading, it deletes the documents that the folder no longer holds, so deleted and renamed files go too. Nothing is deleted if any file failed to upload. With `-prefix kb/` it looks only under `kb/`. See what would go with `marquire upload -prune -n myproject ./docs`.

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
      - run: marquire upload -prune myproject ./docs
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
marquire token create ci -scope db:read,db:write -db myproject -days 90
```

Uploads and queries count against the monthly [limit](../reference/limits.md).

## Earlier versions

A database can keep what its documents were before, so that one that was overwritten or deleted can be put back by itself:

```sh
marquire db document-history myproject on             # needs db:admin
marquire history myproject guides/start.md            # the versions, newest first
marquire history myproject guides/start.md -diff <version>
marquire restore-doc myproject guides/start.md -version <version>
marquire history myproject -deleted                   # what was deleted
marquire restore-doc myproject guides/old.md
```

The clients have it as `documentVersions`, `readDocumentVersion`, `deletedDocuments` and `restoreDocument` (`document_versions` and so on in Python), and [MCP](mcp.md#tools) as `document_history` and `restore_document`. In the console it is **History** on an open document, and **Deleted documents** below the list. It is off unless you turn it on.

- **What is kept:** the newest 20 versions of a document, each for 30 days after it was replaced. Sending a document again without a change makes no version, so a CI job that uploads everything does not push the others out.
- **A version is the Markdown as it was sent**, links and emphasis included. The exception is a document from before you turned this on: at its first change it is kept as rebuilt from its blocks, without them.
- **Restoring is a write.** It makes a version of its own, so it can be undone, and a protected database refuses it.
- **It costs storage and time.** Versions are kept in the database, in the table `marquire_history`, and count towards your plan. Every write takes about twice as long.
- **Merging is affected.** What a merge changes is not recorded. And a merge into a database with a table of its own, which this is, [cannot be undone](branches.md) if the database was unchanged since the branch was made. If you work through branches, leave this off: the branch and its merge already are the way back.
- **Whoever can read the database can read the versions**, deleted documents included. To remove text that should never have been there, change the document and run `marquire history <db> <path> -clear`. Backups made before still have it, and the file may until `marquire db compact`.
- Versions are not proof of who changed what: whoever may write to the database with SQL can change the table.

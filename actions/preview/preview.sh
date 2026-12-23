#!/usr/bin/env bash
# Keeps one branch per pull request holding the pull request's documents, and reports what differs.
# Reads MARQUIRE_URL, MARQUIRE_TOKEN (or MARQUIRE_CI_TRUST), DATABASE, DIRECTORY, PR_NUMBER, PR_ACTION, TTL and, to
# comment on the pull request, GH_TOKEN and GITHUB_REPOSITORY.
set -euo pipefail

: "${DATABASE:?}" "${DIRECTORY:?}" "${PR_NUMBER:?}"

# Workflows of a fork are given neither secrets nor identity tokens: there is nothing to do, and that
# is not a failure.
if [ -z "${MARQUIRE_TOKEN:-}" ]; then
  if [ -z "${MARQUIRE_CI_TRUST:-}" ] || [ -z "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]; then
    echo "::notice::no token or trust the runner can use (a pull request from a fork? a job without id-token: write?): no preview"
    exit 0
  fi
  MARQUIRE_TOKEN=$(marquire ci token)
  echo "::add-mask::$MARQUIRE_TOKEN"
  export MARQUIRE_TOKEN
fi

# A variable of its own for each value: none of them is ever read as part of a command.
name="${DATABASE}-pr-${PR_NUMBER}"
databases=$(marquire db ls --json)
source_id=$(jq -r --arg n "$DATABASE" 'map(select(.name == $n or .id == $n)) | .[0].id // ""' <<<"$databases")
if [ -z "$source_id" ]; then
  echo "::error::no database $DATABASE that this token reaches"
  exit 1
fi
branch_of=$(jq -r --arg n "$name" 'map(select(.name == $n)) | .[0] | if . == null then "" else .branch.database_id // "none" end' <<<"$databases")
if [ -n "$branch_of" ] && [ "$branch_of" != "$source_id" ]; then
  echo "::error::$name exists and is not a branch of $DATABASE: not touching it"
  exit 1
fi

if [ "${PR_ACTION:-}" = closed ]; then
  # Deleting needs db:admin. Without it the branch goes when its time is up.
  if [ -n "$branch_of" ]; then
    marquire db rm "$name" || echo "::notice::$name was not deleted; it expires by itself"
  fi
  exit 0
fi

if [ -z "$branch_of" ]; then
  marquire db branch "$source_id" "$name" -ttl "${TTL:-168h}"
fi
marquire upload -prune "$name" "$DIRECTORY"
diff=$(marquire db diff "$source_id" "$name")
printf '%s\n' "$diff"

[ -n "${GH_TOKEN:-}" ] || exit 0
# Paths come from the pull request: they are shown as text, in a fence that none of them can close.
marker='<!-- marquire-preview -->'
body=$(printf '%s\nDocuments of this pull request against `%s`, in branch `%s`:\n\n~~~~~~~~text\n%s\n~~~~~~~~\n' "$marker" "$DATABASE" "$name" "$(head -c 60000 <<<"$diff")")
comment=$(gh api --paginate "repos/$GITHUB_REPOSITORY/issues/$PR_NUMBER/comments" \
  --jq ".[] | select(.user.login == \"github-actions[bot]\" and (.body | startswith(\"$marker\"))) | .id" | head -n 1)
if [ -n "$comment" ]; then
  gh api -X PATCH "repos/$GITHUB_REPOSITORY/issues/comments/$comment" -f body="$body" >/dev/null
else
  gh api "repos/$GITHUB_REPOSITORY/issues/$PR_NUMBER/comments" -f body="$body" >/dev/null
fi

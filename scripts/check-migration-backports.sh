#!/usr/bin/env bash
# Reject a new migration on a release/ branch unless it is an approved backport.
#
# A backport is approved when .github/migration-backports on the release branch
# lists its path. Each listed migration must match the default branch's copy,
# and its track must have no missing versions.
#
# BASE_REF:       the PR's base branch, either a name or refs/heads/<name>.
# DEFAULT_BRANCH: the branch that migrations merge to first. Default: main.
#
# Does nothing when BASE_REF is not a release/ branch.
set -euo pipefail

BASE_REF="${BASE_REF#refs/heads/}"
DEFAULT_BRANCH="${DEFAULT_BRANCH:-main}"
ALLOWLIST=.github/migration-backports

if [[ "$BASE_REF" != release/* ]]; then
  echo "OK: $BASE_REF is not a release branch."
  exit 0
fi

BASE=$(git merge-base HEAD "origin/$BASE_REF")
ADDED=$(git -c core.quotePath=false diff --no-renames --name-only --diff-filter=A "$BASE" HEAD \
  -- 'go/core/pkg/migrations/**/*.sql')

if [[ -z "$ADDED" ]]; then
  echo "OK: no new migrations on $BASE_REF."
  exit 0
fi

LISTED=""
if [[ -f "$ALLOWLIST" ]]; then
  LISTED=$(sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' "$ALLOWLIST" | grep -v -e '^#' -e '^$' || true)
fi

UNLISTED="" DIFFERENT="" GAPS=""
while IFS= read -r file; do
  if ! grep -Fxq -- "$file" <<<"$LISTED"; then
    UNLISTED+="$file"$'\n'
  elif ! git diff --quiet "origin/$DEFAULT_BRANCH" HEAD -- "$file"; then
    DIFFERENT+="$file"$'\n'
  fi
done <<<"$ADDED"

# A skipped version is never applied to a database upgraded from this branch.
while IFS= read -r track; do
  want=1
  while IFS= read -r version; do
    if ((10#$version != want)); then
      GAPS+="$track: missing version $(printf '%06d' "$want")"$'\n'
      break
    fi
    want=$((want + 1))
  done < <(git -c core.quotePath=false ls-tree --name-only HEAD "$track/" |
    sed -n 's#^.*/\([0-9]\{6\}\)_[^/]*\.sql$#\1#p' | sort -u)
done < <(sed 's#/[^/]*$##' <<<"$ADDED" | sort -u)

if [[ -n "$UNLISTED" ]]; then
  echo "ERROR: These migrations are new on $BASE_REF:"
  printf '%s' "$UNLISTED"
  echo ""
  echo "Release branches take no new migrations. This is a deliberate maintainer decision:"
  echo "a migration on a release branch puts every upgrade from that branch at risk."
  echo "Fix the bug on the release branch without a schema change, and fix the schema on $DEFAULT_BRANCH."
  echo ""
  echo "To request an exception, list each migration's path in $ALLOWLIST on $BASE_REF."
  echo "The file's code owners decide whether to approve it."
fi
if [[ -n "$DIFFERENT" ]]; then
  echo "ERROR: These backported migrations are missing from $DEFAULT_BRANCH or differ from its copy:"
  printf '%s' "$DIFFERENT"
  echo "Copy each migration from $DEFAULT_BRANCH unchanged."
fi
if [[ -n "$GAPS" ]]; then
  echo "ERROR: Backport every migration up to the one you need:"
  printf '%s' "$GAPS"
fi
if [[ -n "$UNLISTED$DIFFERENT$GAPS" ]]; then
  exit 1
fi

echo "OK: every new migration on $BASE_REF is an approved backport."

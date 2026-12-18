#!/usr/bin/env bash
# Run check-migration-backports.sh against committed changes in a disposable repository.
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-migration-backports.sh"
ROOT="$(mktemp -d)"
trap 'rm -rf "$ROOT"' EXIT

mkdir "$ROOT/repo"
cd "$ROOT/repo"
git init -q -b main
git config user.name 'Migration Backport Fixture'
git config user.email fixture@example.invalid
git config commit.gpgsign false
git config core.hooksPath /dev/null

TRACK=go/core/pkg/migrations/core
mkdir -p "$TRACK"
printf '%s\n' '-- first' > "$TRACK/000001_initial.sql"

commit() {
  git add -A
  git commit -qm "$1"
}

commit baseline
BASE="$(git rev-parse HEAD)"
RELEASE=release/v1.0.x
git update-ref "refs/remotes/origin/$RELEASE" "$BASE"

# main gains 000002 and 000003 after the release branch is cut.
printf '%s\n' '-- second' > "$TRACK/000002_second.sql"
printf '%s\n' '-- third' > "$TRACK/000003_third.sql"
commit 'add migrations on main'
MAIN="$(git rev-parse HEAD)"
git update-ref refs/remotes/origin/main "$MAIN"

# check <what> <expected exit> [text the check must print] [base branch]
check() {
  local what="$1" want="$2" text="${3:-}" base="${4:-$RELEASE}" status=0
  BASE_REF="$base" bash "$SCRIPT" > "$ROOT/check.log" 2>&1 || status=$?
  if [[ "$status" != "$want" ]] ||
    { [[ -n "$text" ]] && ! grep -Fq -- "$text" "$ROOT/check.log"; }; then
    printf 'FAIL: %s (exit %s, expected %s)\n' "$what" "$status" "$want"
    cat "$ROOT/check.log"
    exit 1
  fi
  printf 'PASS: %s\n' "$what"
}

# backport <file>...: start a release-branch PR that copies files from main.
backport() {
  git checkout -q --detach "$BASE"
  git clean -fdq
  local file
  for file in "$@"; do
    git show "$MAIN:$file" > "$file"
  done
}

allow() {
  mkdir -p .github
  {
    printf '%s\n' '# Migrations approved for this release branch.'
    printf '%s\n' "$@"
  } > .github/migration-backports
}

git checkout -q --detach "$MAIN"
check 'new migration on main needs no allowlist' 0 '' main

git checkout -q --detach "$BASE"
check 'release branch without new migrations passes' 0

backport "$TRACK/000002_second.sql"
commit 'unlisted backport'
check 'unlisted backport fails' 1 'deliberate maintainer decision'
check 'unlisted backport fails in a merge group' 1 'deliberate maintainer decision' "refs/heads/$RELEASE"

backport "$TRACK/000002_second.sql"
allow "  $TRACK/000002_second.sql"
commit 'listed backport'
check 'listed backport matching main passes' 0
check 'listed backport passes in a merge group' 0 '' "refs/heads/$RELEASE"

backport "$TRACK/000002_second.sql" "$TRACK/000003_third.sql"
allow "$TRACK/000002_second.sql" "$TRACK/000003_third.sql"
commit 'listed backport of consecutive migrations'
check 'listed backport of consecutive migrations passes' 0

backport "$TRACK/000002_second.sql"
printf '%s\n' '-- release-only change' >> "$TRACK/000002_second.sql"
allow "$TRACK/000002_second.sql"
commit 'listed backport that differs'
check 'backport that differs from main fails' 1 'differ from its copy'

backport
printf '%s\n' '-- not on main' > "$TRACK/000002_release_only.sql"
allow "$TRACK/000002_release_only.sql"
commit 'listed migration that main lacks'
check 'listed migration missing from main fails' 1 "$TRACK/000002_release_only.sql"

backport "$TRACK/000003_third.sql"
allow "$TRACK/000003_third.sql"
commit 'listed backport that skips a migration'
check 'backport that skips a migration fails' 1 "$TRACK: missing version 000002"

# Given a repository whose default branch is not main, the check compares against that branch.
git update-ref refs/remotes/origin/develop "$BASE"
backport "$TRACK/000002_second.sql"
allow "$TRACK/000002_second.sql"
commit 'listed backport'
DEFAULT_BRANCH=develop check 'backport compares against DEFAULT_BRANCH' 1 'missing from develop'

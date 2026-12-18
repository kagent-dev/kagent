#!/usr/bin/env bash
# Fail on vulnerabilities that govulncheck reports as called, unless the allowlist
# exempts that exact advisory, module and version.
#
# Usage: check-govulncheck.sh <govulncheck -format json output> <allowlist>
#
# Each allowlist line is "<advisory> <module> <version> <reason>". The reason is
# required. Lines starting with # and blank lines are ignored. An entry stops
# applying when the module version changes, so every dependency bump that keeps
# an advisory gets reviewed again.
#
# Like govulncheck's default text mode, only findings whose trace reaches a
# vulnerable function count; advisories in modules or packages the code never
# calls are not reported.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <govulncheck-json> <allowlist>" >&2
  exit 2
fi
RESULTS="$1"
ALLOWLIST="$2"

# One "<advisory> <module> <version>" line per called finding.
CALLED=$(jq -r '
  select(.finding != null and .finding.trace[0].function != null)
  | .finding
  | "\(.osv) \(.trace[0].module) \(.trace[0].version)"
' "$RESULTS" | sort -u)

ALLOWED=""
LINE_NO=0
while IFS= read -r line || [ -n "$line" ]; do
  LINE_NO=$((LINE_NO + 1))
  case "$line" in '' | '#'*) continue ;; esac
  read -r id module version reason <<<"$line"
  if [ -z "${reason:-}" ]; then
    echo "ERROR: $ALLOWLIST:$LINE_NO needs '<advisory> <module> <version> <reason>'." >&2
    exit 1
  fi
  ALLOWED+="$id $module $version"$'\n'
done <"$ALLOWLIST"
ALLOWED=$(printf '%s' "$ALLOWED" | sort -u)

UNEXPECTED=$(comm -23 <(printf '%s\n' "$CALLED" | sed '/^$/d') <(printf '%s\n' "$ALLOWED" | sed '/^$/d'))
STALE=$(comm -13 <(printf '%s\n' "$CALLED" | sed '/^$/d') <(printf '%s\n' "$ALLOWED" | sed '/^$/d'))

if [ -n "$STALE" ]; then
  echo "Allowlist entries that no longer match a finding (remove them):"
  while IFS= read -r entry; do echo "  $entry"; done <<<"$STALE"
  echo ""
fi

if [ -n "$UNEXPECTED" ]; then
  echo "ERROR: govulncheck reports vulnerabilities that the code calls:"
  while read -r id module version; do
    fixed=$(jq -r --arg id "$id" --arg module "$module" '
      select(.finding != null and .finding.osv == $id and .finding.trace[0].module == $module)
      | .finding.fixed_version // "no fix"' "$RESULTS" | head -n1)
    summary=$(jq -r --arg id "$id" 'select(.osv != null and .osv.id == $id) | .osv.summary' "$RESULTS" | head -n1)
    echo "  $id $module@$version (fixed: $fixed) $summary"
  done <<<"$UNEXPECTED"
  echo ""
  echo "Upgrade the module, or add a reviewed entry to $ALLOWLIST explaining why the code is not affected."
  exit 1
fi

COUNT=$(printf '%s\n' "$CALLED" | sed '/^$/d' | wc -l | tr -d ' ')
echo "OK: no unexpected vulnerabilities ($COUNT allowlisted)."

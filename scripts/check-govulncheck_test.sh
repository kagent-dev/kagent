#!/usr/bin/env bash
# Run check-govulncheck.sh against fixed govulncheck JSON output and allowlists.
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-govulncheck.sh"
ROOT="$(mktemp -d)"
trap 'rm -rf "$ROOT"' EXIT

# finding <advisory> <module> <version> <package> <function>: one govulncheck finding.
# An empty function means the package is imported but no vulnerable symbol is called;
# an empty package means the module is only required.
finding() {
  jq -cn --arg id "$1" --arg module "$2" --arg version "$3" --arg package "$4" --arg function "$5" '
    {finding: {osv: $id, fixed_version: "v9.9.9", trace: [
      {module: $module, version: $version}
      + (if $package == "" then {} else {package: $package} end)
      + (if $function == "" then {} else {function: $function} end)
    ]}}'
}

osv() {
  jq -cn --arg id "$1" '{osv: {id: $id, summary: "Fixture advisory"}}'
}

RESULTS="$ROOT/results.json"
{
  osv GO-0000-0001
  osv GO-0000-0002
  osv GO-0000-0003
  finding GO-0000-0001 example.com/called v1.0.0 example.com/called/pkg Parse
  finding GO-0000-0001 example.com/called v1.0.0 example.com/called/pkg Format
  finding GO-0000-0002 example.com/imported v1.0.0 example.com/imported/pkg ''
  finding GO-0000-0003 example.com/required v1.0.0 '' ''
} >"$RESULTS"

FAILED=0

indent() {
  while IFS= read -r line; do echo "  $line"; done <<<"$1"
}

# check <what> <allowlist contents> <expected exit> [text the output must contain]
check() {
  local what="$1" allowlist="$2" want="$3" text="${4:-}" status=0 output
  printf '%s\n' "$allowlist" >"$ROOT/allow"
  output=$("$SCRIPT" "$RESULTS" "$ROOT/allow" 2>&1) || status=$?
  if [ "$status" -ne "$want" ]; then
    echo "FAIL: $what: exit $status, want $want"
    indent "$output"
    FAILED=1
    return
  fi
  if [ -n "$text" ] && ! grep -qF -- "$text" <<<"$output"; then
    echo "FAIL: $what: output lacks '$text'"
    indent "$output"
    FAILED=1
    return
  fi
  echo "ok: $what"
}

check "an unlisted called vulnerability fails" \
  '' 1 'GO-0000-0001 example.com/called@v1.0.0 (fixed: v9.9.9) Fixture advisory'

check "an allowlisted called vulnerability passes" \
  'GO-0000-0001 example.com/called v1.0.0 Not reachable from our use.' 0 '1 allowlisted'

check "imported and required-only findings are ignored" \
  'GO-0000-0001 example.com/called v1.0.0 Not reachable from our use.' 0 'OK:'

check "comments and blank lines are ignored" \
  $'# reviewed findings\n\nGO-0000-0001 example.com/called v1.0.0 Not reachable from our use.' 0 'OK:'

check "an entry for another version does not apply" \
  'GO-0000-0001 example.com/called v0.9.0 Reviewed before the bump.' 1 'GO-0000-0001 example.com/called@v1.0.0'

check "an entry without a reason is rejected" \
  'GO-0000-0001 example.com/called v1.0.0' 1 'needs'

check "a stale entry is reported without failing" \
  $'GO-0000-0001 example.com/called v1.0.0 Not reachable from our use.\nGO-0000-0009 example.com/gone v1.0.0 Since removed.' \
  0 'GO-0000-0009 example.com/gone v1.0.0'

exit "$FAILED"

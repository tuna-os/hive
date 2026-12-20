#!/usr/bin/env bash
# Fixture test for ci-annotate-failing-tests.sh: extraction, dedupe, 20 cap,
# non-anchored lines, missing/empty log.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="${ROOT}/.github/scripts/ci-annotate-failing-tests.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
failures=0
check() { # desc want got
  if [ "$2" = "$3" ]; then echo "  ok: $1"; else echo "  FAIL: $1"; echo "    want: $2"; echo "    got:  $3"; failures=$((failures + 1)); fi
}

printf '%s\n' '=== RUN TestA' '--- FAIL: TestA (0.01s)' '    --- FAIL: TestA/sub (0.00s)' \
  '--- FAIL: TestA (0.01s)' 'some msg: --- FAIL: TestC' 'ok  pkg 1s' > "$TMP/a.log"
got="$(bash "$SCRIPT" "$TMP/a.log" "hub 1/4")"
want=$'::error title=failing test::hub 1/4 TestA\n::error title=failing test::hub 1/4 TestA/sub'
check "extracts, dedupes, ignores unanchored lines" "$want" "$got"

for i in $(seq 1 30); do echo "--- FAIL: TestN$i (0s)"; done > "$TMP/b.log"
check "caps at 20" "20" "$(bash "$SCRIPT" "$TMP/b.log" x | wc -l | tr -d ' ')"

: > "$TMP/empty.log"
check "empty log is silent" "" "$(bash "$SCRIPT" "$TMP/empty.log" x)"
bash "$SCRIPT" "$TMP/missing.log" x >/dev/null; check "missing log exits 0" "0" "$?"

[ "$failures" -eq 0 ] || exit 1
echo "all passed"

#!/usr/bin/env bash
# Emit one ::error annotation per failing test found in a gotestsum log so the
# check-run output names them (max 20). Never fails the step.
set -uo pipefail

log="${1:?test log path required}"
label="${2:?slice label required}"

[ -s "$log" ] || exit 0

grep -E -- '^[[:space:]]*--- FAIL: ' "$log" 2>/dev/null \
  | sed -E 's/^[[:space:]]*--- FAIL: ([^[:space:]]+).*/\1/' \
  | awk '!seen[$0]++' \
  | head -n 20 \
  | while IFS= read -r name; do
    [ -n "$name" ] || continue
    echo "::error title=failing test::${label} ${name}"
  done
exit 0

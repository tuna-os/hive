#!/usr/bin/env bash
# End-to-end smoke test: build the real hive binary and run it.
# Needs no live hive, token or network beyond the Go module cache.
# Usage: bash test/e2e/smoke.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

(cd "$root/src" && go build -o "$tmp/hive" ./cmd/hive)

out="$("$tmp/hive" --version)"
[ -n "$out" ] || { echo "FAIL: hive --version printed nothing" >&2; exit 1; }
echo "ok: hive --version -> $out"

out2="$("$tmp/hive" version)"
[ "$out" = "$out2" ] || { echo "FAIL: 'version' and '--version' differ" >&2; exit 1; }
echo "ok: 'hive version' matches '--version'"

#!/usr/bin/env bash
# Run the repository's offline test suites. See tests/README.md.
set -uo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
mode="${1:-all}"
rc=0

# Suites that need podman, a live backend, or the network.
skip_re='test_(backend_smoke|backend_smoke_attribution|hive_podman_.*|hive_standalone_runtime)\.sh$'

run_go() {
  echo "== go test ./... =="
  (cd "$root/src" && go test ./...) || rc=1
}

run_bin() {
  local f
  for f in "$root"/bin/test_*.sh; do
    if [[ "$f" =~ $skip_re ]]; then
      echo "-- skip (needs container/network): ${f##*/}"
      continue
    fi
    echo "== bash bin/${f##*/} =="
    bash "$f" || rc=1
  done
}

case "$mode" in
  all) run_go; run_bin ;;
  go)  run_go ;;
  bin) run_bin ;;
  *) echo "usage: $0 [all|go|bin]" >&2; exit 2 ;;
esac
exit "$rc"

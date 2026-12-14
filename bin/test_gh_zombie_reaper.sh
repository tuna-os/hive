#!/usr/bin/env bash
# Contract and regression tests for bin/gh-zombie-reaper.sh.
# Run: bash bin/test_gh_zombie_reaper.sh
#
# Hermetic: uses a stubbed `ps` on PATH, an exported `kill` shell function,
# and a temporary copy of the script with LOG rewritten to a temp directory.
# Never touches /var/log or signals a real process.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="${REPO_ROOT}/bin/gh-zombie-reaper.sh"

PASS=0
FAIL=0

pass() {
  echo "  PASS: $1"
  PASS=$((PASS + 1))
}

fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && echo "        $2"
  FAIL=$((FAIL + 1))
}

assert_eq() {
  if [ "$3" = "$2" ]; then
    pass "$1"
  else
    fail "$1" "expected '$2', got '$3'"
  fi
}

assert_contains() {
  case "$3" in
    *"$2"*) pass "$1" ;;
    *) fail "$1" "missing '$2' in: $3" ;;
  esac
}

assert_not_contains() {
  case "$3" in
    *"$2"*) fail "$1" "unexpected '$2' in: $3" ;;
    *) pass "$1" ;;
  esac
}

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

LOG_FILE="${WORK}/gh-zombie-reaper.log"
KILL_FILE="${WORK}/killed.txt"
KILL_FAIL_FILE="${WORK}/kill-fail-pids.txt"
PS_VANISHED_FILE="${WORK}/ps-vanished-pids.txt"
TABLE="${WORK}/ps-table.txt"
mkdir -p "${WORK}/bin" "${WORK}/stubs"

SCRIPT_COPY="${WORK}/bin/gh-zombie-reaper.sh"
sed -e "s|/var/log/gh-zombie-reaper.log|${LOG_FILE}|g" "$SCRIPT" >"$SCRIPT_COPY"
if grep -q '/var/log/gh-zombie-reaper.log' "$SCRIPT_COPY" \
   || ! grep -q "$LOG_FILE" "$SCRIPT_COPY"; then
  echo "harness-error: log path rewrite did not land"
  exit 1
fi

cat >"${WORK}/stubs/ps" <<STUB
#!/usr/bin/env bash
table="${TABLE}"
vanished="${PS_VANISHED_FILE}"
if [ "\$1" = "-eo" ]; then
  cat "\$table"
elif [ "\$1" = "-p" ]; then
  pid="\$2"
  if [ -f "\$vanished" ] && grep -qxF "\$pid" "\$vanished"; then
    exit 1
  fi
  line="\$(awk -v p="\$pid" '\$1 == p {print \$3 " --stub-args-" \$1; found=1} END {if (!found) exit 1}' "\$table")" || exit 1
  printf '%s\n' "\$line"
fi
STUB
chmod +x "${WORK}/stubs/ps"

kill() {
  local pid="$1"
  if [ -f "$KILL_FAIL_FILE" ] && grep -qxF "$pid" "$KILL_FAIL_FILE"; then
    return 1
  fi
  echo "$pid" >>"$KILL_FILE"
}
export -f kill
export KILL_FILE KILL_FAIL_FILE

run_reaper() {
  : >"$LOG_FILE"
  : >"$KILL_FILE"
  PATH="${WORK}/stubs:${PATH}" bash "$SCRIPT_COPY"
}

reset_faults() {
  : >"$PS_VANISHED_FILE"
  : >"$KILL_FAIL_FILE"
}

reset_faults

echo "== no gh processes: nothing killed, nothing logged =="
printf '%s\n' '100 5000 sshd' '101 9000 bash' >"$TABLE"
run_reaper
rc=$?
assert_eq "exit code is 0" "0" "$rc"
assert_eq "non-gh processes are not killed" "" "$(cat "$KILL_FILE")"
assert_eq "log remains empty" "" "$(cat "$LOG_FILE")"

echo "== threshold, exact comm match, and GH_ZOMBIE_MAX_AGE =="
printf '%s\n' '200 120 gh' '201 121 gh' '202 900 ghostty' '203 abc gh' >"$TABLE"
run_reaper
rc=$?
assert_eq "exit code is 0" "0" "$rc"
assert_eq "only age > 120 exact gh pid is killed" "201" "$(cat "$KILL_FILE")"
log="$(cat "$LOG_FILE")"
assert_contains "log records killed pid and age" "KILLED pid=201 age=121s" "$log"
assert_contains "log records command line" "cmd=gh --stub-args-201" "$log"
assert_contains "log records reaped count" "Reaped 1 zombie gh processes" "$log"
assert_not_contains "age 120 survives" "pid=200" "$log"
assert_not_contains "ghostty control survives" "pid=202" "$log"

printf '%s\n' '300 10 gh' >"$TABLE"
run_reaper
assert_eq "default threshold leaves age 10 alone" "" "$(cat "$KILL_FILE")"
: >"$LOG_FILE"
: >"$KILL_FILE"
PATH="${WORK}/stubs:${PATH}" GH_ZOMBIE_MAX_AGE=5 bash "$SCRIPT_COPY"
rc=$?
assert_eq "override threshold exits 0" "0" "$rc"
assert_eq "override threshold kills age 10" "300" "$(cat "$KILL_FILE")"

echo "== regression (#345): process exits before ps -p and kill =="
printf '%s\n' '700 500 gh' '701 500 gh' >"$TABLE"
printf '%s\n' '700' >"$PS_VANISHED_FILE"
printf '%s\n' '700' >"$KILL_FAIL_FILE"
run_reaper
rc=$?
assert_eq "sweep exits 0 when first pid vanishes before ps -p" "0" "$rc"
assert_eq "second pid 701 is still killed" "701" "$(cat "$KILL_FILE")"
log="$(cat "$LOG_FILE")"
assert_contains "pid 701 kill is logged" "KILLED pid=701 age=500s cmd=gh --stub-args-701" "$log"
assert_contains "reaped count reflects only successful kill" "Reaped 1 zombie gh processes" "$log"
assert_not_contains "vanished pid 700 is not logged as killed" "pid=700" "$log"
reset_faults

echo "== regression (#345): ps -p returns nothing even if kill succeeds =="
printf '%s\n' '710 500 gh' '711 500 gh' >"$TABLE"
printf '%s\n' '710' >"$PS_VANISHED_FILE"
run_reaper
rc=$?
assert_eq "sweep exits 0 when ps -p returns nothing" "0" "$rc"
assert_eq "both pids processed without abort" "710 711" "$(tr '\n' ' ' <"$KILL_FILE" | sed 's/ $//')"
log="$(cat "$LOG_FILE")"
assert_contains "pid 711 kill is logged" "KILLED pid=711 age=500s" "$log"
assert_contains "reaped count is 2 when both kills succeed" "Reaped 2 zombie gh processes" "$log"
reset_faults

echo "== regression (#345): process exits between ps -p and kill =="
printf '%s\n' '720 500 gh' '721 500 gh' >"$TABLE"
printf '%s\n' '720' >"$KILL_FAIL_FILE"
run_reaper
rc=$?
assert_eq "sweep exits 0 when kill fails on vanished pid" "0" "$rc"
assert_eq "only pid 721 is recorded as killed" "721" "$(cat "$KILL_FILE")"
log="$(cat "$LOG_FILE")"
assert_contains "pid 721 kill is logged" "KILLED pid=721 age=500s" "$log"
assert_contains "reaped count excludes failed kill" "Reaped 1 zombie gh processes" "$log"
assert_not_contains "failed kill pid 720 is not logged as killed" "pid=720" "$log"
reset_faults

echo
echo "Passed: $PASS  Failed: $FAIL"
[ "$FAIL" -eq 0 ]

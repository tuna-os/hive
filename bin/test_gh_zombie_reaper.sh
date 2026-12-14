#!/usr/bin/env bash
# Contract tests for bin/gh-zombie-reaper.sh.
# Run: bash bin/test_gh_zombie_reaper.sh
#
# The reaper runs from cron every two minutes and kills `gh` processes older
# than GH_ZOMBIE_MAX_AGE seconds. Killing the wrong process, or not killing a
# stuck one, both go unnoticed until the rate-limit retry storm it exists to
# prevent has already happened, and nothing tested it.
#
# The script hardcodes /var/log/gh-zombie-reaper.log, so the harness runs a
# COPY with that path rewritten to a temp dir and asserts the rewrite landed.
# `ps` is a stub on PATH that serves a canned process table, and `kill` is an
# exported shell function that records the pid instead of signalling it, so no
# real process is ever touched.
#
# Doctrine: every positive assertion sits next to a control that must NOT
# match, so a reaper that kills everything cannot pass.
# Hermetic: no network, no sleeps, never touches /var/log or a real process.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="${REPO_ROOT}/bin/gh-zombie-reaper.sh"

PASS=0
FAIL=0

pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && echo "        $2"
  FAIL=$((FAIL + 1))
}
assert_eq() {
  if [ "$3" = "$2" ]; then pass "$1"; else fail "$1" "expected '$2', got '$3'"; fi
}
assert_contains() {
  case "$3" in *"$2"*) pass "$1" ;; *) fail "$1" "missing '$2' in: $3" ;; esac
}
assert_not_contains() {
  case "$3" in *"$2"*) fail "$1" "unexpected '$2' in: $3" ;; *) pass "$1" ;; esac
}

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

LOG_FILE="${WORK}/gh-zombie-reaper.log"
KILL_FILE="${WORK}/killed.txt"
TABLE="${WORK}/ps-table.txt"
mkdir -p "${WORK}/bin" "${WORK}/stubs"

# ── The path-rewritten copy ──────────────────────────────────────────────────
SCRIPT_COPY="${WORK}/bin/gh-zombie-reaper.sh"
sed -e "s|/var/log/gh-zombie-reaper.log|${LOG_FILE}|g" "$SCRIPT" >"$SCRIPT_COPY"
if grep -q '/var/log/gh-zombie-reaper.log' "$SCRIPT_COPY" \
   || ! grep -q "$LOG_FILE" "$SCRIPT_COPY"; then
  echo "harness-error: log path rewrite did not land; the script's LOG path changed"
  exit 1
fi

# ── ps stub ──────────────────────────────────────────────────────────────────
# The table holds "pid etimes comm" rows. `ps -eo pid,etimes,comm` serves the
# whole table; `ps -p PID -o args=` serves "<comm> --stub-args-PID".
cat >"${WORK}/stubs/ps" <<STUB
#!/usr/bin/env bash
table="${TABLE}"
if [ "\$1" = "-eo" ]; then
  cat "\$table"
elif [ "\$1" = "-p" ]; then
  awk -v p="\$2" '\$1 == p {print \$3 " --stub-args-" \$1}' "\$table"
fi
STUB
chmod +x "${WORK}/stubs/ps"

# kill is a builtin, so a PATH stub would not intercept it; an exported
# function does, and bash imports it into the script's own shell.
kill() { echo "$1" >>"$KILL_FILE"; }
export -f kill
export KILL_FILE

run_reaper() {
  : >"$LOG_FILE"
  : >"$KILL_FILE"
  PATH="${WORK}/stubs:${PATH}" bash "$SCRIPT_COPY"
}

echo "== no gh process: nothing killed, nothing logged =="
printf '%s\n' '100 5000 sshd' '101 9000 bash' >"$TABLE"
run_reaper; rc=$?
assert_eq "exit code is 0" "0" "$rc"
assert_eq "no pid killed (non-gh processes are never touched)" "" "$(cat "$KILL_FILE")"
assert_eq "log stays empty" "" "$(cat "$LOG_FILE")"

echo "== old gh is killed, young gh is not =="
printf '%s\n' '200 500 gh' '201 10 gh' >"$TABLE"
run_reaper; rc=$?
assert_eq "exit code is 0" "0" "$rc"
assert_eq "only the old gh pid is killed" "200" "$(cat "$KILL_FILE")"
log="$(cat "$LOG_FILE")"
assert_contains "log records the kill with pid and age" "KILLED pid=200 age=500s" "$log"
assert_contains "log records the command line" "cmd=gh --stub-args-200" "$log"
assert_contains "log records the reaped count" "Reaped 1 zombie gh processes" "$log"
assert_not_contains "young gh is not logged" "pid=201" "$log"

echo "== threshold is strict: age equal to the limit survives =="
printf '%s\n' '300 120 gh' '301 121 gh' >"$TABLE"
run_reaper
assert_eq "age 120 survives, age 121 is killed" "301" "$(cat "$KILL_FILE")"

echo "== GH_ZOMBIE_MAX_AGE overrides the threshold =="
printf '%s\n' '400 10 gh' >"$TABLE"
run_reaper
assert_eq "default threshold leaves age 10 alone" "" "$(cat "$KILL_FILE")"
: >"$LOG_FILE"; : >"$KILL_FILE"
PATH="${WORK}/stubs:${PATH}" GH_ZOMBIE_MAX_AGE=5 bash "$SCRIPT_COPY"
assert_eq "threshold 5 kills age 10" "400" "$(cat "$KILL_FILE")"

echo "== several zombies are all reaped and counted once =="
printf '%s\n' '500 900 gh' '501 5 gh' '502 700 gh' '503 3000 sshd' >"$TABLE"
run_reaper
assert_eq "both old gh pids killed, in table order" "500 502" "$(tr '\n' ' ' <"$KILL_FILE" | sed 's/ $//')"
assert_contains "summary counts exactly two" "Reaped 2 zombie gh processes" "$(cat "$LOG_FILE")"
assert_not_contains "old non-gh process is not killed" "503" "$(cat "$KILL_FILE")"

echo "== comm must be exactly gh, not merely contain it =="
printf '%s\n' '650 900 ghostty' '651 900 gh' >"$TABLE"
run_reaper
assert_eq "only the exact gh process is killed" "651" "$(cat "$KILL_FILE")"

echo "== a non-numeric age is skipped, not killed =="
printf '%s\n' '600 abc gh' >"$TABLE"
run_reaper; rc=$?
assert_eq "exit code is 0" "0" "$rc"
assert_eq "nothing killed for an unparseable age" "" "$(cat "$KILL_FILE")"

echo
echo "Passed: $PASS  Failed: $FAIL"
[ "$FAIL" -eq 0 ]

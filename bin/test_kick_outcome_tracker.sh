#!/usr/bin/env bash
# Contract tests for bin/kick-outcome-tracker.sh.
# Run: bash bin/test_kick_outcome_tracker.sh
#
# kick-governor.sh calls the tracker at the end of every tick. It seeds a
# pending outcome when the tick kicked agents, and once the cooldown has
# passed it turns each seed into a kick-outcomes.jsonl record carrying the
# queue delta and a cost-effectiveness score. The nous metrics read that
# file, and nothing tested it: a wrong seed field or a seed resolved too early
# changed the numbers without failing anything.
#
# The script takes every path from an environment override, so this runs the
# real script with all of them pointed at a temp dir.
#
# Doctrine: every positive assertion sits next to a control that must NOT
# match, so a tracker that seeds or resolves everything cannot pass.
# Hermetic: no network, no sleeps, never touches /var/run or /var/log.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="${REPO_ROOT}/bin/kick-outcome-tracker.sh"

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

# A missing harness dependency must be red, not a silent exit 0.
for dep in jq awk; do
  if ! command -v "$dep" >/dev/null 2>&1; then
    echo "harness-error: $dep is required"
    exit 1
  fi
done

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# A fresh sandbox per case, so no case sees another's seeds or state.
new_case() {
  CASE_DIR="$(mktemp -d "${WORK}/case.XXXXXX")"
  export NOUS_METRICS_DIR="${CASE_DIR}/metrics"
  export KICK_AUDIT_LOG="${CASE_DIR}/kick-audit.jsonl"
  export GOVERNOR_STATE_DIR="${CASE_DIR}/state"
  export NOUS_SNAPSHOTS_DIR="${CASE_DIR}/snapshots"
  PENDING="${NOUS_METRICS_DIR}/pending-outcomes"
  OUTCOMES="${NOUS_METRICS_DIR}/kick-outcomes.jsonl"
  mkdir -p "$GOVERNOR_STATE_DIR"
}

run_tracker() {
  OUT="$(bash "$SCRIPT" 2>&1)"
  RC=$?
}

audit_line() { # agent action
  printf '{"ts":"2026-12-05T10:00:00+00:00","agent":"%s","action":"%s","reason":"x","caller":"governor"}\n' "$1" "$2"
}

# The tracker writes effectiveness with six decimals, and a zero delta comes
# out as -0.000000; compare the number, not its spelling.
effectiveness_of() { echo "$1" | jq -r .effectiveness | awk '{printf "%.6f", $1 + 0}'; }

seed_count() { find "$PENDING" -maxdepth 1 -name '*.json' 2>/dev/null | wc -l | tr -d ' '; }
outcome_count() { [ -f "$OUTCOMES" ] && wc -l <"$OUTCOMES" | tr -d ' ' || echo 0; }

# Write a hand-made seed. $1=file epoch name, $2=queue_at_kick, $3=measure_after offset from now.
write_seed() {
  local name="$1" queue_at="$2" offset="$3" now
  now="$(date +%s)"
  mkdir -p "$PENDING"
  cat >"${PENDING}/${name}.json" <<EOF
{"ts":"2026-12-05T09:00:00Z","epoch":$((now - 1800)),"mode":"normal","queue_at_kick":${queue_at},"tokens_hourly_at_kick":100,"mttr_at_kick":5,"kicks":2,"kicked_agents":"scanner,quality","measure_after_epoch":$((now + offset))}
EOF
}

echo "== seeding: no kicks, no seed =="

new_case
run_tracker
assert_eq "no audit log: exits 0" "0" "$RC"
assert_eq "no audit log: no seed written" "0" "$(seed_count)"
case "$OUT" in
  *"No kicks this tick"*) pass "no audit log: says it skipped the seed" ;;
  *) fail "no audit log: says it skipped the seed" "$OUT" ;;
esac

new_case
{ audit_line scanner SKIP; audit_line quality SKIP; } >"$KICK_AUDIT_LOG"
run_tracker
assert_eq "only SKIP entries: no seed written" "0" "$(seed_count)"

echo "== seeding: kicks recorded =="

new_case
echo 7 >"${GOVERNOR_STATE_DIR}/queue_depth"
echo surge >"${GOVERNOR_STATE_DIR}/mode"
mkdir -p "$NOUS_METRICS_DIR"
echo '{"hourly":{"billableTokens":4200}}' >"${NOUS_METRICS_DIR}/tokens.json"
echo '{"avg_minutes":31}' >"${NOUS_METRICS_DIR}/issue_to_merge.json"
{ audit_line scanner KICK; audit_line fixer SKIP; audit_line quality KICK; } >"$KICK_AUDIT_LOG"
run_tracker
assert_eq "kicks: exits 0" "0" "$RC"
assert_eq "kicks: exactly one seed written" "1" "$(seed_count)"
SEED="$(find "$PENDING" -maxdepth 1 -name '*.json' | head -n 1)"
if jq -e . "$SEED" >/dev/null 2>&1; then pass "kicks: seed is valid JSON"; else fail "kicks: seed is valid JSON" "$(cat "$SEED")"; fi
assert_eq "kicks: counts only KICK entries" "2" "$(jq -r .kicks "$SEED")"
assert_eq "kicks: lists kicked agents in order, not skipped ones" "scanner,quality" "$(jq -r .kicked_agents "$SEED")"
assert_eq "kicks: records queue depth" "7" "$(jq -r .queue_at_kick "$SEED")"
assert_eq "kicks: records governor mode" "surge" "$(jq -r .mode "$SEED")"
assert_eq "kicks: records hourly tokens" "4200" "$(jq -r .tokens_hourly_at_kick "$SEED")"
assert_eq "kicks: records average MTTR" "31" "$(jq -r .mttr_at_kick "$SEED")"
assert_eq "kicks: measures after two 15-minute ticks" "1800" \
  "$(jq -r '.measure_after_epoch - .epoch' "$SEED")"
assert_eq "kicks: the new seed is not resolved in the same run" "0" "$(outcome_count)"

echo "== seeding: defaults when state is missing =="

new_case
audit_line scanner KICK >"$KICK_AUDIT_LOG"
run_tracker
SEED="$(find "$PENDING" -maxdepth 1 -name '*.json' | head -n 1)"
assert_eq "no state files: queue defaults to 0" "0" "$(jq -r .queue_at_kick "$SEED")"
assert_eq "no state files: mode defaults to unknown" "unknown" "$(jq -r .mode "$SEED")"
assert_eq "no metrics files: tokens default to 0" "0" "$(jq -r .tokens_hourly_at_kick "$SEED")"
assert_eq "no metrics files: MTTR defaults to 0" "0" "$(jq -r .mttr_at_kick "$SEED")"

new_case
mkdir -p "$NOUS_METRICS_DIR"
echo '{"hourly":{}}' >"${NOUS_METRICS_DIR}/tokens.json"
echo '{}' >"${NOUS_METRICS_DIR}/issue_to_merge.json"
audit_line scanner KICK >"$KICK_AUDIT_LOG"
run_tracker
SEED="$(find "$PENDING" -maxdepth 1 -name '*.json' | head -n 1)"
assert_eq "metrics without the keys: tokens default to 0" "0" "$(jq -r .tokens_hourly_at_kick "$SEED")"
assert_eq "metrics without the keys: MTTR defaults to 0" "0" "$(jq -r .mttr_at_kick "$SEED")"

echo "== seeding: audit log shape =="

new_case
{ echo 'this is not json'; audit_line scanner KICK; echo '{"truncated":'; } >"$KICK_AUDIT_LOG"
run_tracker
assert_eq "malformed audit lines: exits 0" "0" "$RC"
SEED="$(find "$PENDING" -maxdepth 1 -name '*.json' | head -n 1)"
assert_eq "malformed audit lines: the valid KICK is still counted" "1" "$(jq -r .kicks "$SEED" 2>/dev/null)"

new_case
for _ in $(seq 1 60); do audit_line scanner KICK; done >"$KICK_AUDIT_LOG"
run_tracker
SEED="$(find "$PENDING" -maxdepth 1 -name '*.json' | head -n 1)"
assert_eq "long audit log: only the last 50 lines are read" "50" "$(jq -r .kicks "$SEED")"

echo "== resolving =="

new_case
echo 4 >"${GOVERNOR_STATE_DIR}/queue_depth"
mkdir -p "$NOUS_METRICS_DIR"
echo '{"hourly":{"billableTokens":3000}}' >"${NOUS_METRICS_DIR}/tokens.json"
echo '{"avg_minutes":12}' >"${NOUS_METRICS_DIR}/issue_to_merge.json"
write_seed 1000 10 -60
run_tracker
assert_eq "matured seed: exits 0" "0" "$RC"
assert_eq "matured seed: one outcome record" "1" "$(outcome_count)"
assert_eq "matured seed: seed file removed" "0" "$(seed_count)"
O="$(head -n 1 "$OUTCOMES")"
assert_eq "matured seed: outcome is a single JSON line" "1" "$(echo "$O" | jq -c . | wc -l | tr -d ' ')"
assert_eq "matured seed: keeps the seed's own fields" "scanner,quality" "$(echo "$O" | jq -r .kicked_agents)"
assert_eq "matured seed: queue after" "4" "$(echo "$O" | jq -r .queue_after)"
assert_eq "matured seed: queue delta is after minus before" "-6" "$(echo "$O" | jq -r .delta_queue)"
assert_eq "matured seed: tokens after" "3000" "$(echo "$O" | jq -r .tokens_hourly_after)"
assert_eq "matured seed: MTTR after" "12" "$(echo "$O" | jq -r .mttr_after)"
assert_eq "matured seed: effectiveness is queue shrink per token" "0.002000" "$(effectiveness_of "$O")"
if [ "$(echo "$O" | jq -r '.elapsed_sec >= 1800')" = "true" ]; then
  pass "matured seed: elapsed covers the cooldown"
else
  fail "matured seed: elapsed covers the cooldown" "$(echo "$O" | jq -r .elapsed_sec)"
fi

new_case
echo 4 >"${GOVERNOR_STATE_DIR}/queue_depth"
write_seed 1000 10 600
run_tracker
assert_eq "unmatured seed: no outcome yet" "0" "$(outcome_count)"
assert_eq "unmatured seed: seed file kept" "1" "$(seed_count)"

new_case
echo 4 >"${GOVERNOR_STATE_DIR}/queue_depth"
write_seed 1000 10 -60
write_seed 2000 10 600
run_tracker
assert_eq "mixed seeds: only the matured one is resolved" "1" "$(outcome_count)"
assert_eq "mixed seeds: the unmatured one stays" "1" "$(seed_count)"
assert_eq "mixed seeds: the survivor is the unmatured seed" "2000.json" \
  "$(basename "$(find "$PENDING" -maxdepth 1 -name '*.json' | head -n 1)")"

new_case
echo 4 >"${GOVERNOR_STATE_DIR}/queue_depth"
write_seed 1000 10 -60
write_seed 2000 10 -60
run_tracker
assert_eq "two matured seeds: both resolved" "2" "$(outcome_count)"
assert_eq "two matured seeds: both removed" "0" "$(seed_count)"

echo "== resolving: effectiveness arithmetic =="

new_case
echo 4 >"${GOVERNOR_STATE_DIR}/queue_depth"
write_seed 1000 10 -60
run_tracker
O="$(head -n 1 "$OUTCOMES")"
assert_eq "no token data: tokens clamp to 1, so the divisor is never zero" "6.000000" \
  "$(effectiveness_of "$O")"
assert_eq "no token data: tokens after record 0" "0" "$(echo "$O" | jq -r .tokens_hourly_after)"

new_case
echo 15 >"${GOVERNOR_STATE_DIR}/queue_depth"
mkdir -p "$NOUS_METRICS_DIR"
echo '{"hourly":{"billableTokens":1000}}' >"${NOUS_METRICS_DIR}/tokens.json"
write_seed 1000 10 -60
run_tracker
O="$(head -n 1 "$OUTCOMES")"
assert_eq "queue grew: delta is positive" "5" "$(echo "$O" | jq -r .delta_queue)"
assert_eq "queue grew: effectiveness is negative" "-0.005000" "$(effectiveness_of "$O")"

new_case
echo 10 >"${GOVERNOR_STATE_DIR}/queue_depth"
mkdir -p "$NOUS_METRICS_DIR"
echo '{"hourly":{"billableTokens":1000}}' >"${NOUS_METRICS_DIR}/tokens.json"
write_seed 1000 10 -60
run_tracker
O="$(head -n 1 "$OUTCOMES")"
assert_eq "queue unchanged: delta is 0" "0" "$(echo "$O" | jq -r .delta_queue)"
assert_eq "queue unchanged: effectiveness is 0" "0.000000" "$(effectiveness_of "$O")"

echo "== resolving: bad seeds =="

new_case
echo 4 >"${GOVERNOR_STATE_DIR}/queue_depth"
mkdir -p "$PENDING"
echo 'not json at all' >"${PENDING}/1000.json"
run_tracker
assert_eq "corrupt seed: exits 0" "0" "$RC"
assert_eq "corrupt seed: no outcome written" "0" "$(outcome_count)"
assert_eq "corrupt seed: left in place, not deleted" "1" "$(seed_count)"

new_case
mkdir -p "$PENDING"
: >"${PENDING}/notes.txt"
run_tracker
assert_eq "non-seed file in the pending dir: ignored" "0" "$(outcome_count)"
assert_eq "empty pending dir: exits 0" "0" "$RC"

echo
echo "kick-outcome-tracker: ${PASS} passed, ${FAIL} failed"
[ "$FAIL" -eq 0 ]

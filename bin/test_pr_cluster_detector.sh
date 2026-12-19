#!/usr/bin/env bash
# Contract tests for bin/pr-cluster-detector.sh.
# Run: bash bin/test_pr_cluster_detector.sh
#
# pr-cluster-detector.sh rewrites /var/run/hive-metrics/actionable.json in
# place, adding label-combo and failure-mode clusters to the ones
# issue-classifier.sh already recorded, then de-duplicates so an issue lands in
# one cluster only. The scanner is handed those clusters for bundled dispatch,
# and nothing tested them: a bad grouping or de-dup rule changed which issues
# get bundled without failing anything.
#
# Like bin/test_issue_classifier.sh this EXECUTES the script. It hardcodes
# /var/run/hive-metrics/actionable.json and /var/log/kick-agents.log with no
# env override, so the harness runs a COPY with those two paths rewritten to a
# temp dir, and asserts the rewrite landed — a refactor that renames them must
# fail here loudly, not silently run against the real paths.
#
# Doctrine: every positive assertion sits next to a control that must NOT
# match, so a detector that clusters everything cannot pass.
# Hermetic: no network, no sleeps, never touches /var/run or /var/log.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="${REPO_ROOT}/bin/pr-cluster-detector.sh"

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
if ! command -v python3 >/dev/null 2>&1; then
  echo "harness-error: python3 is required"
  exit 1
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

RUN_DIR="${WORK}/run"                # stands in for /var/run/hive-metrics
LOG_FILE="${WORK}/kick-agents.log"   # stands in for /var/log/kick-agents.log
INPUT="${RUN_DIR}/actionable.json"
mkdir -p "$RUN_DIR" "${WORK}/bin"

# ── The path-rewritten copy ──────────────────────────────────────────────────
SCRIPT_COPY="${WORK}/bin/pr-cluster-detector.sh"
sed \
  -e "s|/var/run/hive-metrics|${RUN_DIR}|g" \
  -e "s|/var/log/kick-agents.log|${LOG_FILE}|g" \
  "$SCRIPT" >"$SCRIPT_COPY"
if grep -qE '/var/run/hive-metrics|/var/log/kick-agents.log' "$SCRIPT_COPY" \
   || ! grep -q "$RUN_DIR" "$SCRIPT_COPY"; then
  echo "harness-error: path rewrite did not land — the script's hardcoded paths moved; update the sed above"
  exit 1
fi

# run_detector <actionable.json body> — write the body, run the copy.
# Stdout/exit code land in $RUN_OUT/$RUN_RC; the rewritten file is $INPUT.
run_detector() {
  printf '%s' "$1" >"$INPUT"
  : >"$LOG_FILE"
  RUN_OUT="$(bash "$SCRIPT_COPY" 2>&1)"
  RUN_RC=$?
}

# jget <python expr over `d`> — evaluate against the rewritten file.
jget() {
  python3 - "$INPUT" "$1" <<'PYEOF'
import json, sys
d = json.load(open(sys.argv[1]))
print(eval(sys.argv[2]))
PYEOF
}

# cluster_issues — "key=num,num;key=num,num" for every cluster, in file order.
CLUSTER_SUMMARY='";".join(c["key"] + "=" + ",".join(str(i["number"]) for i in c["issues"]) for c in d["clusters"])'

echo "=== pr-cluster-detector.sh ==="

# ── Absent input ─────────────────────────────────────────────────────────────
rm -f "$INPUT"
: >"$LOG_FILE"
RUN_OUT="$(bash "$SCRIPT_COPY" 2>&1)"
RUN_RC=$?
assert_eq "missing actionable.json exits 0 (a kick must not fail on it)" "0" "$RUN_RC"
assert_eq "missing actionable.json is not created" "no" "$([ -e "$INPUT" ] && echo yes || echo no)"
if grep -q 'CLUSTER ERROR: .*actionable.json not found' "$LOG_FILE"; then
  pass "missing actionable.json is logged as an ERROR"
else
  fail "missing actionable.json is logged as an ERROR" "log: $(cat "$LOG_FILE")"
fi

# ── Label combos and failure modes ───────────────────────────────────────────
run_detector '{
  "classification": {"keep": "me"},
  "issues": {"items": [
    {"repo": "o/r", "number": 1,  "title": "Dialog opens twice",      "labels": ["kind/bug", "area/ui"]},
    {"repo": "o/r", "number": 2,  "title": "Button label is wrong",   "labels": ["area/ui", "kind/bug"]},
    {"repo": "o/r", "number": 3,  "title": "Add an endpoint",         "labels": ["kind/feat", "component/api"]},
    {"repo": "o/r", "number": 4,  "title": "Add pagination",          "labels": ["kind/feat", "component/api"]},
    {"repo": "o/r", "number": 5,  "title": "Readme wording",          "labels": ["kind/bug"]},
    {"repo": "o/r", "number": 6,  "title": "Sidebar wording",         "labels": ["area/ui"]},
    {"repo": "o/r", "number": 7,  "title": "Docs build",              "labels": ["kind/chore", "area/docs"]},
    {"repo": "o/r", "number": 8,  "title": "TypeError in the parser", "labels": []},
    {"repo": "o/r", "number": 9,  "title": "NoneType in the loader",  "labels": []},
    {"repo": "o/r", "number": 10, "title": "Translation is missing",  "labels": []}
  ]}
}'
assert_eq "exits 0 on a normal run" "0" "$RUN_RC"
assert_eq "label combos and a failure mode each form one cluster" \
  "label-kind/bug-area/ui=1,2;label-kind/feat-component/api=3,4;failure-null-check=8,9" \
  "$(jget "$CLUSTER_SUMMARY")"
assert_eq "label order inside an issue does not split a combo (issue 2 lists area first)" "2" \
  "$(jget "[c['count'] for c in d['clusters'] if c['key']=='label-kind/bug-area/ui'][0]")"
assert_eq "component/ counts as an area label" "True" \
  "$(jget "'label-kind/feat-component/api' in [c['key'] for c in d['clusters']]")"
assert_eq "kind label without an area label (5) joins no cluster" "False" \
  "$(jget "any(i['number']==5 for c in d['clusters'] for i in c['issues'])")"
assert_eq "area label without a kind label (6) joins no cluster" "False" \
  "$(jget "any(i['number']==6 for c in d['clusters'] for i in c['issues'])")"
assert_eq "a combo seen once (7) forms no cluster" "False" \
  "$(jget "any(i['number']==7 for c in d['clusters'] for i in c['issues'])")"
assert_eq "a failure mode seen once (i18n, 10) forms no cluster" "False" \
  "$(jget "any(i['number']==10 for c in d['clusters'] for i in c['issues'])")"
assert_eq "each cluster's count matches its issue list" "True" \
  "$(jget "all(c['count']==len(c['issues']) for c in d['clusters'])")"
assert_eq "unrelated top-level keys survive the rewrite" "me" \
  "$(jget "d['classification']['keep']")"
assert_eq "summary line reports groups and issues covered" "Clusters: 3 groups covering 6 issues" "$RUN_OUT"
if grep -q 'CLUSTER DONE' "$LOG_FILE"; then
  pass "completion is logged"
else
  fail "completion is logged" "log: $(cat "$LOG_FILE")"
fi

# ── Empty and missing issue lists ────────────────────────────────────────────
run_detector '{"issues": {"items": []}}'
assert_eq "no issues: exits 0" "0" "$RUN_RC"
assert_eq "no issues: clusters is an empty list" "[]" "$(jget "d['clusters']")"
assert_eq "no issues: summary line" "Clusters: 0 groups covering 0 issues" "$RUN_OUT"
run_detector '{}'
assert_eq "no issues key at all: exits 0" "0" "$RUN_RC"
assert_eq "no issues key at all: clusters is an empty list" "[]" "$(jget "d['clusters']")"

# ── Existing clusters from issue-classifier.sh ───────────────────────────────
# Same size: the existing cluster comes first in a stable sort, so it keeps the
# issues and the duplicate label cluster is dropped.
run_detector '{
  "clusters": [{"key": "reporter-a", "count": 2, "issues": [
    {"repo": "o/r", "number": 20, "title": "a"}, {"repo": "o/r", "number": 21, "title": "b"}]}],
  "issues": {"items": [
    {"repo": "o/r", "number": 20, "title": "a", "labels": ["kind/bug", "area/ui"]},
    {"repo": "o/r", "number": 21, "title": "b", "labels": ["kind/bug", "area/ui"]}]}
}'
assert_eq "equal-size overlap: the existing cluster keeps its issues" "reporter-a=20,21" \
  "$(jget "$CLUSTER_SUMMARY")"

# Larger new cluster wins the shared issues; the existing one is left with
# fewer than two and is dropped.
run_detector '{
  "clusters": [{"key": "reporter-a", "count": 2, "issues": [
    {"repo": "o/r", "number": 50, "title": "a"}, {"repo": "o/r", "number": 51, "title": "b"}]}],
  "issues": {"items": [
    {"repo": "o/r", "number": 50, "title": "a", "labels": []},
    {"repo": "o/r", "number": 51, "title": "b", "labels": ["kind/bug", "area/ui"]},
    {"repo": "o/r", "number": 52, "title": "c", "labels": ["kind/bug", "area/ui"]},
    {"repo": "o/r", "number": 53, "title": "d", "labels": ["kind/bug", "area/ui"]}]}
}'
assert_eq "larger cluster takes the shared issue; the leftover single is dropped" \
  "label-kind/bug-area/ui=51,52,53" "$(jget "$CLUSTER_SUMMARY")"
assert_eq "dropped cluster's lone issue (50) is in no cluster" "False" \
  "$(jget "any(i['number']==50 for c in d['clusters'] for i in c['issues'])")"

# A key the classifier already recorded is not re-derived: the existing
# two-issue cluster stays two, it does not grow to the three label matches.
run_detector '{
  "clusters": [{"key": "label-kind/bug-area/ui", "count": 2, "issues": [
    {"repo": "o/r", "number": 30, "title": "a"}, {"repo": "o/r", "number": 31, "title": "b"}]}],
  "issues": {"items": [
    {"repo": "o/r", "number": 30, "title": "a", "labels": ["kind/bug", "area/ui"]},
    {"repo": "o/r", "number": 31, "title": "b", "labels": ["kind/bug", "area/ui"]},
    {"repo": "o/r", "number": 32, "title": "c", "labels": ["kind/bug", "area/ui"]}]}
}'
assert_eq "an existing key is not re-derived from labels" "label-kind/bug-area/ui=30,31" \
  "$(jget "$CLUSTER_SUMMARY")"

# Same number in two repos is two issues, not one: the de-dup key is repo#number.
# They must sit in DIFFERENT clusters to exercise it, since the filter runs
# before a cluster's own issues are recorded as seen.
run_detector '{
  "issues": {"items": [
    {"repo": "o/a", "number": 7, "title": "x", "labels": ["kind/bug", "area/ui"]},
    {"repo": "o/a", "number": 8, "title": "y", "labels": ["kind/bug", "area/ui"]},
    {"repo": "o/b", "number": 7, "title": "z", "labels": ["kind/feat", "area/ui"]},
    {"repo": "o/b", "number": 9, "title": "w", "labels": ["kind/feat", "area/ui"]}]}
}'
assert_eq "same number in two repos is not de-duplicated across clusters" \
  "label-kind/bug-area/ui=7,8;label-kind/feat-area/ui=7,9" "$(jget "$CLUSTER_SUMMARY")"
assert_eq "the two #7s keep their own repos" "o/a,o/b" \
  "$(jget "','.join(i['repo'] for c in d['clusters'] for i in c['issues'] if i['number']==7)")"

echo ""
echo "Passed: ${PASS}  Failed: ${FAIL}"
[ "$FAIL" -eq 0 ]

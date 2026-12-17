#!/usr/bin/env bash
# Contract tests for bin/outreach-tracker.sh.
# Run: bash bin/test_outreach_tracker.sh
#
# outreach-tracker.sh turns two `gh search prs` listings (open and merged PRs by
# the AI author) into /var/run/hive-metrics/outreach-prs.json, which the
# outreach agent reads for its placement counts and its one-PR-per-org rule.
# A misclassified PR (an internal repo counted as outreach, an adopters PR
# counted as other) silently skews the numbers the agent acts on, and nothing
# tested it.
#
# `gh` is a stub that serves JSON fixtures; every path is an env override into a
# temp dir. Hermetic: no network, no /var writes.
#
# Doctrine: every positive assertion sits next to a control that must NOT
# match, so a tracker that counts everything cannot pass.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="${REPO_ROOT}/bin/outreach-tracker.sh"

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
mkdir -p "${WORK}/stubs"

# gh stub: `search prs ... --merged` serves merged.json, any other search serves
# open.json. GH_STUB_FAIL=1 makes every call exit non-zero with no output.
cat >"${WORK}/stubs/gh" <<'STUB'
#!/usr/bin/env bash
[ "${GH_STUB_FAIL:-0}" = 1 ] && exit 1
case " $* " in
  *" --merged "*) cat "${GH_STUB_DIR}/merged.json" ;;
  *) cat "${GH_STUB_DIR}/open.json" ;;
esac
STUB
chmod +x "${WORK}/stubs/gh"

# pr <owner/repo> <number> <title> -> one gh search result object
pr() {
  python3 -c '
import json, sys
print(json.dumps({"repository": {"nameWithOwner": sys.argv[1]}, "number": int(sys.argv[2]),
                  "title": sys.argv[3], "createdAt": "2026-12-01T00:00:00Z",
                  "closedAt": "2026-12-02T00:00:00Z", "url": "https://github.com/" + sys.argv[1] + "/pull/" + sys.argv[2]}))
' "$@"
}
# list <json-object>... -> JSON array
list() { python3 -c 'import json,sys; print(json.dumps([json.loads(a) for a in sys.argv[1:]]))' "$@"; }

write_project() { # <target_placements>
  cat >"${WORK}/project.yaml" <<YAML
project:
  org: acme
  ai_author: acme-bot
  repos:
    - partner/internal-mirror
outreach:
  target_placements: $1
YAML
}

# run: executes the tracker against the fixtures in $WORK; stdout in $OUT, rc in $RC.
run() {
  rm -rf "${WORK}/metrics" "${WORK}/state"
  mkdir -p "${WORK}/metrics" "${WORK}/state"
  : >"${WORK}/audit.jsonl"
  : >"${WORK}/kick.log"
  OUT="$(
    PATH="${WORK}/stubs:${PATH}" \
    GH_STUB_DIR="$WORK" \
    HIVE_OUTREACH_REAL_GH="${WORK}/stubs/gh" \
    HIVE_PROJECT_YAML="${WORK}/project.yaml" \
    HIVE_RUNTIME_CONFIG="${RUNTIME_YAML:-${WORK}/none.yaml}" \
    NOUS_METRICS_DIR="${WORK}/metrics" \
    GOVERNOR_STATE_DIR="${WORK}/state" \
    KICK_AUDIT_LOG="${WORK}/audit.jsonl" \
    KICK_AGENTS_LOG="${WORK}/kick.log" \
    bash "$SCRIPT" 2>&1
  )"
  RC=$?
  JSON="${WORK}/metrics/outreach-prs.json"
}
# jq-free field read: field <python expression over d>
field() { python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$JSON" "$1"; }

echo "== classification"
write_project 10
list \
  "$(pr other-org/site 1 'Add acme to ADOPTERS')" \
  "$(pr other-org/tool 2 'Fix typo')" \
  "$(pr acme/own-repo 3 'Internal change')" \
  "$(pr partner/internal-mirror 4 'Mirror change')" \
  "$(pr acmex/lookalike 5 'Lookalike org prefix')" \
  "$(pr third-org/docs 6 'Add Adopter entry')" >"${WORK}/open.json"
list \
  "$(pr other-org/site 10 'Adopters list')" \
  "$(pr other-org/tool 11 'Other merged')" \
  "$(pr acme/own-repo 12 'Internal merged')" \
  "$(pr fourth-org/x 13 'Another merged')" >"${WORK}/merged.json"
run
assert_eq "exit 0" 0 "$RC"
assert_eq "open_total excludes the org's own and the configured internal repo" 4 "$(field "d['counts']['open_total']")"
assert_eq "control: org prefix needs the slash, so acmex/ counts as external" True "$(field "any(p['repo']=='acmex/lookalike' for p in d['open_prs'])")"
assert_eq "control: acme/own-repo is not external" False "$(field "any(p['repo']=='acme/own-repo' for p in d['open_prs'])")"
assert_eq "control: configured internal repo is not external" False "$(field "any(p['repo']=='partner/internal-mirror' for p in d['open_prs'])")"
assert_eq "open_adopters matches 'adopters' and 'adopter' titles" 2 "$(field "d['counts']['open_adopters']")"
assert_eq "open_other is the rest" 2 "$(field "d['counts']['open_other']")"
assert_eq "merged_total excludes the org's own" 3 "$(field "d['counts']['merged_total']")"
assert_eq "merged_adopters" 1 "$(field "d['counts']['merged_adopters']")"
assert_eq "merged_other" 2 "$(field "d['counts']['merged_other']")"
assert_eq "unique_orgs_merged counts owners, not PRs (3 external PRs, 2 owners)" 2 "$(field "d['counts']['unique_orgs_merged']")"
assert_eq "target_placements is echoed" 10 "$(field "d['counts']['target_placements']")"
assert_eq "progress_pct is orgs merged / target" 20.0 "$(field "d['counts']['progress_pct']")"
assert_eq "is_adopters flag set on the adopters PR" True "$(field "[p for p in d['open_prs'] if p['number']==1][0]['is_adopters']")"
assert_eq "is_adopters flag clear on the other PR" False "$(field "[p for p in d['open_prs'] if p['number']==2][0]['is_adopters']")"
assert_contains "summary line on stdout" "4 open (2 adopters), 3 merged, 2/10 placements (20.0%)" "$OUT"
assert_contains "DONE logged" "OUTREACH-TRACK DONE" "$(cat "${WORK}/kick.log")"

echo "== one PR per org"
write_project 10
list \
  "$(pr other-org/site 1 'First')" \
  "$(pr other-org/tool 2 'Second')" \
  "$(pr third-org/docs 3 'Only one')" >"${WORK}/open.json"
echo '[]' >"${WORK}/merged.json"
run
assert_eq "org with two open PRs is a violation" "['other-org']" "$(field "list(d['one_pr_per_org_violations'])")"
assert_eq "violation lists both PRs" 2 "$(field "len(d['one_pr_per_org_violations']['other-org'])")"
assert_eq "control: org with one open PR is not a violation" False "$(field "'third-org' in d['one_pr_per_org_violations']")"
assert_eq "blocked_orgs holds every org with an open PR" "['other-org', 'third-org']" "$(field "sorted(d['blocked_orgs'])")"
assert_contains "violation warned in summary" "1 orgs have >1 open PR" "$OUT"

echo "== no violation, no warning"
list "$(pr other-org/site 1 'Solo')" >"${WORK}/open.json"
run
assert_not_contains "no warning without a violation" "one-per-org" "$OUT"
assert_eq "empty violations object" "{}" "$(field "d['one_pr_per_org_violations']")"

echo "== merged PRs in one org count once"
list >"${WORK}/open.json"
list "$(pr other-org/a 1 'A')" "$(pr other-org/b 2 'B')" >"${WORK}/merged.json"
run
assert_eq "merged_total counts PRs" 2 "$(field "d['counts']['merged_total']")"
assert_eq "placements count orgs" 1 "$(field "d['counts']['unique_orgs_merged']")"
assert_eq "merged PRs do not block the org" "[]" "$(field "d['blocked_orgs']")"

echo "== truncation"
long="$(printf 'x%.0s' $(seq 1 120))"
list "$(pr other-org/site 1 "$long")" >"${WORK}/open.json"
python3 -c '
import json, sys
print(json.dumps([{"repository": {"nameWithOwner": "org%d/r" % i}, "number": i, "title": "m", "url": "u"} for i in range(60)]))
' >"${WORK}/merged.json"
run
assert_eq "open title cut to 80 chars" 80 "$(field "len(d['open_prs'][0]['title'])")"
assert_eq "merged_prs listing capped at 50" 50 "$(field "len(d['merged_prs'])")"
assert_eq "control: counts still cover all 60 merged PRs" 60 "$(field "d['counts']['merged_total']")"

echo "== target of zero"
write_project 0
list >"${WORK}/open.json"
list "$(pr other-org/a 1 'A')" >"${WORK}/merged.json"
run
assert_eq "progress_pct is 0 without a target (no division by zero)" 0 "$(field "d['counts']['progress_pct']")"
assert_eq "exit 0 with no target" 0 "$RC"

echo "== malformed PR entries are not external"
write_project 10
echo '[{"number":1,"title":"no repo"},{"repository":"just-a-string","number":2,"title":"str repo"}]' >"${WORK}/open.json"
echo '[]' >"${WORK}/merged.json"
run
assert_eq "PRs without a repository object are ignored" 0 "$(field "d['counts']['open_total']")"

echo "== runtime config repos override project repos"
write_project 10
cat >"${WORK}/runtime.yaml" <<YAML
project:
  repos:
    - runtime-org/own
YAML
list "$(pr partner/internal-mirror 1 'Was internal')" "$(pr runtime-org/own 2 'Now internal')" >"${WORK}/open.json"
echo '[]' >"${WORK}/merged.json"
RUNTIME_YAML="${WORK}/runtime.yaml" run
assert_eq "runtime repos replace the project list" "['partner/internal-mirror']" "$(field "[p['repo'] for p in d['open_prs']]")"
unset RUNTIME_YAML

echo "== gh failure degrades to zero counts"
write_project 10
GH_STUB_FAIL=1 run
assert_eq "exit 0 when gh fails" 0 "$RC"
assert_eq "open_total 0" 0 "$(field "d['counts']['open_total']")"
assert_eq "merged_total 0" 0 "$(field "d['counts']['merged_total']")"

echo "== audit record and pause state"
write_project 10
echo '[]' >"${WORK}/open.json"; echo '[]' >"${WORK}/merged.json"
run
audit="$(cat "${WORK}/audit.jsonl")"
assert_contains "TRACK audit record appended" '"action":"TRACK"' "$audit"
assert_contains "audit record is for the outreach agent" '"agent":"outreach"' "$audit"
assert_contains "not paused by default (governor)" '"paused_governor":false' "$audit"
assert_contains "not paused by default (operator)" '"paused_operator":false' "$audit"
assert_eq "audit record is valid JSON" outreach "$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["agent"])' "$audit")"
assert_contains "START logs the author" "tracking outreach PRs by acme-bot outside acme" "$(cat "${WORK}/kick.log")"

# A pause file must be seen by the run, so seed it before the run wipes state.
rm -rf "${WORK}/metrics" "${WORK}/state"; mkdir -p "${WORK}/metrics" "${WORK}/state"
touch "${WORK}/state/paused_outreach"
: >"${WORK}/audit.jsonl"; : >"${WORK}/kick.log"
PATH="${WORK}/stubs:${PATH}" GH_STUB_DIR="$WORK" HIVE_OUTREACH_REAL_GH="${WORK}/stubs/gh" \
  HIVE_PROJECT_YAML="${WORK}/project.yaml" HIVE_RUNTIME_CONFIG="${WORK}/none.yaml" \
  NOUS_METRICS_DIR="${WORK}/metrics" GOVERNOR_STATE_DIR="${WORK}/state" \
  KICK_AUDIT_LOG="${WORK}/audit.jsonl" KICK_AGENTS_LOG="${WORK}/kick.log" bash "$SCRIPT" >/dev/null 2>&1
audit="$(cat "${WORK}/audit.jsonl")"
assert_contains "governor pause recorded" '"paused_governor":true' "$audit"
assert_contains "control: operator pause not set" '"paused_operator":false' "$audit"

echo "== output file"
assert_eq "no .tmp file left behind" "" "$(ls "${WORK}/metrics" | grep '\.tmp$' || true)"

echo
echo "Results: ${PASS} passed, ${FAIL} failed"
[ "$FAIL" -eq 0 ]

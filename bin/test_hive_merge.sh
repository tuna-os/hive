#!/usr/bin/env bash
# Tests for bin/hive-merge.sh - the agent merge-request chokepoint.
#
# The script writes a JSON request file that the hive's merge watcher turns
# into a REST merge by the App bot. These tests pin the parts the watcher's
# guards depend on: argument validation, the head SHA being pinned (the F4
# TOCTOU guard rejects a request with an empty expect_sha, so the script must
# either take --expect-sha or resolve it, and must fail loudly when it can do
# neither), the method default and the gh-style shorthands, the ignored
# --admin flag (the hive never admin-bypasses branch protection), the
# update_branch boolean, the agent identity taken from the UID map, and the
# sed-based fallback writer.
#
# Hermetic: the request dir, UID map and token cache are redirected into a temp
# dir, `gh` and `id` are stubs on PATH, and nothing is written under /var/run.
#
# Run: bash bin/test_hive_merge.sh
set -euo pipefail

PASS=0
FAIL=0

SCRIPT="$(cd "$(dirname "$0")" && pwd)/hive-merge.sh"

check() {
  local label="$1" want="$2" got="$3"
  if [ "$want" = "$got" ]; then
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"
    echo "        want: '$want'"
    echo "        got:  '$got'"
    FAIL=$((FAIL + 1))
  fi
}

if ! command -v python3 >/dev/null 2>&1; then
  echo "harness-error: python3 is required"
  exit 1
fi

echo "=== hive-merge.sh tests ==="

TMPDIR_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMPDIR_ROOT"' EXIT

REQ_DIR="$TMPDIR_ROOT/merge-requests"
UID_MAP="$TMPDIR_ROOT/uid-map.json"
TOKEN_FILE="$TMPDIR_ROOT/gh-app-token.cache"
STUBS="$TMPDIR_ROOT/stubs"
GH_LOG="$TMPDIR_ROOT/gh-calls.log"
mkdir -p "$STUBS"

# Copy of the script with test-friendly paths. The UID map and the token cache
# are rewritten to files this harness controls.
MODIFIED_SCRIPT="$TMPDIR_ROOT/hive-merge-test.sh"
sed -e "s|^REQ_DIR=.*|REQ_DIR=\"$REQ_DIR\"|" \
    -e "s|^UID_MAP=.*|UID_MAP=\"$UID_MAP\"|" \
    -e "s|GH_TOKEN_FILE=\"/var/run/hive-metrics/gh-app-token.cache\"|GH_TOKEN_FILE=\"$TOKEN_FILE\"|" \
    "$SCRIPT" > "$MODIFIED_SCRIPT"

# Guard the sed above: if the script is reorganised so a substitution no longer
# applies, the tests would write to /var/run or read the real token cache.
check "REQ_DIR redirected into temp dir" "1" \
  "$(grep -c "^REQ_DIR=\"$REQ_DIR\"" "$MODIFIED_SCRIPT")"
check "UID_MAP redirected into temp dir" "1" \
  "$(grep -c "^  UID_MAP=\"$UID_MAP\"\|^UID_MAP=\"$UID_MAP\"" "$MODIFIED_SCRIPT")"
check "GH_TOKEN_FILE redirected into temp dir" "1" \
  "$(grep -c "GH_TOKEN_FILE=\"$TOKEN_FILE\"" "$MODIFIED_SCRIPT")"
check "no /var/run path is left in the copy" "0" \
  "$(grep -c '/var/run' "$MODIFIED_SCRIPT" || true)"

# gh stub: logs its arguments and the token it was given, answers `pr view`
# with $STUB_GH_SHA, and exits non-zero when $STUB_GH_FAIL is set.
cat > "$STUBS/gh" <<EOF
#!/bin/bash
echo "gh \$* token=\${GH_TOKEN:-}" >> "$GH_LOG"
[ -n "\${STUB_GH_FAIL:-}" ] && exit 1
printf '%s\n' "\${STUB_GH_SHA:-}"
EOF
# id stub: \`id -u\` answers $STUB_UID so the UID-map branch can be reached
# without being root-mapped on the test machine.
cat > "$STUBS/id" <<'EOF'
#!/bin/bash
echo "${STUB_UID:-1000}"
EOF
chmod +x "$STUBS/gh" "$STUBS/id"

# Run the script as the given agent with the stubs first on PATH.
run_script() {
  local agent="$1"; shift
  env PATH="$STUBS:$PATH" HIVE_AGENT="$agent" bash "$MODIFIED_SCRIPT" "$@" 2>"$TMPDIR_ROOT/stderr"
}

run_exit() {
  local agent="$1" rc=0; shift
  run_script "$agent" "$@" >/dev/null 2>&1 || rc=$?
  echo "$rc"
}

find_req() {
  local agent="$1" files
  files=("$REQ_DIR"/${agent}-*.json)
  if [ -f "${files[0]}" ]; then
    echo "${files[0]}"
  fi
}

field() {
  local file="$1" key="$2"
  python3 -c "
import json,sys
d = json.load(open(sys.argv[1]))
v = d.get(sys.argv[2], '<absent>')
print(str(v).lower() if isinstance(v, bool) else v, end='')" "$file" "$key"
}

keys() {
  python3 -c "import json,sys; print(','.join(sorted(json.load(open(sys.argv[1])))))" "$1"
}

reset() {
  rm -rf "$REQ_DIR" "$GH_LOG" "$TOKEN_FILE" "$UID_MAP"
  unset STUB_GH_SHA STUB_GH_FAIL STUB_UID
}

SHA="0123456789abcdef0123456789abcdef01234567"

# --- Section 1: Argument validation ---
echo ""
echo "--- Argument validation ---"
reset

check "no arguments exits 2" "2" "$(run_exit x)"
check "missing --number exits 2" "2" "$(run_exit x --repo o/r --expect-sha "$SHA")"
check "missing --repo exits 2" "2" "$(run_exit x --number 5 --expect-sha "$SHA")"
check "non-numeric --number exits 2" "2" "$(run_exit x --repo o/r --number abc --expect-sha "$SHA")"
check "--number with a suffix exits 2" "2" "$(run_exit x --repo o/r --number 5x --expect-sha "$SHA")"
check "negative --number exits 2" "2" "$(run_exit x --repo o/r --number -5 --expect-sha "$SHA")"
check "empty --number exits 2" "2" "$(run_exit x --repo o/r --number '' --expect-sha "$SHA")"
check "rejected invocations write no request file" "" "$(find_req x)"
check "rejected invocations never call gh" "no" "$([ -f "$GH_LOG" ] && echo yes || echo no)"
check "a valid invocation exits 0" "0" "$(run_exit x --repo o/r --number 5 --expect-sha "$SHA")"
reset

# --- Section 2: Request file ---
echo ""
echo "--- Request file ---"

OUT="$(STUB_UID=1000 run_script reqbot --repo org/myrepo --number 42 --expect-sha "$SHA")"
REQ_FILE="$(find_req reqbot)"
if [ -n "$REQ_FILE" ]; then
  check "request file is <agent>-<digits>.json" "yes" \
    "$(case "$(basename "$REQ_FILE")" in reqbot-[0-9]*.json) echo yes;; *) echo no;; esac)"
  check "request has exactly the documented keys" \
    "agent,expect_sha,method,number,repo,update_branch" "$(keys "$REQ_FILE")"
  check "repo field" "org/myrepo" "$(field "$REQ_FILE" repo)"
  check "number is a JSON integer" "int" \
    "$(python3 -c "import json,sys; print(type(json.load(open(sys.argv[1]))['number']).__name__)" "$REQ_FILE")"
  check "number field" "42" "$(field "$REQ_FILE" number)"
  check "method defaults to squash" "squash" "$(field "$REQ_FILE" method)"
  check "expect_sha is the caller's SHA" "$SHA" "$(field "$REQ_FILE" expect_sha)"
  check "update_branch defaults to false" "false" "$(field "$REQ_FILE" update_branch)"
  check "agent is HIVE_AGENT when the UID is not an agent UID" "reqbot" "$(field "$REQ_FILE" agent)"
else
  echo "  FAIL: request file not created"
  FAIL=$((FAIL + 8))
fi
case "$OUT" in
  *"requested merge of org/myrepo#42 (squash)"*) echo "  PASS: stdout names repo, number and method"; PASS=$((PASS + 1));;
  *) echo "  FAIL: stdout does not name repo, number and method"; echo "        got: $OUT"; FAIL=$((FAIL + 1));;
esac
case "$OUT" in
  *"$REQ_DIR"*".result.json"*) echo "  PASS: stdout names the request and result paths"; PASS=$((PASS + 1));;
  *) echo "  FAIL: stdout does not name the request and result paths"; FAIL=$((FAIL + 1));;
esac
check "an explicit --expect-sha never calls gh" "no" "$([ -f "$GH_LOG" ] && echo yes || echo no)"
reset

# --- Section 3: Method selection ---
echo ""
echo "--- Method selection ---"

method_for() {
  local agent="$1"; shift
  reset
  run_script "$agent" --repo o/r --number 7 --expect-sha "$SHA" "$@" >/dev/null 2>&1 || true
  local f; f="$(find_req "$agent")"
  [ -n "$f" ] && field "$f" method || echo "<no request>"
}

check "--method merge" "merge" "$(method_for m1 --method merge)"
check "--method=rebase" "rebase" "$(method_for m2 --method=rebase)"
check "--squash shorthand" "squash" "$(method_for m3 --squash)"
check "--merge shorthand" "merge" "$(method_for m4 --merge)"
check "--rebase shorthand" "rebase" "$(method_for m5 --rebase)"
check "the last method flag wins" "rebase" "$(method_for m6 --merge --rebase)"
check "--admin is ignored and leaves the default" "squash" "$(method_for m7 --admin)"
check "--admin does not disturb an explicit method" "merge" "$(method_for m8 --admin --merge)"
check "an unknown flag is ignored" "squash" "$(method_for m9 --no-such-flag)"

# --- Section 4: --flag=value forms and aliases ---
echo ""
echo "--- --flag=value forms and aliases ---"
reset

run_script eqbot --repo=org/eq --number=9 --expect-sha="$SHA" --method=merge >/dev/null
REQ_FILE="$(find_req eqbot)"
if [ -n "$REQ_FILE" ]; then
  check "--repo=value" "org/eq" "$(field "$REQ_FILE" repo)"
  check "--number=value" "9" "$(field "$REQ_FILE" number)"
  check "--expect-sha=value" "$SHA" "$(field "$REQ_FILE" expect_sha)"
  check "--method=value" "merge" "$(field "$REQ_FILE" method)"
else
  echo "  FAIL: request file not created"
  FAIL=$((FAIL + 4))
fi
reset

run_script aliasbot --repo o/r --pr 11 --expect-sha "$SHA" >/dev/null
REQ_FILE="$(find_req aliasbot)"
check "--pr is an alias for --number" "11" "$([ -n "$REQ_FILE" ] && field "$REQ_FILE" number)"
reset

run_script aliasbot2 --repo o/r --pr=12 --expect-sha "$SHA" >/dev/null
REQ_FILE="$(find_req aliasbot2)"
check "--pr=value is an alias for --number=value" "12" "$([ -n "$REQ_FILE" ] && field "$REQ_FILE" number)"
reset

# --- Section 5: --update-branch ---
echo ""
echo "--- --update-branch ---"

run_script ubbot --repo o/r --number 3 --expect-sha "$SHA" --update-branch >/dev/null
REQ_FILE="$(find_req ubbot)"
check "--update-branch sets update_branch true" "true" "$([ -n "$REQ_FILE" ] && field "$REQ_FILE" update_branch)"
check "update_branch is a JSON boolean, not a string" "bool" \
  "$([ -n "$REQ_FILE" ] && python3 -c "import json,sys; print(type(json.load(open(sys.argv[1]))['update_branch']).__name__)" "$REQ_FILE")"
reset

# --- Section 6: Head SHA pinning (F4 TOCTOU guard) ---
echo ""
echo "--- Head SHA pinning ---"

# No SHA and no token cache: the script cannot resolve one, and an empty
# expect_sha would be denied by the watcher, so it must fail with exit 3 and
# write nothing.
check "no --expect-sha and no token cache exits 3" "3" "$(run_exit pinbot --repo o/r --number 5)"
check "the unresolved-SHA failure writes no request" "" "$(find_req pinbot)"
check "the unresolved-SHA failure names the token cache" "yes" \
  "$(grep -q "$TOKEN_FILE" "$TMPDIR_ROOT/stderr" && echo yes || echo no)"
check "no token cache means gh is never called" "no" "$([ -f "$GH_LOG" ] && echo yes || echo no)"
reset

# Token cache present and gh answers: the SHA is pinned from gh.
echo "app-token-value" > "$TOKEN_FILE"
OUT="$(STUB_GH_SHA="$SHA" run_script pinbot2 --repo org/r --number 5)"
REQ_FILE="$(find_req pinbot2)"
check "an auto-resolved SHA is written as expect_sha" "$SHA" "$([ -n "$REQ_FILE" ] && field "$REQ_FILE" expect_sha)"
case "$OUT" in
  *"pinned head SHA $SHA for org/r#5"*) echo "  PASS: stdout reports the pinned SHA"; PASS=$((PASS + 1));;
  *) echo "  FAIL: stdout does not report the pinned SHA"; echo "        got: $OUT"; FAIL=$((FAIL + 1));;
esac
check "gh is asked for headRefOid of the right PR and repo" "yes" \
  "$(grep -q 'pr view 5 --repo org/r --json headRefOid' "$GH_LOG" && echo yes || echo no)"
check "gh runs with the token from the cache, not the agent's" "yes" \
  "$(grep -q 'token=app-token-value' "$GH_LOG" && echo yes || echo no)"
reset

# Token cache present but gh answers nothing: still exit 3, still no request.
echo "app-token-value" > "$TOKEN_FILE"
check "gh returning an empty SHA exits 3" "3" \
  "$(STUB_GH_SHA="" run_exit pinbot3 --repo o/r --number 5)"
check "gh returning an empty SHA writes no request" "" "$(find_req pinbot3)"
reset

# gh itself failing must also be exit 3, not an abort under set -e with a
# different status and no message.
echo "app-token-value" > "$TOKEN_FILE"
check "gh failing exits 3" "3" "$(STUB_GH_FAIL=1 run_exit pinbot4 --repo o/r --number 5)"
check "gh failing writes no request" "" "$(find_req pinbot4)"
reset

# An explicit --expect-sha wins over the cache: gh is not consulted even when
# a token cache exists, so a pin the caller chose is never replaced.
echo "app-token-value" > "$TOKEN_FILE"
STUB_GH_SHA="ffffffffffffffffffffffffffffffffffffffff" \
  run_script pinbot5 --repo o/r --number 5 --expect-sha "$SHA" >/dev/null
REQ_FILE="$(find_req pinbot5)"
check "an explicit SHA is not replaced by gh's answer" "$SHA" "$([ -n "$REQ_FILE" ] && field "$REQ_FILE" expect_sha)"
check "an explicit SHA never calls gh" "no" "$([ -f "$GH_LOG" ] && echo yes || echo no)"
reset

# --- Section 7: Agent identity from the UID map ---
echo ""
echo "--- Agent identity ---"

cat > "$UID_MAP" <<'EOF'
{"agents": {"scanner": 2001, "quality": 2002}}
EOF

STUB_UID=2002 run_script envname --repo o/r --number 5 --expect-sha "$SHA" >/dev/null
check "a mapped agent UID overrides HIVE_AGENT" "yes" "$([ -n "$(find_req quality)" ] && echo yes || echo no)"
check "the request is not filed under the env name" "" "$(find_req envname)"
REQ_FILE="$(find_req quality)"
check "the request's agent field is the mapped name" "quality" "$([ -n "$REQ_FILE" ] && field "$REQ_FILE" agent)"
rm -rf "$REQ_DIR"

STUB_UID=2999 run_script envname2 --repo o/r --number 5 --expect-sha "$SHA" >/dev/null
check "an unmapped agent UID keeps HIVE_AGENT" "yes" "$([ -n "$(find_req envname2)" ] && echo yes || echo no)"
rm -rf "$REQ_DIR"

# A UID below 2001 is not an agent UID: the map is not consulted even though it
# lists that number.
cat > "$UID_MAP" <<'EOF'
{"agents": {"root-ish": 1000}}
EOF
STUB_UID=1000 run_script envname3 --repo o/r --number 5 --expect-sha "$SHA" >/dev/null
check "a UID below 2001 never consults the map" "yes" "$([ -n "$(find_req envname3)" ] && echo yes || echo no)"
rm -rf "$REQ_DIR"

# A corrupt map must not abort the merge request: identity falls back to the env.
echo "{not json" > "$UID_MAP"
STUB_UID=2002 run_script envname4 --repo o/r --number 5 --expect-sha "$SHA" >/dev/null 2>&1 || true
check "a corrupt UID map falls back to HIVE_AGENT" "yes" "$([ -n "$(find_req envname4)" ] && echo yes || echo no)"
reset

# With no HIVE_AGENT at all the name is the literal default.
env -u HIVE_AGENT PATH="$STUBS:$PATH" bash "$MODIFIED_SCRIPT" --repo o/r --number 5 --expect-sha "$SHA" >/dev/null 2>&1
check "no HIVE_AGENT falls back to 'agent'" "yes" "$([ -n "$(find_req agent)" ] && echo yes || echo no)"
reset

# --- Section 8: Fallback writer (no python3) ---
echo ""
echo "--- Fallback writer (no python3) ---"

# A PATH holding only what the script needs, with python3 left out, so
# `command -v python3` fails and the sed-based writer runs.
NOPY_BIN="$TMPDIR_ROOT/nopy-bin"
mkdir -p "$NOPY_BIN"
for tool in bash id date mkdir sed cat; do
  if src="$(command -v "$tool" 2>/dev/null)" && [ -x "$src" ]; then
    ln -sf "$src" "$NOPY_BIN/$tool"
  fi
done

(env -i PATH="$NOPY_BIN" HIVE_AGENT=nopybot "$NOPY_BIN/bash" "$MODIFIED_SCRIPT" \
  --repo 'org/re"po' --number 21 --method 'sq"uash' --expect-sha "$SHA" --update-branch >/dev/null 2>&1) || true
REQ_FILE="$(find_req nopybot)"
if [ -n "$REQ_FILE" ]; then
  check "fallback output is valid JSON" "ok" \
    "$(python3 -c "import json,sys; json.load(open(sys.argv[1])); print('ok')" "$REQ_FILE" 2>/dev/null || echo bad)"
  check "fallback writes the same keys as the python writer" \
    "agent,expect_sha,method,number,repo,update_branch" "$(keys "$REQ_FILE")"
  check "fallback escapes quotes in the repo" 'org/re"po' "$(field "$REQ_FILE" repo)"
  check "fallback escapes quotes in the method" 'sq"uash' "$(field "$REQ_FILE" method)"
  check "fallback writes number as an integer" "int" \
    "$(python3 -c "import json,sys; print(type(json.load(open(sys.argv[1]))['number']).__name__)" "$REQ_FILE")"
  check "fallback records expect_sha" "$SHA" "$(field "$REQ_FILE" expect_sha)"
  check "fallback records update_branch true" "true" "$(field "$REQ_FILE" update_branch)"
  check "fallback records the agent" "nopybot" "$(field "$REQ_FILE" agent)"
else
  echo "  FAIL: fallback request file not created"
  FAIL=$((FAIL + 8))
fi
rm -rf "$REQ_DIR"

(env -i PATH="$NOPY_BIN" HIVE_AGENT=nopybot2 "$NOPY_BIN/bash" "$MODIFIED_SCRIPT" \
  --repo o/r --number 22 --expect-sha "$SHA" >/dev/null 2>&1) || true
REQ_FILE="$(find_req nopybot2)"
check "fallback leaves update_branch false when not requested" "false" \
  "$([ -n "$REQ_FILE" ] && field "$REQ_FILE" update_branch)"
reset

echo ""
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]

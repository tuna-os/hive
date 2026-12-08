#!/usr/bin/env bash
# Tests for bin/hive-open-pr.sh — the agent PR-request chokepoint.
#
# The script writes a JSON request file that the hive's watcher turns into a PR
# authored by the App bot. These tests pin the parts that decide what that PR
# looks like: required-argument validation, the head default, the base being
# left EMPTY when omitted (so the hive resolves the target repository's default
# branch — passing "main" to be safe based every PR on main in repos whose
# default branch is not main, kubestellar/hive#4928), JSON escaping of title and
# body, and the flags gh accepts that the script must ignore without breaking.
#
# Hermetic: the request directory and UID map are redirected into a temp dir,
# so nothing is written under /var/run.
#
# Run: bash bin/test_hive_open_pr.sh
set -euo pipefail

PASS=0
FAIL=0

SCRIPT="$(cd "$(dirname "$0")" && pwd)/hive-open-pr.sh"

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

check_exit() {
  local label="$1" want_exit="$2"
  shift 2
  local actual_exit=0
  "$@" >/dev/null 2>&1 || actual_exit=$?
  check "$label" "$want_exit" "$actual_exit"
}

echo "=== hive-open-pr.sh tests ==="

TMPDIR_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMPDIR_ROOT"' EXIT

REQ_DIR="$TMPDIR_ROOT/pr-requests"
NOGIT="$TMPDIR_ROOT/not-a-repo"
mkdir -p "$NOGIT"

# Copy of the script with test-friendly paths: REQ_DIR in the temp dir, and a
# UID map that does not exist so it cannot override HIVE_AGENT.
MODIFIED_SCRIPT="$TMPDIR_ROOT/hive-open-pr-test.sh"
sed -e "s|^REQ_DIR=.*|REQ_DIR=\"$REQ_DIR\"|" \
    -e 's|^UID_MAP=.*|UID_MAP="/nonexistent/uid-map.json"|' \
    "$SCRIPT" > "$MODIFIED_SCRIPT"
chmod +x "$MODIFIED_SCRIPT"

# Guard the sed above: if the script is reorganised so a substitution no longer
# applies, the tests would write to /var/run or read the real UID map.
check "REQ_DIR redirected into temp dir" "1" \
  "$(grep -c "^REQ_DIR=\"$REQ_DIR\"" "$MODIFIED_SCRIPT")"
check "UID_MAP redirected to a missing file" "1" \
  "$(grep -c '^UID_MAP="/nonexistent/uid-map.json"' "$MODIFIED_SCRIPT")"

# Run the script from a directory that is not a git repo, as the given agent.
run_script() {
  local agent="$1"; shift
  (cd "$NOGIT" && env HIVE_AGENT="$agent" bash "$MODIFIED_SCRIPT" "$@" 2>/dev/null)
}

# Read one field of the single request file written for an agent.
field() {
  local file="$1" key="$2"
  python3 -c "import json,sys; print(json.load(open(sys.argv[1]))[sys.argv[2]], end='')" "$file" "$key"
}

# Path of the request file for an agent, empty when none exists.
find_req() {
  local agent="$1" files
  files=("$REQ_DIR"/${agent}-*.json)
  if [ -f "${files[0]}" ]; then
    echo "${files[0]}"
  fi
}

reset_reqs() {
  rm -rf "$REQ_DIR"
}

# --- Section 1: Required argument validation ---
echo ""
echo "--- Required argument validation ---"

check_exit "missing --repo exits 2" 2 \
  bash -c "cd '$NOGIT' && HIVE_AGENT=x bash '$MODIFIED_SCRIPT' --head h --title T"

check_exit "missing --title exits 2" 2 \
  bash -c "cd '$NOGIT' && HIVE_AGENT=x bash '$MODIFIED_SCRIPT' --repo o/r --head h"

check_exit "empty --title exits 2" 2 \
  bash -c "cd '$NOGIT' && HIVE_AGENT=x bash '$MODIFIED_SCRIPT' --repo o/r --head h --title ''"

check_exit "missing --head outside a git repo exits 2" 2 \
  bash -c "cd '$NOGIT' && HIVE_AGENT=x bash '$MODIFIED_SCRIPT' --repo o/r --title T"

check_exit "no arguments exits 2" 2 \
  bash -c "cd '$NOGIT' && HIVE_AGENT=x bash '$MODIFIED_SCRIPT'"

check "rejected invocation writes no request file" "" "$(find_req x)"

# --body is optional: a PR with no body is still requested.
check_exit "missing --body is accepted" 0 \
  bash -c "cd '$NOGIT' && HIVE_AGENT=x bash '$MODIFIED_SCRIPT' --repo o/r --head h --title T"
reset_reqs

# --- Section 2: Successful request file ---
echo ""
echo "--- Successful request file ---"

OUT="$(run_script testbot --repo org/myrepo --head feat/x --base release-1 \
  --title "Test title" --body "Test body")"

REQ_FILE="$(find_req testbot)"
if [ -n "$REQ_FILE" ]; then
  echo "  PASS: request file created, named <agent>-<ns>.json"
  PASS=$((PASS + 1))
  check "JSON repo field" "org/myrepo" "$(field "$REQ_FILE" repo)"
  check "JSON head field" "feat/x" "$(field "$REQ_FILE" head)"
  check "JSON base field" "release-1" "$(field "$REQ_FILE" base)"
  check "JSON title field" "Test title" "$(field "$REQ_FILE" title)"
  check "JSON body field" "Test body" "$(field "$REQ_FILE" body)"
  check "JSON agent field" "testbot" "$(field "$REQ_FILE" agent)"
  check "request has exactly the six documented keys" \
    "agent,base,body,head,repo,title" \
    "$(python3 -c "import json,sys; print(','.join(sorted(json.load(open(sys.argv[1])))))" "$REQ_FILE")"
  case "$(basename "$REQ_FILE")" in
    testbot-[0-9]*.json) echo "  PASS: file name is <agent>-<digits>.json"; PASS=$((PASS + 1));;
    *) echo "  FAIL: unexpected file name $(basename "$REQ_FILE")"; FAIL=$((FAIL + 1));;
  esac
  case "$OUT" in
    *"$REQ_FILE"*) echo "  PASS: stdout names the request path"; PASS=$((PASS + 1));;
    *) echo "  FAIL: stdout does not name the request path"; FAIL=$((FAIL + 1));;
  esac
else
  echo "  FAIL: request file not created"
  FAIL=$((FAIL + 1))
fi
reset_reqs

# --- Section 3: base is left empty when omitted (kubestellar/hive#4928) ---
echo ""
echo "--- Omitted --base stays empty ---"

OUT="$(run_script basebot --repo org/repo --head h --title T --body B)"
REQ_FILE="$(find_req basebot)"
if [ -n "$REQ_FILE" ]; then
  check "omitted --base is an empty string, not main" "" "$(field "$REQ_FILE" base)"
  case "$OUT" in
    *"<repo default branch>"*) echo "  PASS: stdout says the repo default branch is used"; PASS=$((PASS + 1));;
    *) echo "  FAIL: stdout does not mention the repo default branch"; FAIL=$((FAIL + 1));;
  esac
else
  echo "  FAIL: request file not created"
  FAIL=$((FAIL + 2))
fi
reset_reqs

OUT="$(run_script basebot2 --repo org/repo --head h --base trunk --title T --body B)"
REQ_FILE="$(find_req basebot2)"
check "explicit --base is kept" "trunk" "$(field "$REQ_FILE" base)"
case "$OUT" in
  *"-> trunk"*) echo "  PASS: stdout names the explicit base"; PASS=$((PASS + 1));;
  *) echo "  FAIL: stdout does not name the explicit base"; FAIL=$((FAIL + 1));;
esac
reset_reqs

# --- Section 4: --flag=value forms ---
echo ""
echo "--- --flag=value forms ---"

run_script eqbot --repo=org/eq --head=eq-branch --base=eq-base --title="Eq title" --body="Eq body" >/dev/null
REQ_FILE="$(find_req eqbot)"
if [ -n "$REQ_FILE" ]; then
  check "--repo=value" "org/eq" "$(field "$REQ_FILE" repo)"
  check "--head=value" "eq-branch" "$(field "$REQ_FILE" head)"
  check "--base=value" "eq-base" "$(field "$REQ_FILE" base)"
  check "--title=value" "Eq title" "$(field "$REQ_FILE" title)"
  check "--body=value" "Eq body" "$(field "$REQ_FILE" body)"
else
  echo "  FAIL: request file not created"
  FAIL=$((FAIL + 5))
fi
reset_reqs

# A value that itself contains '=' is not truncated.
run_script eqbot2 --repo=org/r --head=h --title="a=b=c" --body="x=y" >/dev/null
REQ_FILE="$(find_req eqbot2)"
check "--title=value keeps later '=' characters" "a=b=c" "$(field "$REQ_FILE" title)"
check "--body=value keeps later '=' characters" "x=y" "$(field "$REQ_FILE" body)"
reset_reqs

# --- Section 5: flags gh accepts that the script ignores ---
echo ""
echo "--- Ignored flags ---"

# Each boolean flag sits directly before a value flag, and the count is odd, so
# a flag that wrongly consumed its neighbour would eat a required argument.
run_script flagbot --draft --repo org/repo --fill --head h --web \
  --title "Still parsed" --no-maintainer-edit --body "Still body" >/dev/null
REQ_FILE="$(find_req flagbot)"
if [ -n "$REQ_FILE" ]; then
  check "boolean gh flags do not swallow the next argument (repo)" "org/repo" "$(field "$REQ_FILE" repo)"
  check "boolean gh flags do not swallow the next argument (title)" "Still parsed" "$(field "$REQ_FILE" title)"
else
  echo "  FAIL: request file not created"
  FAIL=$((FAIL + 2))
fi
reset_reqs

# Flags this script does not know (--issues, --label ...) are dropped, and the
# flags after them are still read.
run_script flagbot2 --issues 12 --label quality --repo org/repo --head h \
  --title "After unknown" --body "After body" >/dev/null
REQ_FILE="$(find_req flagbot2)"
if [ -n "$REQ_FILE" ]; then
  check "unknown flags are skipped, later --repo still read" "org/repo" "$(field "$REQ_FILE" repo)"
  check "unknown flags are skipped, later --title still read" "After unknown" "$(field "$REQ_FILE" title)"
  check "unknown flags never leak into the body" "After body" "$(field "$REQ_FILE" body)"
else
  echo "  FAIL: request file not created"
  FAIL=$((FAIL + 3))
fi
reset_reqs

# --- Section 6: head defaults to the current git branch ---
echo ""
echo "--- Head default ---"

GITDIR="$TMPDIR_ROOT/repo"
mkdir -p "$GITDIR"
git -C "$GITDIR" init -q -b quality/current-branch
git -C "$GITDIR" -c user.name=t -c user.email=t@example.invalid \
  commit -q --allow-empty -m init

(cd "$GITDIR" && env HIVE_AGENT=headbot bash "$MODIFIED_SCRIPT" \
  --repo org/repo --title T --body B >/dev/null 2>&1)
REQ_FILE="$(find_req headbot)"
check "head defaults to the checked-out branch" "quality/current-branch" "$(field "$REQ_FILE" head)"
reset_reqs

(cd "$GITDIR" && env HIVE_AGENT=headbot2 bash "$MODIFIED_SCRIPT" \
  --repo org/repo --head explicit --title T --body B >/dev/null 2>&1)
REQ_FILE="$(find_req headbot2)"
check "explicit --head wins over the current branch" "explicit" "$(field "$REQ_FILE" head)"
reset_reqs

# --- Section 7: agent identity ---
echo ""
echo "--- Agent identity ---"

(cd "$NOGIT" && env -u HIVE_AGENT bash "$MODIFIED_SCRIPT" \
  --repo org/repo --head h --title T --body B >/dev/null 2>&1)
REQ_FILE="$(find_req agent)"
check "HIVE_AGENT unset falls back to 'agent'" "agent" "$(field "$REQ_FILE" agent)"
reset_reqs

# --- Section 8: JSON escaping ---
echo ""
echo "--- JSON escaping ---"

TRICKY_TITLE='say "hi" \ back\slash'
TRICKY_BODY=$'line one\nline "two"\n\ttabbed \\n literal\n- [ ] box\n`code` $HOME $(whoami)\nünïcode ✓'
run_script escbot --repo org/repo --head h --title "$TRICKY_TITLE" --body "$TRICKY_BODY" >/dev/null
REQ_FILE="$(find_req escbot)"
if [ -n "$REQ_FILE" ]; then
  check "title with quotes and backslashes round-trips" "$TRICKY_TITLE" "$(field "$REQ_FILE" title)"
  check "multi-line body with quotes, tabs, shell syntax and unicode round-trips" \
    "$TRICKY_BODY" "$(field "$REQ_FILE" body)"
else
  echo "  FAIL: request file not created"
  FAIL=$((FAIL + 2))
fi
reset_reqs

# A very long body survives intact (PR bodies are routinely several KB).
LONG_BODY="$(python3 -c "print('x' * 20000, end='')")"
run_script longbot --repo org/repo --head h --title T --body "$LONG_BODY" >/dev/null
REQ_FILE="$(find_req longbot)"
check "20 KB body is written whole" "20000" "$(field "$REQ_FILE" body | wc -c | tr -d ' ')"
reset_reqs

# --- Section 9: no-python fallback writer ---
echo ""
echo "--- Fallback writer (no python3) ---"

# A PATH holding only what the script needs, with python3 left out, so
# `command -v python3` fails and the sed-based escaper runs.
NOPY_BIN="$TMPDIR_ROOT/nopy-bin"
mkdir -p "$NOPY_BIN"
for tool in bash git id date mkdir sed cat dirname basename; do
  if src="$(command -v "$tool" 2>/dev/null)" && [ -x "$src" ]; then
    ln -sf "$src" "$NOPY_BIN/$tool"
  fi
done

(cd "$NOGIT" && env -i PATH="$NOPY_BIN" HIVE_AGENT=nopybot "$NOPY_BIN/bash" "$MODIFIED_SCRIPT" \
  --repo org/repo --head h --title 'say "hi" \ there' --body 'a "quoted" b\c' >/dev/null 2>&1)
REQ_FILE="$(find_req nopybot)"
if [ -n "$REQ_FILE" ]; then
  check "fallback output is valid JSON" "ok" \
    "$(python3 -c "import json,sys; json.load(open(sys.argv[1])); print('ok')" "$REQ_FILE" 2>/dev/null || echo bad)"
  check "fallback escapes quotes and backslashes in the title" 'say "hi" \ there' "$(field "$REQ_FILE" title)"
  check "fallback escapes quotes and backslashes in the body" 'a "quoted" b\c' "$(field "$REQ_FILE" body)"
  check "fallback leaves base empty when omitted" "" "$(field "$REQ_FILE" base)"
  check "fallback records the agent" "nopybot" "$(field "$REQ_FILE" agent)"
else
  echo "  FAIL: fallback request file not created"
  FAIL=$((FAIL + 5))
fi
reset_reqs

echo ""
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]

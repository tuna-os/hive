#!/usr/bin/env bash
# Contract tests for bin/notify.sh.
# Run: bash bin/test_notify.sh
#
# notify.sh is the shared notification library sourced by hive scripts. It
# fans one message out to ntfy, Slack and Discord depending on which env vars
# are set. Every call swallows curl failures, so a wrong URL, a dropped header
# or a missing priority prefix reaches nobody and fails nothing; the alert just
# never arrives. Nothing tested it.
#
# `curl` is a stub on PATH that records its arguments, one per line, per call.
# Hermetic: no network, no sleeps.
#
# Doctrine: every positive assertion sits next to a control that must NOT
# match, so a notifier that sends everything everywhere cannot pass.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="${REPO_ROOT}/bin/notify.sh"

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
CALLS="${WORK}/curl-calls.txt"
mkdir -p "${WORK}/stubs"

# Each curl call appends a "CALL" marker then one argument per line.
cat >"${WORK}/stubs/curl" <<STUB
#!/usr/bin/env bash
{ echo "CALL"; printf '%s\n' "\$@"; } >>"${CALLS}"
exit \${CURL_STUB_EXIT:-0}
STUB
chmod +x "${WORK}/stubs/curl"

# Run notify in a clean subshell: none of the three channel vars leak in from
# the caller's environment unless the case sets them.
send() {
  : >"$CALLS"
  (
    unset NTFY_TOPIC NTFY_SERVER SLACK_WEBHOOK DISCORD_WEBHOOK
    export PATH="${WORK}/stubs:${PATH}"
    # shellcheck disable=SC1090
    . "$SCRIPT"
    "$@"
  )
}
call_count() { grep -c '^CALL$' "$CALLS"; }

echo "== no channel configured: curl is never called =="
send notify "T" "B"; rc=$?
assert_eq "returns 0" "0" "$rc"
assert_eq "no curl call" "0" "$(call_count)"

echo "== ntfy =="
send env NTFY_TOPIC=alerts bash -c ". '$SCRIPT'; notify 'Deploy' 'it broke'"
out="$(cat "$CALLS")"
assert_eq "one curl call" "1" "$(call_count)"
assert_contains "posts to the default server and topic" "https://ntfy.sh/alerts" "$out"
assert_contains "title goes in a Title header" "Title: Deploy" "$out"
assert_contains "body is the payload" "it broke" "$out"
assert_not_contains "default priority sends no Priority header" "Priority:" "$out"

send env NTFY_TOPIC=alerts NTFY_SERVER=https://ntfy.example.org bash -c ". '$SCRIPT'; notify 'T' 'B'"
assert_contains "NTFY_SERVER overrides the host" "https://ntfy.example.org/alerts" "$(cat "$CALLS")"
assert_not_contains "override replaces, not appends to, the default host" "ntfy.sh/alerts" "$(cat "$CALLS")"

send env NTFY_TOPIC=alerts bash -c ". '$SCRIPT'; notify 'T' 'B' high"
assert_contains "high priority maps to urgent" "Priority: urgent" "$(cat "$CALLS")"
send env NTFY_TOPIC=alerts bash -c ". '$SCRIPT'; notify 'T' 'B' low"
assert_contains "low priority maps to low" "Priority: low" "$(cat "$CALLS")"
assert_not_contains "low priority is not urgent" "urgent" "$(cat "$CALLS")"

echo "== Slack =="
send env SLACK_WEBHOOK=https://hooks.example/slack bash -c ". '$SCRIPT'; notify 'Build' 'done'"
out="$(cat "$CALLS")"
assert_eq "one curl call" "1" "$(call_count)"
assert_contains "posts to the webhook URL" "https://hooks.example/slack" "$out"
assert_contains "title is bolded with body below" '{"text":"*Build*\ndone"}' "$out"
assert_not_contains "ntfy is not contacted when only Slack is set" "ntfy.sh" "$out"
assert_not_contains "default priority adds no warning prefix" "WARNING" "$out"

send env SLACK_WEBHOOK=https://hooks.example/slack bash -c ". '$SCRIPT'; notify 'Build' 'done' high"
assert_contains "high priority prefixes the title with WARNING" '*WARNING Build*' "$(cat "$CALLS")"

send env SLACK_WEBHOOK=https://hooks.example/slack bash -c ". '$SCRIPT'; notify 'Say \"hi\"' 'a \"quoted\" body'"
out="$(cat "$CALLS")"
assert_contains "double quotes in the title are escaped" 'Say \"hi\"' "$out"
assert_contains "double quotes in the body are escaped" 'a \"quoted\" body' "$out"

echo "== Discord =="
send env DISCORD_WEBHOOK=https://discord.example/api/webhooks/1/tok bash -c ". '$SCRIPT'; notify 'Build' 'done'"
out="$(cat "$CALLS")"
assert_eq "one curl call" "1" "$(call_count)"
assert_contains "posts to the Slack-compatible endpoint of the webhook" "https://discord.example/api/webhooks/1/tok/slack" "$out"
assert_contains "title and body are in the payload" 'Build' "$out"
assert_contains "body is in the payload" 'done' "$out"
assert_not_contains "Slack is not contacted when only Discord is set" "hooks.example" "$out"

send env DISCORD_WEBHOOK=https://discord.example/api/webhooks/1/tok bash -c ". '$SCRIPT'; notify 'Build' 'done' high"
assert_contains "high priority prefixes the title with WARNING" 'WARNING Build' "$(cat "$CALLS")"

echo "== all three channels, one call each =="
send env NTFY_TOPIC=t SLACK_WEBHOOK=https://s.example/h DISCORD_WEBHOOK=https://d.example/h bash -c ". '$SCRIPT'; notify 'T' 'B'"
assert_eq "three curl calls" "3" "$(call_count)"

echo "== failures never propagate =="
send env CURL_STUB_EXIT=7 NTFY_TOPIC=t SLACK_WEBHOOK=https://s.example/h DISCORD_WEBHOOK=https://d.example/h bash -c "set -e; . '$SCRIPT'; notify 'T' 'B'; echo survived" >"${WORK}/survived.txt"; rc=$?
assert_eq "caller under set -e survives a failing curl" "0" "$rc"
assert_eq "caller reached the line after notify" "survived" "$(cat "${WORK}/survived.txt")"
assert_eq "every channel was still attempted" "3" "$(call_count)"

echo "== missing arguments do not crash =="
send env NTFY_TOPIC=t bash -c "set -u; . '$SCRIPT'; notify"; rc=$?
assert_eq "notify with no args returns 0 under set -u" "0" "$rc"
assert_eq "it still sends one call" "1" "$(call_count)"

echo
echo "Passed: $PASS  Failed: $FAIL"
[ "$FAIL" -eq 0 ]

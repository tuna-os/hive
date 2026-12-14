#!/usr/bin/env bash
# Contract test for bin/notify.sh (#346): Slack and Discord payloads must be
# valid JSON for titles/bodies containing quotes, backslashes and newlines, and
# Discord must post to the native webhook URL (no /slack suffix) with `content`.
#
# Run: bash bin/test_notify.sh
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PASS=0
FAIL=0
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() { echo "  FAIL: $1"; FAIL=$((FAIL + 1)); }

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
# Fake curl: record the --data payload and the final URL argument.
cat > "$TMP/bin/curl" <<'FAKE'
#!/usr/bin/env bash
out="$FAKE_CURL_OUT"
while [ $# -gt 0 ]; do
  case "$1" in
    --data) printf '%s' "$2" > "$out.data"; shift 2 ;;
    -H|-X|-d) shift 2 ;;
    *) printf '%s' "$1" > "$out.url"; shift ;;
  esac
done
FAKE
chmod +x "$TMP/bin/curl"

TITLE='he said "hi" C:\temp\new'
BODY=$'line1\nline2 \\n back\\slash "q"'

run() { # $1 = env var name, $2 = webhook url
  rm -f "$TMP/out.data" "$TMP/out.url"
  ( PATH="$TMP/bin:$PATH" FAKE_CURL_OUT="$TMP/out" env "$1=$2" bash -c \
      'source "$0/bin/notify.sh"; notify "$1" "$2"' "$REPO_ROOT" "$TITLE" "$BODY" )
}

echo "slack payload"
run SLACK_WEBHOOK https://example.test/slack-hook
if jq -e --arg t "$TITLE" --arg b "$BODY" '.text == ("*" + $t + "*\n" + $b)' "$TMP/out.data" >/dev/null 2>&1; then
  pass "slack text is valid JSON and round-trips"
else
  fail "slack text invalid or altered: $(cat "$TMP/out.data" 2>/dev/null)"
fi

echo "discord payload"
run DISCORD_WEBHOOK https://example.test/discord-hook
if jq -e --arg t "$TITLE" --arg b "$BODY" '.content == ("**" + $t + "**\n" + $b)' "$TMP/out.data" >/dev/null 2>&1; then
  pass "discord content is valid JSON and round-trips"
else
  fail "discord content invalid or altered: $(cat "$TMP/out.data" 2>/dev/null)"
fi
if [ "$(cat "$TMP/out.url" 2>/dev/null)" = "https://example.test/discord-hook" ]; then
  pass "discord posts to native webhook URL"
else
  fail "discord URL was: $(cat "$TMP/out.url" 2>/dev/null)"
fi

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]

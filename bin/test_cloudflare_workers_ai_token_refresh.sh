#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

cat > "$TMP/cf" <<'PY'
#!/usr/bin/env python3
import json
import os
import sys

if os.environ.get("FAKE_CF_FAIL") == "1":
    sys.exit(7)
print(json.dumps({
    "authenticated": True,
    "authSource": "OAuth token from " + os.environ["FAKE_CF_CREDENTIALS"],
    "accounts": [{"id": "0123456789abcdef0123456789abcdef", "name": "test"}],
}))
PY
chmod +x "$TMP/cf"

cat > "$TMP/credentials.json" <<'JSON'
{"oauth_token":"oauth.fresh-token"}
JSON
chmod 600 "$TMP/credentials.json"

printf '# keep this comment\nOTHER_SETTING=kept\n' > "$TMP/oauth.env"
chmod 600 "$TMP/oauth.env"
output="$(FAKE_CF_CREDENTIALS="$TMP/credentials.json" python3 "$ROOT/bin/cloudflare-workers-ai-token-refresh.py" --config "$TMP/oauth.env" --cf-command "$TMP/cf")"
[[ "$output" == *"Updated Cloudflare Workers AI credentials"* ]]
if grep -q 'oauth.fresh-token' <<< "$output"; then
  echo "OAuth token leaked in refresh output" >&2
  exit 1
fi
python3 - "$TMP/oauth.env" <<'PY'
import os
import stat
import sys

path = sys.argv[1]
with open(path, encoding="utf-8") as config_file:
    text = config_file.read()
assert "CLOUDFLARE_ACCOUNT_ID=0123456789abcdef0123456789abcdef" in text
assert "CLOUDFLARE_API_KEY=oauth.fresh-token" in text
assert "# keep this comment" in text and "OTHER_SETTING=kept" in text
assert stat.S_IMODE(os.stat(path).st_mode) == 0o600
PY

mkdir "$TMP/custom-parent"
chmod 755 "$TMP/custom-parent"
FAKE_CF_CREDENTIALS="$TMP/credentials.json" python3 "$ROOT/bin/cloudflare-workers-ai-token-refresh.py" --config "$TMP/custom-parent/custom.env" --cf-command "$TMP/cf"
python3 - "$TMP/custom-parent" <<'PY'
import os
import stat
import sys

assert stat.S_IMODE(os.stat(sys.argv[1]).st_mode) == 0o755
PY

printf 'CLOUDFLARE_ACCOUNT_ID=0123456789abcdef0123456789abcdef\nCLOUDFLARE_API_TOKEN=durable.token\n' > "$TMP/durable.env"
chmod 600 "$TMP/durable.env"
FAKE_CF_FAIL=1 python3 "$ROOT/bin/cloudflare-workers-ai-token-refresh.py" --config "$TMP/durable.env" --cf-command "$TMP/cf"
grep -q '^CLOUDFLARE_API_KEY=durable.token$' "$TMP/durable.env"

printf 'CLOUDFLARE_ACCOUNT_ID=0123456789abcdef0123456789abcdef\nCLOUDFLARE_API_KEY=old.token\n' > "$TMP/failure.env"
chmod 600 "$TMP/failure.env"
cp "$TMP/failure.env" "$TMP/failure.expected"
if FAKE_CF_FAIL=1 FAKE_CF_CREDENTIALS="$TMP/credentials.json" python3 "$ROOT/bin/cloudflare-workers-ai-token-refresh.py" --config "$TMP/failure.env" --cf-command "$TMP/cf" 2>"$TMP/failure.err"; then
  echo "expected cf failure to be reported" >&2
  exit 1
fi
cmp "$TMP/failure.expected" "$TMP/failure.env"
if grep -q 'old.token' "$TMP/failure.err"; then
  echo "existing token leaked in refresh error" >&2
  exit 1
fi

echo "Cloudflare Workers AI token refresh tests passed"

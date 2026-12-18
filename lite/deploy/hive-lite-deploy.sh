#!/bin/sh
# Deploys whatever is on hive-lite's branch: the plumber's merged fixes and
# anyone's pushes. Builds from its own clone (never a person's worktree),
# restarts every spoke, and rolls back if a spoke does not stay up.
set -eu
REPO=${HIVE_LITE_REPO:-https://github.com/tuna-os/hive}
BRANCH=${HIVE_LITE_BRANCH:-feat/hive-lite}
SPOKES=${HIVE_LITE_SPOKES:-"school reef"}
D=$HOME/.local/share/hive-lite/deploy
BIN=$HOME/.local/bin/hive-lite
mkdir -p "$D"
[ -d "$D/src/.git" ] || git clone -q --branch "$BRANCH" "$REPO" "$D/src"
git -C "$D/src" fetch -q origin "$BRANCH"
new=$(git -C "$D/src" rev-parse "origin/$BRANCH")
cur=$(cat "$D/deployed" 2>/dev/null || true)
[ "$new" = "$cur" ] && exit 0
git -C "$D/src" checkout -q --detach "$new"
# docs, scripts and tests do not change the binary: no restart, so no
# in-flight agent run is cancelled for them
if [ -n "$cur" ] && git -C "$D/src" diff --quiet "$cur" "$new" -- lite ':!lite/*.md' ':!lite/scripts' ':!lite/*_test.go' ':!lite/deploy'; then
	echo "$new" > "$D/deployed"
	echo "deployed $new (no code change, no restart)"
	exit 0
fi
mkdir -p "$HOME/.cache/gotmp"
(cd "$D/src/lite" && GOTMPDIR=$HOME/.cache/gotmp GOWORK=off go build -o "$BIN.new" .)
cp -p "$BIN" "$BIN.prev" 2>/dev/null || true
mv "$BIN.new" "$BIN"
units=$(for s in $SPOKES; do printf 'hive-lite@%s ' "$s"; done)
systemctl --user restart $units
sleep 60
if ! systemctl --user is-active --quiet $units; then
	echo "deploy $new: a spoke did not stay up; rolling back" >&2
	mv "$BIN.prev" "$BIN"
	systemctl --user restart $units
	echo "$new" > "$D/refused" # not retried until the branch moves again
	echo "$new" > "$D/deployed"
	exit 1
fi
echo "$new" > "$D/deployed"
echo "deployed $new"

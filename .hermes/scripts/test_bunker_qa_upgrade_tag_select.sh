#!/bin/bash
# QA-BUNKER-101: exercise the actual host-side detector on local Git histories.
set -euo pipefail
HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh}"
TMPD=$(mktemp -d "${TMPDIR:-/tmp}/qa-bunker-101.XXXXXXXX")
trap 'rm -rf "$TMPD"' EXIT
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
awk '/^detect_upgrade_inputs\(\) \{/ {f=1} f {print} f && /^\}$/ {exit}' "$HARNESS" > "$TMPD/detect.sh"
grep -q '^detect_upgrade_inputs() {' "$TMPD/detect.sh"
source "$TMPD/detect.sh"
repo="$TMPD/repo"
git init -q "$repo"
printf 'module example.invalid/fixture\n' > "$repo/go.mod"
git -C "$repo" add go.mod
git -C "$repo" commit -qm first
git -C "$repo" tag v0.1.0
detect_upgrade_inputs "$repo"
[ "$DETECT_TAG_COUNT" = 1 ] && [ -z "$DETECT_PREV_TAG" ] || { echo 'FAIL single tagged commit must have no previous release'; exit 1; }
git -C "$repo" commit --allow-empty -qm second
git -C "$repo" tag v0.2.0
git -C "$repo" commit --allow-empty -qm third
git -C "$repo" tag v0.3.0
detect_upgrade_inputs "$repo"
[ "$DETECT_PREV_TAG" = v0.2.0 ] || { echo "FAIL exact tag: $DETECT_PREV_TAG"; exit 1; }
git -C "$repo" commit --allow-empty -qm head
detect_upgrade_inputs "$repo"
[ "$DETECT_PREV_TAG" = v0.3.0 ] && [ "$DETECT_PREV_VERSION" = 0.3.0 ] || { echo "FAIL past tag: $DETECT_PREV_TAG"; exit 1; }
echo 'PASS single tag, exact tag, and past newest tag'

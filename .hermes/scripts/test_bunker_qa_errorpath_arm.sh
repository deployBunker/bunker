#!/bin/bash
# QA-BUNKER-097: execute the generated arm's own helpers and dispatch offline.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
HARNESS=${BUNKER_QA_SH:-$ROOT/.hermes/scripts/bunker-qa.sh}
TMPD=$(mktemp -d "${TMPDIR:-/tmp}/qa-bunker-097.XXXXXX")
trap 'rm -rf "$TMPD"' EXIT

# The helpers live in an unquoted heredoc. Undo exactly its dollar/backslash
# escaping, as the generated remote script would. Fail closed on missing slices.
awk '/^ep_is_bunker_cli\(\)/ {f=1} f {print} f && /^# ep_probe/ {exit}' "$HARNESS" > "$TMPD/helpers.raw"
awk '/^  if ep_is_bunker_cli / {f=1} f {print} f && /^  cell chaos-errorpath / {exit}' "$HARNESS" > "$TMPD/arm.raw"
grep -q '^ep_bunker_grade()' "$TMPD/helpers.raw"
grep -q '^  cell chaos-errorpath ' "$TMPD/arm.raw"
sed 's/\\\$/\$/g; s/\\\\/\\/g' "$TMPD/helpers.raw" > "$TMPD/helpers.sh"
sed 's/\\\$/\$/g; s/\\\\/\\/g' "$TMPD/arm.raw" > "$TMPD/arm.sh"
source "$TMPD/helpers.sh"
cd "$ROOT"
mkdir -p "$TMPD/home" "$TMPD/log"
export GOPATH="$(go env GOPATH)" GOCACHE="$(go env GOCACHE)"
export PATH="$(go env GOROOT)/bin:$PATH"
export GOPROXY=off GOFLAGS='-p=4'
export HOME="$TMPD/home"
# Exercise the same Go entrypoint selection used by the generated battery.
awk '/^  # QA-OFF-BY-ONE-15 \(2026-09-17\)/ {f=1} f && /^elif \[ -f pyproject.toml \]/ {exit} f {print}' "$HARNESS" > "$TMPD/select.raw"
sed 's/\\\$/\$/g; s/\\\\/\\/g' "$TMPD/select.raw" > "$TMPD/select.sh"
grep -q 'BIN="go run' "$TMPD/select.sh"
BIN=''
source "$TMPD/select.sh"
[[ "$BIN" == 'go run ./cmd/bunker' ]]
LOGD="$TMPD/log"
EP_DIR="$TMPD/probe"
cell() { printf '%s\t%s\t%s\n' "$1" "$2" "$3"; }
out=$(source "$TMPD/arm.sh")
printf '%s\n' "$out"
if [[ "$out" != *$'chaos-errorpath\tOK\tbunker list --config:'* ]]; then
  cat "$LOGD/ep-build.log" "$LOGD/ep.log" >&2
  exit 1
fi
grep -qF 'load config: unmarshal CLI config ' "$LOGD/ep.log"
grep -qF 'cannot unmarshal' "$LOGD/ep.log"

# Real Cobra outputs must never count as an exercised loader.
for args in '' 'systemd'; do
  "$EP_DIR/app" $args > "$TMPD/help.log" 2>&1
  result=$(ep_bunker_grade 0 "$TMPD/help.log" yes)
  [[ "$result" == UNVERIFIED$'\t'* ]]
done
printf 'panic: deliberate fixture\n' > "$TMPD/case.log"
[[ $(ep_bunker_grade 2 "$TMPD/case.log" yes) == FAIL$'\t'* ]]
printf 'unexpected error\n' > "$TMPD/case.log"
[[ $(ep_bunker_grade 2 "$TMPD/case.log" yes) == FAIL$'\t'* ]]
[[ $(ep_bunker_grade 1 "$TMPD/case.log" no) == UNVERIFIED$'\t'* ]]
[[ $(ep_bunker_grade 124 "$TMPD/case.log" yes) == UNVERIFIED$'\t'* ]]
! ep_is_bunker_cli 'go run ./cmd/other'
echo 'PASS: real CLI loader refusal, help, crash, unexpected exit, timeout, build gap, selection'
# These are daemon-config loader/validation evidence, separate from the CLI
# config loader used above; both must actually execute and pass.
go test ./internal/config/ -run 'TestLoad_InvalidationInvalidValueFailsBeforeListen|TestConfigValidateRejectsBadMode' -count=1

#!/bin/bash
# QA-BUNKER-094 — a red act leg must carry the failing step's stdout into
# ci.log and the real ci-pass detail must name the failing test/package.
#
# The test is hermetic by default. Set BUNKER_QA_CI_LOG to a real non-quiet act
# log to run the same assertions against live evidence. BUNKER_QA_SH can point
# at a historical harness for a RED control: the pre-fix -q arm fails below.
set -uo pipefail

HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh}"
pass=0
fail=0
check() { # <description> <rc: 0 = pass>
  if [ "$2" -eq 0 ]; then
    printf '  ok   %s\n' "$1"
    pass=$((pass + 1))
  else
    printf '  FAIL %s\n' "$1"
    fail=$((fail + 1))
  fi
}
contains() { # <description> <needle> <haystack>
  grep -Fq -- "$2" <<<"$3" >/dev/null 2>&1
  check "$1" "$?"
}

TMPD="${TMPDIR:-/tmp}/qa_bunker_094.$$"
mkdir -p "$TMPD"
trap 'rm -rf "$TMPD"' EXIT

printf 'QA-BUNKER-094: act red-step capture and ci-pass attribution\n\n'

# AC1: every active act command must be non-quiet, and the generated battery
# must redirect BOTH act stdout and stderr into ci.log.
act_commands=$(grep -E '^[[:space:]]*ci_cmd="[^"]*act' "$HARNESS" || true)
[ -n "$act_commands" ]
check "detect_cmds emits an act command" "$?"
if grep -Eq 'act[[:space:]]+(-q|--quiet)([[:space:]]|$)' <<<"$act_commands"; then
  check "act commands do not suppress step output (-q/--quiet)" 1
else
  check "act commands do not suppress step output (-q/--quiet)" 0
fi
grep -Fq 'bash -c "\$QA_CI_CMD" ) >\$LOGD/ci.log 2>&1' "$HARNESS"
check "generated act leg captures stdout+stderr into ci.log" "$?"

# A compact copy of the live red shape. A real act log can replace it through
# BUNKER_QA_CI_LOG; all greps intentionally read the FULL file, never its tail.
CI_LOG="$TMPD/ci.log"
if [ -n "${BUNKER_QA_CI_LOG:-}" ]; then
  cp "$BUNKER_QA_CI_LOG" "$CI_LOG"
else
  cat > "$CI_LOG" <<'EOF'
[QA-BUNKER-094-red-attribution/unit-tests]   | go test ./...
[QA-BUNKER-094-red-attribution/unit-tests]   | --- FAIL: TestQABunker094DeliberatelyRed (0.00s)
[QA-BUNKER-094-red-attribution/unit-tests]   |     attribution_test.go:9: QA_BUNKER_094_RED_MARKER: failing package example.com/qa-bunker-094
[QA-BUNKER-094-red-attribution/unit-tests]   | FAIL
[QA-BUNKER-094-red-attribution/unit-tests]   | FAIL	example.com/qa-bunker-094	0.005s
[QA-BUNKER-094-red-attribution/unit-tests]   | FAIL
[QA-BUNKER-094-red-attribution/unit-tests]   ❌  Failure - Main Deliberately failing unit tests [0.4s]
[QA-BUNKER-094-red-attribution/unit-tests] Error: Job unit-tests failed
EOF
fi

# AC2: the failing identity is present in the complete ci.log. These assertions
# also pin the fixture/live input, so a vacuous ci-pass detail cannot pass.
grep -q -- '--- FAIL: TestQABunker094DeliberatelyRed' "$CI_LOG"
check "full ci.log names the deliberately red test" "$?"
grep -q -- 'QA_BUNKER_094_RED_MARKER' "$CI_LOG"
check "full ci.log retains the failing step stdout marker" "$?"
grep -q -- 'example.com/qa-bunker-094' "$CI_LOG"
check "full ci.log names the failing Go package" "$?"

# Extract and unescape the REAL helper from the generator heredoc.
awk '
  /^act_failure_context\(\) \{/ { f=1 }
  f { print }
  f && /^\}$/ { exit }
' "$HARNESS" > "$TMPD/act-context.raw.sh"
sed 's/\\\$/$/g; s/\\`/`/g' "$TMPD/act-context.raw.sh" > "$TMPD/act-context.sh"
bash -n "$TMPD/act-context.sh"
check "real act_failure_context is extractable and parses" "$?"

# Extract the REAL ci-pass block, not a mirror of its detail wording.
awk '
  /^#QA-CELL:ci-pass:start$/ { f=1; next }
  /^#QA-CELL:ci-pass:end$/ { exit }
  f { print }
' "$HARNESS" > "$TMPD/ci-pass.raw.sh"
sed 's/\\\$/$/g; s/\\`/`/g' "$TMPD/ci-pass.raw.sh" > "$TMPD/ci-pass.sh"
[ -s "$TMPD/ci-pass.sh" ]
check "marked ci-pass block is present" "$?"

# Drive the cell with a red act rc and a passing native suite. The grading stubs
# force the ordinary FAIL arm; attribution itself is the production helper.
cat > "$TMPD/driver.sh" <<'DRIVER'
set -uo pipefail
CELLS="$1"
LOGD="$2"
: > "$CELLS"
source "$LOGD/act-context.sh"
cell() { printf '%s\t%s\t%s\n' "$1" "$2" "$(printf '%s' "$3" | tr '\n\t' '  ')" >> "$CELLS"; }
native_ok() { printf 'ok  \texample.com/qa-bunker-094/native\t0.001s\n'; }
native_cmd=native_ok
ci_rc=1
ACT_WF_COUNT=1
ACT_WF_NAMES=ci.yml
QA_ACT_NOTE=
QA_JQ_PATH=/usr/bin/jq
vacuous_native_suite() { return 1; }
setup_toolcache_race() { return 1; }
act_sandbox_upload_gap() { return 1; }
native_runner_missing() { return 1; }
build_env_failure() { return 1; }
go_suite_env_failure() { return 1; }
ci_only_failure() { return 1; }
source "$LOGD/ci-pass.sh"
DRIVER
bash -n "$TMPD/driver.sh"
check "ci-pass live-block driver parses" "$?"
bash "$TMPD/driver.sh" "$TMPD/cells.tsv" "$TMPD"
check "real ci-pass block executes against the red fixture" "$?"

CI_PASS_LINE=$(grep -E '^ci-pass[[:space:]]+FAIL[[:space:]]' "$TMPD/cells.tsv" || true)
[ -n "$CI_PASS_LINE" ]
check "red act rc keeps ci-pass FAIL" "$?"
# AC3/AC4: the real cell detail, not just the helper output, quotes both names.
contains "ci-pass detail quotes the failing test" \
  'TestQABunker094DeliberatelyRed' "$CI_PASS_LINE"
contains "ci-pass detail quotes the failing package" \
  'example.com/qa-bunker-094' "$CI_PASS_LINE"
contains "ci-pass detail retains act rc attribution" 'act rc=1' "$CI_PASS_LINE"

printf '\nci.log identity lines (full-file grep):\n'
grep -nE -- 'TestQABunker094DeliberatelyRed|QA_BUNKER_094_RED_MARKER|FAIL[[:space:]]+example.com/qa-bunker-094' "$CI_LOG" || true
printf '\nci-pass detail:\n%s\n\n' "$CI_PASS_LINE"
printf 'pass=%s fail=%s\n' "$pass" "$fail"
[ "$fail" -eq 0 ]

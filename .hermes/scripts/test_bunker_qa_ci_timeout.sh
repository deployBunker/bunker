#!/usr/bin/env bash
# QA-BUNKER-133: render the real remote runner and exercise its CI cell offline.
set -eo pipefail
HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh}"
TD=$(mktemp -d "${TMPDIR:-/tmp}/qa133.XXXXXX")
trap 'rm -rf "$TD"' EXIT

# Extract the entire generator, including its heredoc, rather than mirroring it.
awk '/^build_remote_script\(\) \{/ {on=1} on {print} on && /^EOF$/ {end=1; next} on && end && /^\}$/ {exit}' "$HARNESS" > "$TD/generator.sh"
grep -q '^build_remote_script()' "$TD/generator.sh"
bash -n "$TD/generator.sh"
artifact_expectation() { printf none; }
source "$TD/generator.sh"
DETECT_CI_FILES= DETECT_ACT_NOTE=
unset BUNKER_QA_ACT_TIMEOUT
build_remote_script example true true true > "$TD/default.sh"
BUNKER_QA_ACT_TIMEOUT=9876 build_remote_script example true true true > "$TD/custom.sh"
grep -Fxq "QA_ACT_TIMEOUT='7200'" "$TD/default.sh"
grep -Fxq "QA_ACT_TIMEOUT='9876'" "$TD/custom.sh"
grep -Fq 'timeout "$QA_ACT_TIMEOUT" bash -c "$QA_CI_CMD"' "$TD/custom.sh"
if BUNKER_QA_ACT_TIMEOUT='1;false' build_remote_script example true true true > /dev/null 2>&1; then
  echo 'invalid budget accepted' >&2; exit 1
fi

# Run the actual rendered ci-pass block with a simulated timeout; no act or agent.
awk '/^#QA-CELL:ci-pass:start$/ {on=1; next} /^#QA-CELL:ci-pass:end$/ {exit} on {print}' "$TD/custom.sh" > "$TD/cell.sh"
test -s "$TD/cell.sh"
LOGD="$TD" QA_ACT_TIMEOUT=9876 ci_rc=124 ACT_WF_NAMES=ci.yml
cell() { printf '%s\t%s\t%s\n' "$1" "$2" "$3"; }
source "$TD/cell.sh" > "$TD/result"
grep -q $'^ci-pass\tUNVERIFIED\t' "$TD/result"
grep -Fq 'TIMEOUT/cancelled after 9876s (rc=124' "$TD/result"
grep -Fq 'NOT a product verdict' "$TD/result"
if grep -q $'^ci-pass\tFAIL\t' "$TD/result"; then
  echo 'timeout misclassified as product FAIL' >&2; exit 1
fi
printf 'PASS: default and configured budgets rendered; rc=124 is UNVERIFIED timeout\n'

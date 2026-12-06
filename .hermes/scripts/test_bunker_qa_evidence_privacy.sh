#!/usr/bin/env bash
# Regression test: exercise the real writers without contacting a bunker.
set -euo pipefail
script="${BUNKER_QA_TEST_SCRIPT:-$(cd "$(dirname "$0")" && pwd)/bunker-qa.sh}"
evidence=$(mktemp /tmp/bunker-qa-evidence-112-test.XXXXXX)
rm -f -- "$evidence"
bundle="$HOME/.hermes/scratch/qa-112-bundle-$$"
mkdir -p "$HOME/.hermes/scratch"
trap 'rm -f -- "$evidence" "$evidence.agent-test-112.spawn" "$bundle"' EXIT
(umask 000; printf 'fixture\n' > "$bundle")
[ "$(stat -c %a "$bundle")" = 666 ]

# A pre-spawn launch refusal still executes the security sweep and writes evidence.
BUNKER_QA_EVIDENCE="$evidence" bash "$script" launch /nonexistent-qa-112 >/dev/null 2>&1 && exit 1
[ "$(stat -c %a "$bundle")" = 600 ]
[ "$(stat -c %a "$evidence")" = 600 ]

# Source the actual full driver, mock only external IO, and invoke both writers.
EVIDENCE_PATH="$evidence" SCRIPT_PATH="$script" bash -c '
  set -- __privacy_test
  source "$SCRIPT_PATH" >/dev/null
  EVIDENCE="$EVIDENCE_PATH"
  timeout() { if [ "$2" = bunker ]; then printf "Agent created: test-112\nAPI Key: synthetic-secret\n"; else return 0; fi; }
  qa_write_agent_lock() { return 0; }
  repo=/nonexistent
  spawn_agent >/dev/null
  qa_run_summary "$EVIDENCE" || :
  [ "$(stat -c %a "$EVIDENCE.agent-test-112.spawn")" = 600 ]
  ! grep -q synthetic-secret "$EVIDENCE.agent-test-112.spawn"
'

# Check the requested host-wide recent-file acceptance while both writers' files exist.
recent_unsafe=$(find /tmp -maxdepth 1 -name 'bunker-qa-evidence*' -newermt '-15 minutes' ! -perm 600 | wc -l)
printf 'recent evidence files not mode 600: %s\n' "$recent_unsafe"

# Existing unsafe evidence must be refused before truncation, even under umask 077.
rm -f -- "$evidence"
(umask 000; printf 'retain\n' > "$evidence")
BUNKER_QA_EVIDENCE="$evidence" bash "$script" launch /nonexistent-qa-112 >/dev/null 2>&1 && exit 1
[ "$(stat -c %a "$evidence")" = 666 ]
[ "$(< "$evidence")" = retain ]
printf 'PASS: evidence privacy regression\n'

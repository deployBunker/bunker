#!/usr/bin/env bash
# OPS-009 read-order fixture: locks the acceptance gate's dual-key read order
# in BOTH directions.
#
# The gate reads `acceptance` (canon) FIRST and falls back to
# `acceptance_criteria` (legacy) only when canon is absent. This fixture
# proves the graded verdict follows the canon text, not the legacy text:
#
#   payload A: canon = clean criterion (names a tracked script),
#              legacy = criterion naming a nonexistent path (gate rejects it)
#              -> PASS   (the gate graded the canon text)
#   payload B: the same two texts swapped between the keys
#              -> REJECT (the canon text is now the bad one)
#
# Exit 0 only if both directions held.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ACCEPTANCE_GATE="${ACCEPTANCE_GATE:-$HOME/.hermes/scripts/acceptance_gate.py}"

if [ ! -f "$ACCEPTANCE_GATE" ]; then
    echo "FAIL: acceptance gate not found at $ACCEPTANCE_GATE" >&2
    exit 2
fi

# The clean criterion must name a real, tracked script (verify first).
CLEAN_SCRIPT="scripts/agent-residue-census.sh"
if ! git -C "$REPO_ROOT" ls-files --error-unmatch "$CLEAN_SCRIPT" >/dev/null 2>&1; then
    echo "FAIL: fixture anchor script $CLEAN_SCRIPT is not tracked in the repo" >&2
    exit 2
fi

TMPDIR_FIXTURE="$(mktemp -d)"
trap 'rm -rf "$TMPDIR_FIXTURE"' EXIT

PAYLOAD_A="$TMPDIR_FIXTURE/payload_a.json"
PAYLOAD_B="$TMPDIR_FIXTURE/payload_b.json"

CLEAN_TEXT="Run bash scripts/agent-residue-census.sh --help and expect the script to print its usage JSON and exit 0."
BAD_TEXT="Run bash scripts/nonexistent-probe-zzz.sh --help and expect the probe binary to resolve and exit 0."

# Payload A: canon clean, legacy bad.
printf '{"acceptance": %s, "acceptance_criteria": %s}\n' \
    "$(printf '%s' "$CLEAN_TEXT" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))')" \
    "$(printf '%s' "$BAD_TEXT" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))')" \
    > "$PAYLOAD_A"

# Payload B: the same two texts swapped between the keys.
printf '{"acceptance": %s, "acceptance_criteria": %s}\n' \
    "$(printf '%s' "$BAD_TEXT" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))')" \
    "$(printf '%s' "$CLEAN_TEXT" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))')" \
    > "$PAYLOAD_B"

rc=0

# Direction 1: canon graded. Clean canon + bad legacy must PASS (legacy ignored).
if python3 "$ACCEPTANCE_GATE" validate "$REPO_ROOT" "$PAYLOAD_A" >/dev/null; then
    echo "direction canon-graded: PASS"
else
    echo "direction canon-graded: FAIL (clean canon was REJECTed - gate no longer reads canon first)"
    rc=1
fi

# Direction 2: legacy ignored. Bad canon + clean legacy must REJECT.
if python3 "$ACCEPTANCE_GATE" validate "$REPO_ROOT" "$PAYLOAD_B" >/dev/null 2>&1; then
    echo "direction legacy-ignored: FAIL (bad canon was PASSed - gate fell back to legacy text)"
    rc=1
else
    echo "direction legacy-ignored: REJECT"
fi

exit "$rc"

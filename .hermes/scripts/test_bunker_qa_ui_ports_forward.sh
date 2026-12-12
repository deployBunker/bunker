#!/usr/bin/env bash
# QA-BUNKER-098: exercise the real generator without an agent or network.
set -euo pipefail
HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh}"
TMPD=$(mktemp -d "${TMPDIR:-/tmp}/qa098.XXXXXX")
trap 'rm -rf "$TMPD"' EXIT
DEFAULT='3000 5173 8000 8080 8081 8766 8767 9000'

check_render() {
  local label="$1" expected="$2" mode="$3" line actual
  if [ "$mode" = unset ]; then
    env -u BUNKER_QA_UI_PORTS bash "$HARNESS" __gen-remote fixture > "$TMPD/generated"
  else
    BUNKER_QA_UI_PORTS="$expected" bash "$HARNESS" __gen-remote fixture > "$TMPD/generated"
  fi
  bash -n "$TMPD/generated"
  line=$(grep '^BUNKER_QA_UI_PORTS=' "$TMPD/generated")
  [ -n "$line" ] || { echo "missing preamble for $label" >&2; return 1; }
  # Execute only the assignment, never the generated battery.
  actual=$(env -u BUNKER_QA_UI_PORTS bash -c "$line"' ; printf %s "$BUNKER_QA_UI_PORTS"')
  [ "$actual" = "$expected" ] || { printf '%s: expected [%s], got [%s]\n' "$label" "$expected" "$actual" >&2; return 1; }
  grep -Fq 'UI_PORTS="${BUNKER_QA_UI_PORTS}"' "$TMPD/generated"
  grep -Fq 'port $UI_HIT; probed ports [$UI_PORTS]' "$TMPD/generated"
  printf 'ok %s: [%s]\n' "$label" "$actual"
}

check_render single 9090 set
check_render default "$DEFAULT" unset
check_render spaced '9090 8080  3000' set
# The preamble must not execute shell metacharacters supplied by a caller.
check_render quoting '9090 $(false) '\'' 8080' set

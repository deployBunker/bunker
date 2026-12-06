#!/usr/bin/env bash
# QA-BUNKER-103 — post-destroy residue census over the four sources.
#
# Usage: agent-residue-census.sh <agent_id> [username] [home_root]
#
# Sources checked:
#   1. passwd entry        getent passwd <username>
#   2. home directory      <home_root>/<username> exists (any content)
#   3. registry record     agent id still listed (harness injects the list it
#                          already fetched via BUNKER_CENSUS_REGISTRY_LIST;
#                          standalone falls back to `bunker list`, and an
#                          unobservable list counts as residue only with
#                          BUNKER_CENSUS_STRICT=1)
#   4. per-agent run dir   /run/bunker/<agent_id> exists
#                          (BUNKER_RUN_ROOT overrides for tests)
#
# Output: exactly one JSON line on stdout:
#   {"agent_id":"..","username":"..","residue":[..],"clean":true|false,"ts":".."}
# Exit: 0 clean, 1 residue found, 2 usage error.
#
# The QA harness's destroy-verify cell runs this after a clean destroy and
# emits a FAIL evidence row on any residue (QA-BUNKER-103: a destroy that
# leaves ANY of the four sources behind is never a success row).
set -u

id="${1:-}"
username="${2:-bunker-$id}"
home_root="${3:-${BUNKER_HOME_ROOT:-/home}}"
run_root="${BUNKER_RUN_ROOT:-/run/bunker}"

if [ -z "$id" ]; then
  echo '{"error":"usage: agent-residue-census.sh <agent_id> [username] [home_root]"}'
  exit 2
fi

residue=()

# 1. passwd entry
if command -v getent >/dev/null 2>&1; then
  if getent passwd "$username" >/dev/null 2>&1; then
    residue+=("passwd entry still exists: $username")
  fi
else
  residue+=("passwd lookup unobservable: getent missing")
fi

# 2. home directory
if [ -e "$home_root/$username" ]; then
  residue+=("home still exists: $home_root/$username")
fi

# 3. registry record
reg_observable=0
if [ -n "${BUNKER_CENSUS_REGISTRY_LIST:-}" ]; then
  reg_observable=1
  if printf '%s' "$BUNKER_CENSUS_REGISTRY_LIST" | grep -qF -- "$id"; then
    residue+=("registry record still exists: $id")
  fi
elif command -v bunker >/dev/null 2>&1; then
  reg_observable=1
  lst=$(timeout 10 bunker list 2>/dev/null) || reg_observable=0
  if [ "$reg_observable" -eq 1 ] && printf '%s' "$lst" | grep -qF -- "$id"; then
    residue+=("registry record still exists: $id")
  fi
fi
if [ "$reg_observable" -eq 0 ] && [ "${BUNKER_CENSUS_STRICT:-0}" = "1" ]; then
  residue+=("registry unobservable (no bunker CLI / list failed)")
fi

# 4. per-agent run dir
if [ -e "$run_root/$id" ]; then
  residue+=("run dir still exists: $run_root/$id")
fi

ts=$(date -u +%FT%TZ)
if [ "${#residue[@]}" -eq 0 ]; then
  printf '{"agent_id":"%s","username":"%s","residue":[],"clean":true,"ts":"%s"}\n' "$id" "$username" "$ts"
  exit 0
fi

json_residue=$(printf '%s\n' "${residue[@]}" | sed 's/"/\\"/g' | sed 's/^/"/;s/$/"/' | paste -sd, -)
printf '{"agent_id":"%s","username":"%s","residue":[%s],"clean":false,"ts":"%s"}\n' "$id" "$username" "$json_residue" "$ts"
exit 1

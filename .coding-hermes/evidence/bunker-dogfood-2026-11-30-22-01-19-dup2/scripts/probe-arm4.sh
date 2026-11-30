#!/usr/bin/env bash
# Arm 4: prove the env file is the ONLY copy of an agent's persistent env —
# deleting it (exactly what a tmpfs clear leaves behind) drops the variable
# while the agent keeps running and nothing in the CLI reports the loss.
set -u
BIN=~/.hermes/cache/scratch/bunker-dogfood-20261130-220119/tip1d74/bunker
SRV=bunker-drs-01
AG=df31env-vol-1850
OUT=~/.hermes/cache/scratch/bunker-dogfood-20261130-220119/dup2-env/arm4
mkdir -p "$OUT"
LOG="$OUT/arm4.log"
: > "$LOG"

run() {
  local label="$1"; shift
  local t0 t1 rc
  t0=$(date +%s.%N)
  "$@" >"$OUT/$label.out" 2>"$OUT/$label.err"
  rc=$?
  t1=$(date +%s.%N)
  echo "=== $label rc=$rc wall=$(awk -v a="$t0" -v b="$t1" 'BEGIN{printf "%.2f", b-a}')s" >> "$LOG"
  echo "--- stdout:" >> "$LOG"; head -12 "$OUT/$label.out" | sed -e 's/API Key: <REDACTED-agent-api-key>
  echo "--- stderr:" >> "$LOG"; head -6 "$OUT/$label.err" >> "$LOG"
  echo >> "$LOG"
}

run 01-spawn "$BIN" spawn "$AG" --server "$SRV" --preset open --ttl 10m
run 02-env-set "$BIN" env set "$AG" SUPABASE_URL=https://scratch.example/app --server "$SRV"
run 03-exec-before "$BIN" exec "$AG" --server "$SRV" -- sh -c 'echo before=[${SUPABASE_URL:-<UNSET>}]'
run 04-list-before "$BIN" env list "$AG" --server "$SRV"
run 05-clear-volatile-store "$BIN" exec "$AG" --server "$SRV" -- rm -f /run/bunker/"$AG"/env
run 06-exec-after "$BIN" exec "$AG" --server "$SRV" -- sh -c 'echo after=[${SUPABASE_URL:-<UNSET>}]'
run 07-list-after "$BIN" env list "$AG" --server "$SRV"
run 08-get-after "$BIN" env get "$AG" SUPABASE_URL --server "$SRV"
run 09-info-still-running "$BIN" info "$AG" --server "$SRV"
run 10-destroy "$BIN" destroy "$AG" --server "$SRV" --force
echo "ARM4 COMPLETE" >> "$LOG"

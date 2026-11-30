#!/usr/bin/env bash
# Confirm arm at the CURRENT tip 1d742f0c (delivery 2): the env surface still
# behaves as measured on the 3876678 build, on a binary built from HEAD.
set -u
BIN=~/.hermes/cache/scratch/bunker-dogfood-20261130-220119/tip1d74/bunker
SRV=bunker-drs-01
AG=df31env-tip-1840
OUT=~/.hermes/cache/scratch/bunker-dogfood-20261130-220119/dup2-env/arm3
mkdir -p "$OUT"
LOG="$OUT/arm3.log"
: > "$LOG"
sha256sum "$BIN" > "$OUT/binary.sha256"
cat "$OUT/binary.sha256" >> "$LOG"

run() {
  local label="$1"; shift
  local t0 t1 rc
  t0=$(date +%s.%N)
  "$@" >"$OUT/$label.out" 2>"$OUT/$label.err"
  rc=$?
  t1=$(date +%s.%N)
  echo "=== $label rc=$rc wall=$(awk -v a="$t0" -v b="$t1" 'BEGIN{printf "%.2f", b-a}')s" >> "$LOG"
  echo "--- stdout:" >> "$LOG"; head -20 "$OUT/$label.out" | sed -e 's/API Key: <REDACTED-agent-api-key>
  echo "--- stderr:" >> "$LOG"; head -6 "$OUT/$label.err" >> "$LOG"
  echo >> "$LOG"
}

run 01-spawn "$BIN" spawn "$AG" --server "$SRV" --preset open --ttl 10m
run 02-env-set "$BIN" env set "$AG" APP_ENV=staging --server "$SRV"
run 03-exec "$BIN" exec "$AG" --server "$SRV" -- printenv APP_ENV
run 04-env-get "$BIN" env get "$AG" APP_ENV --server "$SRV"
run 05-stat-envfile "$BIN" exec "$AG" --server "$SRV" -- stat -c '%a %U:%G' /run/bunker/"$AG"/env
run 06-destroy "$BIN" destroy "$AG" --server "$SRV" --force
run 07-list-after "$BIN" list --server "$SRV"
echo "ARM3 COMPLETE" >> "$LOG"

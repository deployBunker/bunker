#!/usr/bin/env bash
# Dogfood arm 2 (delivery 2, tick bunker-dogfood-2026-11-30-22-01-19):
# cross-tenant readability of the persistent env file (/run/bunker/<id>/env),
# plus the tmpfs question behind the CLI's "persists until destroyed" claim.
set -u
BIN=~/.hermes/cache/scratch/bunker-dogfood-20261130-220119/bunker
SRV=bunker-drs-01
A=df31env-a-1830
B=df31env-b-1830
OUT=~/.hermes/cache/scratch/bunker-dogfood-20261130-220119/dup2-env/arm2
mkdir -p "$OUT"
LOG="$OUT/arm2.log"
: > "$LOG"

run() {
  local label="$1"; shift
  local t0 t1 rc
  t0=$(date +%s.%N)
  "$@" >"$OUT/$label.out" 2>"$OUT/$label.err"
  rc=$?
  t1=$(date +%s.%N)
  echo "=== $label rc=$rc wall=$(awk -v a="$t0" -v b="$t1" 'BEGIN{printf "%.2f", b-a}')s" >> "$LOG"
  echo "--- stdout:" >> "$LOG"; head -30 "$OUT/$label.out" >> "$LOG"
  echo "--- stderr:" >> "$LOG"; head -12 "$OUT/$label.err" >> "$LOG"
  echo >> "$LOG"
}

run 01-spawn-a "$BIN" spawn "$A" --server "$SRV" --preset open --ttl 15m
run 02-spawn-b "$BIN" spawn "$B" --server "$SRV" --preset open --ttl 15m
run 03-set-secret-in-b "$BIN" env set "$B" DATABASE_URL=postgres://user:<REDACTED-scratch-secret>@db.local/app --server "$SRV"
# what the host filesystem actually exposes, as seen from AGENT A's own user
run 04-a-stat-run-bunker "$BIN" exec "$A" --server "$SRV" -- stat -c '%a %U:%G %n' /run/bunker /run/bunker/"$B" /run/bunker/"$B"/env
run 05-a-ls-run-bunker "$BIN" exec "$A" --server "$SRV" -- ls -la /run/bunker
run 06-a-read-b-env "$BIN" exec "$A" --server "$SRV" -- cat /run/bunker/"$B"/env
run 07-a-read-b-env-exitcode "$BIN" exec "$A" --server "$SRV" -- sh -c "cat /run/bunker/$B/env >/dev/null 2>&1; echo readable_rc=\$?"
run 08-run-fs-type "$BIN" exec "$A" --server "$SRV" -- sh -c 'stat -f -c %T /run; df -T /run | tail -1'
run 09-stop-b "$BIN" stop "$B" --server "$SRV"
run 10-start-b "$BIN" start "$B" --server "$SRV"
run 11-b-env-after-stopstart "$BIN" env get "$B" DATABASE_URL --server "$SRV"
run 12-destroy-b "$BIN" destroy "$B" --server "$SRV" --force
run 13-destroy-a "$BIN" destroy "$A" --server "$SRV" --force
run 14-list-after "$BIN" list --server "$SRV"
echo "ARM2 COMPLETE" >> "$LOG"

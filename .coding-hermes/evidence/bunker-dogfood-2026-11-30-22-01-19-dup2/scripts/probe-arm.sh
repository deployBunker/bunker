#!/usr/bin/env bash
# Dogfood arm (delivery 2 of tick bunker-dogfood-2026-11-30-22-01-19):
# documented promise of `bunker env` — the env file is sourced at the start of
# every `bunker exec` / `exec --script` / `run --detach` and persists "until the
# agent itself is destroyed". Read-only on the product; the only agent touched is
# the one this script spawns and destroys.
set -u
BIN=~/.hermes/cache/scratch/bunker-dogfood-20261130-220119/bunker
SRV=bunker-drs-01
AGENT=df31env-1810
OUT=~/.hermes/cache/scratch/bunker-dogfood-20261130-220119/dup2-env
mkdir -p "$OUT"
LOG="$OUT/env-arm.log"
: > "$LOG"

run() {  # run <label> <cmd...>
  local label="$1"; shift
  local t0 t1 rc
  t0=$(date +%s.%N)
  "$@" >"$OUT/$label.out" 2>"$OUT/$label.err"
  rc=$?
  t1=$(date +%s.%N)
  echo "=== $label rc=$rc wall=$(awk -v a="$t0" -v b="$t1" 'BEGIN{printf "%.2f", b-a}')s" >> "$LOG"
  echo "--- stdout:" >> "$LOG"; sed -e 's/[A-Za-z0-9_-]\{20,\}\.[A-Za-z0-9_-]\{10,\}/<REDACTED-TOKEN>/g' "$OUT/$label.out" | head -25 >> "$LOG"
  echo "--- stderr:" >> "$LOG"; sed -e 's/[A-Za-z0-9_-]\{20,\}\.[A-Za-z0-9_-]\{10,\}/<REDACTED-TOKEN>/g' "$OUT/$label.err" | head -15 >> "$LOG"
  echo >> "$LOG"
}

run 01-spawn "$BIN" spawn "$AGENT" --server "$SRV" --preset open --ttl 20m
run 02-env-set "$BIN" env set "$AGENT" DATABASE_URL=postgres://db.local/app --server "$SRV"
run 03-env-get "$BIN" env get "$AGENT" DATABASE_URL --server "$SRV"
run 04-env-list "$BIN" env list "$AGENT" --server "$SRV"
run 05-exec-printenv "$BIN" exec "$AGENT" --server "$SRV" -- printenv DATABASE_URL
run 06-exec-list-script "$BIN" exec "$AGENT" --server "$SRV" -- sh -lc 'env | grep -c "^DATABASE_URL="'
cat > "$OUT/probe.sh" <<'EOS'
#!/bin/sh
echo "script sees DATABASE_URL=${DATABASE_URL:-<UNSET>}"
EOS
chmod +x "$OUT/probe.sh"
run 07-exec-script "$BIN" exec --script "$OUT/probe.sh" "$AGENT" --server "$SRV"
run 08-run-sync-printenv "$BIN" run "$AGENT" --server "$SRV" -- printenv DATABASE_URL
run 09-restart "$BIN" restart "$AGENT" --server "$SRV"
sleep 3
run 10-exec-after-restart "$BIN" exec "$AGENT" --server "$SRV" -- printenv DATABASE_URL
run 11-info "$BIN" info "$AGENT" --server "$SRV"
run 12-destroy "$BIN" destroy "$AGENT" --server "$SRV" --force
run 13-list-after "$BIN" list --server "$SRV"
echo "ARM COMPLETE" >> "$LOG"

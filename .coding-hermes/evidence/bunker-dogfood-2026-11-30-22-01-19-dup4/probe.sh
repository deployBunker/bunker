#!/usr/bin/env bash
# Delivery-4 of tick bunker-dogfood-2026-11-30-22-01-19: re-run of delivery 3's
# UNVERIFIED clause — the TLS TOFU pair (connect without --tls must be refused
# loudly; with --tls self-signed the pin must be stored).
# Target correction: delivery 3's host (hermes-fleet-05, 100.74.27.22:10001) was
# and remains unreachable at probe time (curl rc=28 timeout 2026-11-30T23:38Z).
# The corrected target is bunker-md-01 (https://100.79.98.66:10001), verified
# answering TLS (curl 404, ssl_verify_result=18 self-signed). Token is read from
# the real ~/.bunker/config.yaml at runtime — not minted, not printed.
set -u
SCRATCH=/home/kara/.hermes/cache/scratch/df-connect-dup4
export HOME=$SCRATCH/home
HOME_S=$SCRATCH/home
RMV="config.yaml"
rm -f "$SCRATCH/home/.config/bunker/$RMV" "$SCRATCH/home/.bunker/$RMV"
BIN=$SCRATCH/bunker
mkdir -p "$HOME_S" && mkdir -p "$HOME_S" || true
rm -f "$HOME_S/.config/bunker/config.yaml" "$HOME_S/.bunker/config.yaml"
LOG=$SCRATCH/arms4.log
: > "$LOG"

redact() { sed -e 's/[0-9a-f]\{40,64\}/<REDACTED-TOKEN-OR-PIN>/g'; }
say() { echo "[$(date -u +%FT%TZ)] $*" | tee -a "$LOG"; }

TOKEN=$(awk '/  bunker-md-01:/{inblk=1; next} inblk && /token:/{print $2; exit}' /home/kara/.bunker/config.yaml)
if [ -z "${TOKEN:-}" ]; then say "FATAL: token resolution failed"; exit 2; fi
say "target: https://100.79.98.66:10001 (bunker-md-01), token resolved: yes"

# ARM 3a — self-signed target WITHOUT --tls: expect loud refusal, no registration.
say "== ARM3a: https self-signed WITHOUT --tls (expect loud refusal) =="
/usr/bin/time -f 'arm3a-notls time=%e sec, rss=%M KB, rc=%x wait=%w' \
  "$BIN" connect --name df-md01a https://100.79.98.66:10001 --token "$TOKEN" 2>&1 | redact | tee -a "$LOG"
say "ARM3a rc=${PIPESTATUS[0]}"
say "ARM3a entry in scratch configs: $(grep -c 'df-md01a' "$HOME_S/.config/bunker/config.yaml" "$HOME_S/.bunker/config.yaml" 2>/dev/null | paste -sd, -)"

# ARM 3b — --tls self-signed: expect success + fingerprint pin stored.
say "== ARM3b: connect --tls self-signed (expect connect + pin stored) =="
/usr/bin/time -f 'arm3b-tls time=%e sec, rss=%M KB, rc=%x wait=%w' \
  "$BIN" connect --tls self-signed --name df-md01b https://100.79.98.66:10001 --token "$TOKEN" 2>&1 | redact | tee -a "$LOG"
say "ARM3b rc=${PIPESTATUS[0]}"
say "ARM3b scratch config read-back (redacted):"
grep -n 'df-md01b' -A7 "$HOME_S/.config/bunker/config.yaml" 2>/dev/null | redact | tee -a "$LOG"
say "== done =="

#!/usr/bin/env bash
# Dogfood arm: bunker connect SERVER_URL — the first-mile onboarding verb
# (README "Connect" section). Runs entirely in a scratch HOME; reuses the
# existing tokens from the real ~/.bunker/config.yaml (nothing is minted).
set -u
SCRATCH=/home/kara/.hermes/cache/scratch/df-connect
HOME_S=$SCRATCH/home
BIN=$SCRATCH/bunker
mkdir -p "$HOME_S"
LOG=$SCRATCH/arms.log
: > "$LOG"

redact() { sed -e 's/--token [^ ]*/--token <REDACTED>/g' -e 's/\(token[^ ]*\)/\1/g'; }

token_for() {
  # extract the token for $1's server entry from the real config
  awk -v srv="$1" '
    /^[ ]+[A-Za-z][A-Za-z0-9._-]*:$/ {
      k=$1; gsub(/[: ]/,"",k); inblk=(k==srv); next
    }
    inblk && /token:/ {
      t=$NF; gsub(/["'"'"']/,"",t); print t; exit
    }' ~/.bunker/config.yaml
}

say() { echo "[$(date -u +%FT%TZ)] $*" | tee -a "$LOG"; }

MVP=$(token_for bunker-mvp)
F05=$(token_for hermes-fleet-05)
if [ -z "${MVP:-}" ] || [ -z "${F05:-}" ]; then say "FATAL: token resolution failed (mvp/f05)"; exit 2; fi

# ARM 1 — happy path, plain HTTP: connect to bunker-mvp, then use it.
say "== ARM1: connect bunker-mvp (plain HTTP), happy path =="
export HOME="$HOME_S"
/usr/bin/time -f 'arm1-connect time=%e sec, rss=%M KB, rc=%x wait=%w' \
  "$BIN" connect --name df-mvp http://100.115.67.116:18080 --token "$MVP" 2>&1 | sed 's/token:[^ ]*/token:<REDACTED>/' | tee -a "$LOG"
rc1=${PIPESTATUS[0]}; say "ARM1 connect rc=$rc1"
/usr/bin/time -f 'arm1-status time=%e sec, rss=%M KB, rc=%x wait=%w' \
  "$BIN" status 2>&1 | head -12 | tee -a "$LOG"
say "ARM1 status rc=${PIPESTATUS[0]}"
say "ARM1 scratch config written: $(test -f "$HOME_S/.bunker/config.yaml" && echo yes || echo NO)"
grep -n 'name: df-mvp\|active_server' "$HOME_S/.bunker/config.yaml" 2>/dev/null | sed 's/token:.*/token: <REDACTED>/' | tee -a "$LOG"

# ARM 2 — negative control: wrong token must fail loudly.
say "== ARM2: connect with a WRONG token (expect loud 401, no registration) =="
/usr/bin/time -f 'arm2-badtok time=%e sec, rss=%M KB, rc=%x wait=%w' \
  "$BIN" connect --name df-badtok http://100.115.67.116:18080 --token deadbeef-wrongtoken 2>&1 | tee -a "$LOG"
say "ARM2 rc=${PIPESTATUS[0]}"
say "ARM2 entry in scratch config: $(grep -c 'df-badtok' "$HOME_S/.bunker/config.yaml" 2>/dev/null || echo 0)"

# ARM 3 — documented TLS pin (TOFU) flow against hermes-fleet-05 (self-signed):
#   no --tls flag -> must be refused loudly; then --tls self-signed -> pin stored.
say "== ARM3a: https self-signed WITHOUT --tls (expect loud refusal) =="
/usr/bin/time -f 'arm3a-notls time=%e sec, rss=%M KB, rc=%x wait=%w' \
  "$BIN" connect --name df-f05a https://100.74.27.22:10001 --token "$F05" 2>&1 | tee -a "$LOG"
say "ARM3a rc=${PIPESTATUS[0]}"
say "== ARM3b: connect --tls self-signed (expect fingerprint + pin) =="
/usr/bin/time -f 'arm3b-tls time=%e sec, rss=%M KB, rc=%x wait=%w' \
  "$BIN" connect --tls self-signed --name df-f05b https://100.74.27.22:10001 --token "$F05" 2>&1 | tee -a "$LOG"
say "ARM3b rc=${PIPESTATUS[0]}"
say "ARM3b pin in scratch config:"
grep -n 'df-f05b' -A6 "$HOME_S/.bunker/config.yaml" 2>/dev/null | sed 's/token:.*/token: <REDACTED>/' | tee -a "$LOG"
say "== done =="

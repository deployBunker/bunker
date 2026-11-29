#!/usr/bin/env bash
# QA-BUNKER-63-R2 — regression fixture: an OVERSIZED tracked-but-ignored path
# list (base64 of the list > kernel MAX_ARG_STRLEN, 131072) must flow through
# BOTH sync_repo payload paths (DEFAULT frozen `git archive HEAD`, LEGACY
# BUNKER_QA_SYNC_EXCLUDES tar) WITHOUT ever riding an ssh argv word, and both
# paths must leave every tracked-but-ignored file present in the agent-side
# destination snapshot (on disk AND in the snapshot git index).
#
# History: the live home harness (QA-DIGEST-20260933 re-add) base64-encoded
# the tracked-ignored path list and inserted it TWICE into ONE agent_ssh argv
# word (`if [ -n '$b64' ]; then printf %s '$b64' | base64 -d ...`). Past
# MAX_ARG_STRLEN the whole exec died E2BIG ("timeout: Argument list too
# long") on the agent — asce-qa-2026-11-26-19-12-49 failed before any product
# cell on two agents. The fix ships the list over ssh STDIN to
# ~/qa-<proj>.readd-paths and force-adds it agent-side; the transport is
# quoting-safe AND argv-unbounded (QA-BUNKER-40 precedent).
#
# This test drives the REAL harness (source bunker-qa.sh whole, as the
# QA-BUNKER-64 sibling does) with a PATH-shim ssh that (a) captures every
# argv word + stdin byte and (b) executes the remote command locally against
# SHIM_HOME (so extraction, git init, add -A, force-add and the qa-sync
# commit actually run). No network, no real ssh, no root.
#   1. premise:  the fixture repo's tracked-ignored list base64 > 131072
#   2. both paths complete; every tracked-ignored path on disk + in the
#      destination snapshot index (this is what bit QA-DIGEST-20260933)
#   3. E2BIG tripwire: NO captured argv word exceeds the tripwire, and no
#      argv word carries 'base64' — a regression to the b64-argv shape fails
#   4. forced transfer failures surface ACTIONABLE SYNC_ERR text (real remote
#      stderr / SYNC-READD-ERROR), never a bare E2BIG/timeout
#   5. static locks on the verbatim-extracted sync_repo body: no `base64`
#      anywhere in the function, no readd-list variable inside an agent_ssh
#      argument, stdin-ship marker present
# Plus a REGRESSION arm (`--self-test`): the known-bad home shape (the list
# base64'd twice into one argv word, built from the fixture's REAL list) must
# exceed MAX_ARG_STRLEN and be rejected by the tripwire.
set -uo pipefail
# byte-order determinism: comm/sort must agree with each other and across
# hosts (the fixture carries space + unicode filenames whose locale collation
# disagrees with byte order)
export LC_ALL=C

HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh}"
MAX_ARG_STRLEN=131072   # kernel per-argument limit (Linux, MAX_ARG_STRLEN)
TRIPWIRE=60000          # transport-CLASS lock: no legit sync argv word comes near this
pass=0; fail=0
check() { # <desc> <expected> <actual>
  if [ "$2" = "$3" ]; then echo "  ok   $1 -> $3"; pass=$((pass+1))
  else echo "  FAIL $1: expected $2 got $3"; fail=$((fail+1)); fi
}
max_word_len() { # <argv-log> -> length of the longest whitespace-delimited word
  tr -s '[:space:]' '\n' < "$1" | sed '/^$/d' | awk '{ if (length($0) > m) m = length($0) } END { print m + 0 }'
}
verdict_sync_transport_ok() { # <argv-log> -> 0 only when NO argv word could carry the encoded list
  local rc=0
  [ "$(max_word_len "$1")" -le "$TRIPWIRE" ] || rc=1
  tr -d '\0' < "$1" | grep -aq base64 && rc=1
  return "$rc"
}

# ── verbatim sync_repo extraction (same state-aware walker as the QA-BUNKER-64
#    sibling; bash -n proves extraction never drifted) ──
extract_top_function() { # <name> <outfile> -> 0 when def found + bare-} terminator hit
  local name="$1" out="$2" line on=0 inhd=0 delim=""
  local hdre="(^|[^<])<<-?[[:space:]]*[\''\"]?([A-Za-z_][A-Za-z0-9_]*)[\''\"]?\)?([[:space:]]|$)"
  : > "$out"
  while IFS= read -r line; do
    if [ "$on" -eq 0 ]; then
      if [[ "$line" =~ ^${name}\(\)[[:space:]]+\{ ]]; then
        on=1
        printf '%s\n' "$line" >> "$out"
      fi
      continue
    fi
    if [ "$inhd" -eq 1 ]; then
      printf '%s\n' "$line" >> "$out"
      if [ "$line" = "$delim" ]; then inhd=0; fi
      continue
    fi
    if [[ "$line" =~ $hdre ]]; then
      inhd=1
      delim="${BASH_REMATCH[2]}"
      printf '%s\n' "$line" >> "$out"
      continue
    fi
    printf '%s\n' "$line" >> "$out"
    if [ "$line" = "}" ]; then on=0; return 0; fi
  done < "$HARNESS"
  return 1
}

if [ ! -f "$HARNESS" ]; then
  echo "FATAL: harness not found at $HARNESS" >&2
  exit 1
fi
bash -n "$HARNESS" || { echo "FATAL: harness does not parse: $HARNESS" >&2; exit 1; }

TD=$(mktemp -d /tmp/qa63r2.XXXXXX)
mkdir -p "$TD/home" "$TD/shim"
BODY="$TD/sync_repo_body.sh"
extract_top_function sync_repo "$BODY" || { echo "FATAL: extract sync_repo failed" >&2; exit 1; }
bash -n "$BODY" 2>"$TD/body.err" || { echo "FATAL: extracted sync_repo body does not parse:" >&2; cat "$TD/body.err" >&2; exit 1; }

echo
echo "=== static locks on the real sync_repo body (verbatim-extracted)"
check "no 'base64' anywhere in sync_repo (b64-argv regression shape)" \
  yes "$(grep -aq base64 "$BODY" && echo no || echo yes)"
check "no readd-list variable inside an agent_ssh argument" \
  yes "$(grep -aqE 'agent_ssh "[^"]*(sync_readd|base64)' "$BODY" && echo no || echo yes)"
check "readd list ships via stdin command marker" \
  yes "$(grep -aqF 'cat > ~/qa-' "$BODY" && echo yes || echo no)"
check "readd list file passed as stdin redirect, not argument" \
  yes "$(grep -aqF 'readd-paths" < "$sync_readd"' "$BODY" && echo yes || echo no)"

# ── fixture repo: tracked-but-ignored set big enough that its base64-encoded
#    list exceeds MAX_ARG_STRLEN, plus normal tracked / untracked-non-ignored
#    / excludes-target files ──
REPO="$TD/repo-big"
mkdir -p "$REPO"
git -C "$REPO" init -q 2>/dev/null
printf 'igdata/\n*.ign.bin\n' > "$REPO/.gitignore"
printf 'readme\n' > "$REPO/README.md"
for d in $(seq 0 39); do mkdir -p "$REPO/igdata/branch_$(printf '%04d' "$d")"; done
for i in $(seq 1 2200); do
  printf 'x' > "$REPO/igdata/branch_$(printf '%04d' $((i % 40)))/blob_$(printf '%032d' "$i").ign.bin"
done
mkdir -p "$REPO/igdata/spaces"
# quoting-robustness members through the NUL chain (spaces / unicode)
printf 'x' > "$REPO/igdata/spaces/blob with space.ign.bin"
printf 'x' > "$REPO/igdata/spaces/blob-ümlaut-✓.ign.bin"
git -C "$REPO" add -f igdata
git -C "$REPO" add -A
git -C "$REPO" -c user.name=qa-bot -c user.email=qa@bunker commit -qm seed 2>/dev/null
# untracked non-ignored: ships ONLY on the LEGACY excludes path (ls-files --others)
for i in $(seq 1 40); do printf 'u' > "$REPO/scratch_u_$i.txt"; done
# excludes target: stripped from the LEGACY payload by BUNKER_QA_SYNC_EXCLUDES
mkdir -p "$REPO/heavy_data"
for i in $(seq 1 15); do printf 'h' > "$REPO/heavy_data/huge_$i.bin"; done

# premise: the encoded list the OLD transport embedded in argv
git -C "$REPO" ls-files --cached --ignored --exclude-standard -z | tr '\0' '\n' | grep -a . > "$TD/want_ign.nl"
RAW=$(wc -c < "$TD/want_ign.nl")
B64=$(base64 -w0 < "$TD/want_ign.nl" | wc -c)
IGN_N=$(wc -l < "$TD/want_ign.nl")
echo
echo "=== fixture premise"
check "fixture tracked-but-ignored path count > 2000" yes "$([ "$IGN_N" -gt 2000 ] && echo yes || echo no)"
check "premise: base64 of tracked-ignored list exceeds MAX_ARG_STRLEN ($B64 > $MAX_ARG_STRLEN; raw $RAW)" \
  yes "$([ "$B64" -gt "$MAX_ARG_STRLEN" ] && echo yes || echo no)"

# ── PATH shim: capture argv words (NUL-delimited) + execute the remote
#    command locally against SHIM_HOME (tilde expansion via HOME) ──
cat > "$TD/shim/timeout" <<'SHIM'
#!/bin/sh
# pass-through timeout: drop the leading numeric duration, then exec the command
# (`timeout 60 ssh ...` — without this, exec would run a program named `60`)
[ $# -gt 0 ] && case "$1" in *[!0-9]*) ;; *) shift ;; esac
exec "$@"
SHIM
chmod +x "$TD/shim/timeout"
cat > "$TD/shim/ssh" <<'SHIM'
#!/usr/bin/env bash
# QA-BUNKER-63-R2 shim: log argv words, then behave like the fake agent.
#   readd ship   `cat > ~/qa-<proj>.readd-paths`  -> stdin written to SHIM_HOME
#   payload      `... tar -C ~/qa-<proj> -xf - ...` -> stdin drained, then the
#                REMOTE COMMAND RUNS FOR REAL locally (HOME=SHIM_HOME), so
#                extraction + git init + add -A + force-add + commit execute.
D="$(dirname "$0")"
printf '%s\0' "$@" >> "$D/argv.log"
FULL="$*"
# the remote command is the LAST positional word — never the joined argv
# (a joined string starts with ssh options like `-p` and bash -c would eat
# the leading `-p` as an invocation option: "bash: - : invalid option")
CMD="${@: -1}"
case "$FULL" in
  *"cat > ~/qa-"*readd-paths)
    if [ "${FAIL_READD:-0}" = "1" ]; then
      echo "ssh: connect to agent qa63r2-shim.invalid port 2223: Connection refused (simulated readd-ship outage)" >&2
      exit 255
    fi
    cat > "$SHIM_HOME/${CMD#*cat > ~/}"
    ;;
  *"tar -C ~/qa-"*-xf\ -*)
    if [ "${FAIL_SYNC:-0}" = "1" ]; then
      cat > /dev/null
      echo "tar: unexpected EOF in archive (simulated payload transfer failure)" >&2
      exit 2
    fi
    drain=$(mktemp)
    cat > "$drain"
    HOME="$SHIM_HOME" bash -c "$CMD" < "$drain"
    rc=$?
    rm -f "$drain"
    exit "$rc"
    ;;
  *)
    # preflight/probe calls never read stdin — do NOT touch it here
    true
    ;;
esac
exit 0
SHIM
chmod +x "$TD/shim/ssh"

# ── drive: run the REAL sync_repo from the whole-sourced harness ──
drive() { # <tag> <excludes>  — outputs: $TD/drive.<tag>.{out,err,argv}; rc via $?
  local tag="$1" excl="$2" rc=0
  rm -rf "$TD/home/qa-repo" "$TD/home/qa-repo.readd-paths"
  rm -f "$TD/shim/argv.log"
  (
    export HOME="$TD/home" SHIM_HOME="$TD/home"
    export PATH="$TD/shim:$PATH"
    export BUNKER_QA_SERVER="qa63r2-shim.invalid"
    export BUNKER_QA_HOST_KEY="$TD/home/dummy-hostkey"
    export BUNKER_QA_SSH_PORT=2223
    export BUNKER_QA_SSH_TIMEOUT=60
    export FAIL_SYNC="${FAIL_SYNC:-0}" FAIL_READD="${FAIL_READD:-0}"
    if [ -n "$excl" ]; then export BUNKER_QA_SYNC_EXCLUDES="$excl"; else unset BUNKER_QA_SYNC_EXCLUDES || true; fi
    source "$HARNESS" >/dev/null
    agent=sync63r2a
    key="$TD/home/dummy-agentkey"
    SERVER="qa63r2-shim.invalid"
    local src_rc=0
    sync_repo "$TD/repo-big" repo || src_rc=$?
    printf 'SYNC_RC=%s\nSYNC_ERR=%s\n' "$src_rc" "${SYNC_ERR:-<unset>}"
    exit "$src_rc"
  ) > "$TD/drive.$tag.out" 2> "$TD/drive.$tag.err" || rc=$?
  cp "$TD/shim/argv.log" "$TD/drive.$tag.argv" 2>/dev/null || : > "$TD/drive.$tag.argv"
  return "$rc"
}
sync_err_of() { sed -n 's/^SYNC_ERR=//p' "$TD/drive.$1.out" | tail -1; }

echo
echo "=== DEFAULT path (BUNKER_QA_SYNC_EXCLUDES unset): frozen git archive HEAD"
D_RC=0; drive default "" || D_RC=$?
check "DEFAULT: sync_repo exits rc=0" 0 "$D_RC"
check "DEFAULT: payload command ends in the SYNC-OK verdict echo" \
  yes "$(tr -d '\0' < "$TD/drive.default.argv" | grep -aqF 'echo SYNC-OK' && echo yes || echo no)"
DEST="$TD/home/qa-repo"
sort "$TD/want_ign.nl" > "$TD/want_ign.sorted"
MISSING_DISK=0
while IFS= read -r p; do [ -f "$DEST/$p" ] || MISSING_DISK=$((MISSING_DISK+1)); done < "$TD/want_ign.sorted"
check "DEFAULT: every tracked-ignored path present ON DISK in destination ($IGN_N paths, $MISSING_DISK missing)" \
  yes "$([ "$MISSING_DISK" -eq 0 ] && echo yes || echo no)"
git -C "$DEST" ls-files --cached -z | tr '\0' '\n' | grep -a . | sort > "$TD/def.idx"
check "DEFAULT: every tracked-ignored path present in SNAPSHOT INDEX (comm -23 residual)" \
  yes "$([ "$(comm -23 "$TD/want_ign.sorted" "$TD/def.idx" | wc -l)" -eq 0 ] && echo yes || echo no)"
git -C "$REPO" ls-files --cached -z | tr '\0' '\n' | grep -a . | sort > "$TD/def.want"
check "DEFAULT: snapshot index EXACTLY equals tracked-at-HEAD" \
  yes "$(cmp -s "$TD/def.want" "$TD/def.idx" && echo yes || echo no)"
check "DEFAULT: untracked scratch file NOT shipped (frozen HEAD contract)" \
  yes "$([ ! -e "$DEST/scratch_u_1.txt" ] && echo yes || echo no)"
check "DEFAULT: readd list shipped via stdin command (cat > ~/qa-repo.readd-paths)" \
  yes "$(tr -d '\0' < "$TD/drive.default.argv" | grep -aqF 'cat > ~/qa-repo.readd-paths' && echo yes || echo no)"
check "DEFAULT: agent-side readd file removed after the qa-sync commit" \
  yes "$([ ! -e "$TD/home/qa-repo.readd-paths" ] && echo yes || echo no)"
check "DEFAULT: max argv word within tripwire ($(max_word_len "$TD/drive.default.argv") <= $TRIPWIRE)" \
  yes "$([ "$(max_word_len "$TD/drive.default.argv")" -le "$TRIPWIRE" ] && echo yes || echo no)"
check "DEFAULT: transport verdict (no argv word can carry the encoded list)" \
  0 "$(verdict_sync_transport_ok "$TD/drive.default.argv"; echo $?)"

echo
echo "=== LEGACY path (BUNKER_QA_SYNC_EXCLUDES='--exclude=heavy_data'): tracked+untracked tar"
E_RC=0; drive excludes "--exclude=heavy_data" || E_RC=$?
check "EXCLUDES: sync_repo exits rc=0" 0 "$E_RC"
check "EXCLUDES: payload command ends in the SYNC-OK verdict echo" \
  yes "$(tr -d '\0' < "$TD/drive.excludes.argv" | grep -aqF 'echo SYNC-OK' && echo yes || echo no)"
MISSING_DISK=0
while IFS= read -r p; do [ -f "$DEST/$p" ] || MISSING_DISK=$((MISSING_DISK+1)); done < "$TD/want_ign.sorted"
check "EXCLUDES: every tracked-ignored path present ON DISK in destination ($MISSING_DISK missing)" \
  yes "$([ "$MISSING_DISK" -eq 0 ] && echo yes || echo no)"
git -C "$DEST" ls-files --cached -z | tr '\0' '\n' | grep -a . | sort > "$TD/exc.idx"
check "EXCLUDES: every tracked-ignored path present in SNAPSHOT INDEX" \
  yes "$([ "$(comm -23 "$TD/want_ign.sorted" "$TD/exc.idx" | wc -l)" -eq 0 ] && echo yes || echo no)"
git -C "$REPO" ls-files -z --cached --others --exclude-standard | tr '\0' '\n' | grep -a . | grep -av '^heavy_data/' | sort > "$TD/exc.want"
check "EXCLUDES: snapshot index EXACTLY equals tracked+untracked-minus-excluded" \
  yes "$(cmp -s "$TD/exc.want" "$TD/exc.idx" && echo yes || echo no)"
check "EXCLUDES: heavy_data excluded from the payload" \
  yes "$([ ! -e "$DEST/heavy_data/huge_1.bin" ] && echo yes || echo no)"
check "EXCLUDES: untracked scratch file shipped (legacy contract)" \
  yes "$([ -e "$DEST/scratch_u_1.txt" ] && echo yes || echo no)"
check "EXCLUDES: max argv word within tripwire ($(max_word_len "$TD/drive.excludes.argv") <= $TRIPWIRE)" \
  yes "$([ "$(max_word_len "$TD/drive.excludes.argv")" -le "$TRIPWIRE" ] && echo yes || echo no)"
check "EXCLUDES: transport verdict (no argv word can carry the encoded list)" \
  0 "$(verdict_sync_transport_ok "$TD/drive.excludes.argv"; echo $?)"

echo
echo "=== forced transfer failure: payload arm dies mid-stream"
F_RC=0; FAIL_SYNC=1 drive failpay "" || F_RC=$?
check "FAIL-payload: sync_repo exits rc=1" 1 "$F_RC"
check "FAIL-payload: SYNC_ERR set and actionable (carries real remote stderr)" \
  yes "$(sync_err_of failpay | grep -aqF 'unexpected EOF' && echo yes || echo no)"
check "FAIL-payload: SYNC_ERR carries the real remote stderr verbatim (tar: ...)" \
  yes "$(sync_err_of failpay | grep -aqF 'tar:' && echo yes || echo no)"
check "FAIL-payload: SYNC_ERR does NOT contain the kernel E2BIG text" \
  yes "$(sync_err_of failpay | grep -aqi 'argument list too long' && echo no || echo yes)"
check "FAIL-payload: transport verdict still clean (failure was not argv-shaped)" \
  0 "$(verdict_sync_transport_ok "$TD/drive.failpay.argv"; echo $?)"

echo
echo "=== forced transfer failure: readd-list ship arm dies"
R_RC=0; FAIL_READD=1 drive failreadd "" || R_RC=$?
check "FAIL-readd: sync_repo exits rc=1" 1 "$R_RC"
check "FAIL-readd: SYNC_ERR names the readd-ship failure actionably" \
  yes "$(sync_err_of failreadd | grep -aqF 'SYNC-READD-ERROR: could not ship tracked-ignored list' && echo yes || echo no)"
check "FAIL-readd: SYNC_ERR does NOT contain the kernel E2BIG text" \
  yes "$(sync_err_of failreadd | grep -aqi 'argument list too long' && echo no || echo yes)"

echo
echo "=== REGRESSION arm: the known-bad home shape (b64 list twice in ONE argv word)"
b64=$(base64 -w0 < "$TD/want_ign.nl")
{
  printf '%s\0' ssh -p 2223 -o BatchMode=yes "bunker-sync63r2a@qa63r2-shim.invalid"
  printf '%s' "mkdir -p ~/qa-repo && tar -C ~/qa-repo -xf - && cd ~/qa-repo && git init -q && git -c user.name='qa-bot' -c user.email='qa@bunker' add -A && if [ -n '$b64' ]; then printf %s '$b64' | base64 -d | tr '\n' '\0' | xargs -0 -r git add -f --; fi && git -c user.name='qa-bot' -c user.email='qa@bunker' commit -q -m 'qa-sync' && echo SYNC-OK"
  printf '\0'
} > "$TD/bad.argv"
BAD_LEN=$(max_word_len "$TD/bad.argv")
check "regression: known-bad argv word exceeds MAX_ARG_STRLEN ($BAD_LEN > $MAX_ARG_STRLEN)" \
  yes "$([ "$BAD_LEN" -gt "$MAX_ARG_STRLEN" ] && echo yes || echo no)"
check "regression: tripwire flags the known-bad shape" \
  1 "$(verdict_sync_transport_ok "$TD/bad.argv"; echo $?)"

echo
echo "=== --self-test: negative arm against the known-bad fixture only"
if [ "${1:-}" = "--self-test" ]; then
  ST=0
  [ "$(max_word_len "$TD/bad.argv")" -gt "$MAX_ARG_STRLEN" ] || ST=1
  verdict_sync_transport_ok "$TD/bad.argv" 2>/dev/null && ST=1
  if [ "$ST" -eq 0 ]; then
    echo "SELF-TEST PASS: known-bad b64-argv transport is rejected by the tripwire"
    exit 0
  else
    echo "SELF-TEST FAIL: known-bad b64-argv transport was NOT rejected"
    exit 1
  fi
fi

echo
echo "RESULT: $pass passed, $fail failed"
[ "$fail" -eq 0 ]

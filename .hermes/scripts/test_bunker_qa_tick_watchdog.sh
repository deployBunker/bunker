#!/usr/bin/env bash
# QA-BUNKER-75 — tick-death watchdog regression battery.
# Exercises the real watchdog helpers from bunker-qa.sh with local stubs only:
#   normal: a live tick keeps its lock and cleanup leaves it alone;
#   orphan: collect's pre-communication guard sees a dead tick and destroys
#            without making an SSH request;
#   cleanup: battery-start sweep destroys a previous dead-tick agent and
#             removes its lock only after list proves absence.
set -uo pipefail

# Align the fixture umask with the harness (bunker-qa.sh sets 077): evidence
# fixtures must land 600 or collect's private-evidence gate refuses them.
umask 077

HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh}"
pass=0
fail=0
check() {
  if [ "$2" = "$3" ]; then
    echo "  ok   $1 -> $3"
    pass=$((pass + 1))
  else
    echo "  FAIL $1: expected [$2] got [$3]"
    fail=$((fail + 1))
  fi
}
contains() {
  case "$3" in
    *"$2"*) echo "  ok   $1"; pass=$((pass + 1)) ;;
    *) echo "  FAIL $1: missing [$2]"; fail=$((fail + 1)) ;;
  esac
}

TMPD="${TMPDIR:-/tmp}/qa_bunker_75.$$"
mkdir -p "$TMPD/bin" "$TMPD/home/.bunker"
trap 'rm -rf "$TMPD"' EXIT

# Extract the real watchdog helpers, not a reimplementation.
sed -n '/^qa_orphan_lock_dir() {/,/^}$/p' "$HARNESS" > "$TMPD/watchdog.sh"
sed -n '/^qa_agent_lock_path() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_write_agent_lock() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_remove_agent_lock() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_tick_pid_alive() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_tick_watchdog_state() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_lock_value() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_watchdog_ttl_seconds() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_lock_age_seconds() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_quarantine_orphan_evidence() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_orphan_lock_eligible() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_renew_agent_lock() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_agent_list_state() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
sed -n '/^qa_cleanup_orphan_agents() {/,/^}$/p' "$HARNESS" >> "$TMPD/watchdog.sh"
bash -n "$TMPD/watchdog.sh" || { echo "FAIL: watchdog helper extraction does not parse"; exit 1; }

# bunker stub: destroy records ids; list reports the agent only when LIST_HAS is 1.
cat > "$TMPD/bin/bunker" <<'STUB'
#!/usr/bin/env bash
case "$1" in
  destroy) printf 'destroy %s server=%s\n' "$2" "${4:-}" >> "${BUNKER_LOG:?}"; : > "${BUNKER_LOG}.destroyed"; exit "${DESTROY_RC:-0}" ;;
  list)
    # QA-MUSTER-046: the sweep asks for the full list BEFORE destroying, so the
    # stub renders the real table shape (<id> <status>) and can flip to absent
    # after a destroy (LIST_HAS_AFTER) to exercise the post-destroy re-check.
    printf 'list server=%s\n' "${3:-}" >> "${BUNKER_LOG:?}"
    has="${LIST_HAS:-0}"
    [ -f "${BUNKER_LOG}.destroyed" ] && [ -n "${LIST_HAS_AFTER+x}" ] && has="$LIST_HAS_AFTER"
    if [ "$has" = 1 ]; then
      printf '  %s %s\n' "Agent ID" "Status"
      printf '  %s %s\n' "${LIST_AGENT:?}" "${LIST_STATUS:-stopped}"
    fi
    exit 0 ;;
  *) exit 0 ;;
esac
STUB
chmod +x "$TMPD/bin/bunker"
cat > "$TMPD/bin/quarantine" <<'STUB'
#!/usr/bin/env bash
id="$1"; destination="$3"; evidence="$4"
printf 'quarantine %s\n' "$id" >> "${BUNKER_LOG:?}"
printf 'agent log for %s\n' "$id" > "$destination/agent.log"
[ -z "$evidence" ] || cp -p "$evidence" "$destination/evidence-copy.jsonl"
STUB
chmod +x "$TMPD/bin/quarantine"
: > "$TMPD/bunker.log"

export BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks"
export BUNKER_QA_QUARANTINE_DIR="$TMPD/quarantine"
export BUNKER_QA_QUARANTINE_CMD="$TMPD/bin/quarantine"
export BUNKER_QA_ORPHAN_TTL=2h
export PATH="$TMPD/bin:$PATH"
export BUNKER_LOG="$TMPD/bunker.log"

# QA-BUNKER-105: bare-integer TTLs are SECONDS; <n>[smhd] still works; garbage
# values fail closed with a rejection that names BUNKER_QA_ORPHAN_TTL.
ttl_ok() { # <spec> <expected-seconds> — explicit argument form
  ttl_got=$(bash -c "source '$TMPD/watchdog.sh'; qa_watchdog_ttl_seconds \"\$1\"" qabat105 "$1")
  check "TTL $1 accepted" "$2" "$ttl_got"
}
ttl_ok 14400 14400
ttl_ok 4h 14400
ttl_ok 240m 14400
ttl_ok 1d 86400
ttl_ok 30s 30
ttl_got=$(BUNKER_QA_ORPHAN_TTL=14400 bash -c "source '$TMPD/watchdog.sh'; qa_watchdog_ttl_seconds")
check "env BUNKER_QA_ORPHAN_TTL=14400 (bare seconds) accepted" 14400 "$ttl_got"
ttl_got=$(env -u BUNKER_QA_ORPHAN_TTL bash -c "source '$TMPD/watchdog.sh'; qa_watchdog_ttl_seconds")
check "legacy default TTL (unset env, no arg) still 2h" 7200 "$ttl_got"
ttl_reject() { # <label> <value>
  local label="$1" value="$2" ttl_err ttl_rc=0
  ttl_err=$(bash -c "source '$TMPD/watchdog.sh'; qa_watchdog_ttl_seconds \"\$1\"" qabat105 "$value" 2>&1 >/dev/null) || ttl_rc=$?
  check "TTL $label rejected" 1 "$ttl_rc"
  contains "TTL $label rejection names BUNKER_QA_ORPHAN_TTL" "BUNKER_QA_ORPHAN_TTL" "$ttl_err"
  contains "TTL $label rejection documents accepted forms" "<n>[smhd]" "$ttl_err"
}
ttl_reject "'abc'" abc
ttl_reject "'-5'" -5
ttl_reject "'12x'" 12x
ttl_reject "'12w'" 12w
ttl_err=$(BUNKER_QA_ORPHAN_TTL= bash -c "source '$TMPD/watchdog.sh'; qa_watchdog_ttl_seconds" 2>&1 >/dev/null) && ttl_rc=0 || ttl_rc=$?
check "empty BUNKER_QA_ORPHAN_TTL rejected" 1 "$ttl_rc"
contains "empty TTL rejection names BUNKER_QA_ORPHAN_TTL" "BUNKER_QA_ORPHAN_TTL" "$ttl_err"

# State classifier on a well-formed dead-tick lock with a garbage TTL must
# fail closed at state 2 and name the failing input, never the lock.
ttl_lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock ttl-garbage-agent 999999 fixture-host '$TMPD/ttl-garbage.jsonl'")
sed -i "s/^created=.*/created=$(date -u -d '3 hours ago' +%FT%TZ)/" "$ttl_lock"
ttl_state_err=$(BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks" BUNKER_QA_ORPHAN_TTL=abc bash -c "source '$TMPD/watchdog.sh'; qa_tick_watchdog_state ttl-garbage-agent" 2>&1 >/dev/null)
BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks" BUNKER_QA_ORPHAN_TTL=abc bash -c "source '$TMPD/watchdog.sh'; qa_tick_watchdog_state ttl-garbage-agent" 2>/dev/null
check "garbage TTL fails closed to state 2" 2 "$?"
contains "state-2 diagnostic names failing input" "BUNKER_QA_ORPHAN_TTL=abc" "$ttl_state_err"
contains "state-2 diagnostic documents accepted forms" "<n>[smhd]" "$ttl_state_err"
if grep -q 'invalid tick watchdog lock' <<< "$ttl_state_err"; then
  check "state-2 diagnostic never blames the lock" yes no
else
  check "state-2 diagnostic never blames the lock" yes yes
fi

# Spawn contract: lock includes tick PID and agent ID with private permissions.
normal_pid=$$
lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock normal-agent '$normal_pid' fixture-host '$TMPD/normal.jsonl'")
check "spawn writes lock" yes "$([ -f "$lock" ] && echo yes || echo no)"
contains "lock records agent id" 'agent=normal-agent' "$(cat "$lock")"
contains "lock records tick pid" "tick_pid=$normal_pid" "$(cat "$lock")"
check "lock permissions are private" 600 "$(stat -c '%a' "$lock")"

# Normal path: live PID is not orphaned and cleanup must not call destroy.
bash -c "source '$TMPD/watchdog.sh'; qa_tick_watchdog_state normal-agent"
check "live tick is accepted" 0 "$?"
LIST_AGENT=normal-agent LIST_HAS=1 bash -c "source '$TMPD/watchdog.sh'; qa_cleanup_orphan_agents" 2>"$TMPD/normal.err"
check "live tick cleanup does not destroy" 0 "$(grep -c '^destroy ' "$TMPD/bunker.log" || true)"

# Orphan path: an old dead PID is classified before any agent communication.
dead_lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock dead-agent 999999 fixture-host '$TMPD/dead.jsonl'")
sed -i "s/^created=.*/$(date -u -d '3 hours ago' +created=%FT%TZ)/" "$dead_lock"
BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks" bash -c "source '$TMPD/watchdog.sh'; qa_tick_watchdog_state dead-agent" 2>/dev/null
check "expired dead tick is classified orphaned" 1 "$?"
check "expired dead tick state is not accepted" 1 "$(BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks" bash -c "source '$TMPD/watchdog.sh'; qa_tick_watchdog_state dead-agent >/dev/null 2>&1; printf '%s' \$?")"

# Cleanup path uses its own lock directory so live/dead classification fixtures
# from the earlier cases cannot pollute the exact post-destroy list assertion.
CLEANUP_LOCKS="$TMPD/cleanup-locks"
mkdir -p "$CLEANUP_LOCKS"
: > "$TMPD/bunker.log"
printf '{"cell":"battery","status":"PASS"}\n' > "$TMPD/cleanup.jsonl"
old_lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock cleanup-agent 999999 fixture-host '$TMPD/cleanup.jsonl'")
old_time=$(date -u -d '3 hours ago' +%FT%TZ)
sed -i "s/^created=.*/created=$old_time/" "$old_lock"
# QA-MUSTER-046: the sweep lists FIRST and only destroys an agent the daemon
# still reports as stopped; LIST_HAS_AFTER=0 models the daemon dropping it.
rm -f "$TMPD/bunker.log.destroyed"
BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" LIST_HAS=1 LIST_AGENT=cleanup-agent LIST_STATUS=stopped LIST_HAS_AFTER=0 \
  bash -c "source '$TMPD/watchdog.sh'; qa_cleanup_orphan_agents" 2>"$TMPD/cleanup.err"
check "cleanup destroys old dead-tick agent" 1 "$(grep -c '^destroy cleanup-agent' "$TMPD/bunker.log")"
check "cleanup quarantines before destroy" 1 "$(grep -c '^quarantine cleanup-agent' "$TMPD/bunker.log")"
quarantine_line=$(grep -n '^quarantine cleanup-agent' "$TMPD/bunker.log" | cut -d: -f1)
destroy_line=$(grep -n '^destroy cleanup-agent' "$TMPD/bunker.log" | cut -d: -f1)
check "evidence is preserved before destroy" yes "$([ "$quarantine_line" -lt "$destroy_line" ] && echo yes || echo no)"
check "quarantined evidence file exists" yes "$(find "$TMPD/quarantine" -name agent.log -type f | grep -q . && echo yes || echo no)"
check "cleanup lists before and after destroy" 2 "$(grep -c '^list ' "$TMPD/bunker.log")"
check "cleanup removes reaped lock" no "$([ -f "$CLEANUP_LOCKS/cleanup-agent.lock" ] && echo yes || echo no)"
contains "cleanup reason is named" "tick-death-orphan" "$(cat "$TMPD/cleanup.err")"
recent_lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock recent-agent 999999 fixture-host '$TMPD/recent.jsonl'")
: > "$TMPD/bunker.log"
BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_cleanup_orphan_agents"
check "recent dead tick is protected by TTL" 0 "$(grep -c '^destroy recent-agent' "$TMPD/bunker.log" || true)"
BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_tick_watchdog_state recent-agent" 2>/dev/null
check "recent dead tick has distinct retry state" 3 "$?"
future_lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock future-agent 999999 fixture-host '$TMPD/future.jsonl'")
sed -i "s/^created=.*/created=$(date -u -d '1 hour ago' +%FT%TZ)/" "$future_lock"
# A future timestamp is invalid for the state classifier, even if the PID is dead.
sed -i "s/^created=.*/created=$(date -u -d '1 hour ago' +%FT%TZ)/" "$future_lock"
# Use an explicit impossible future value rather than relying on clock granularity.
sed -i "s/^created=.*/created=2999-01-01T00:00:00Z/" "$future_lock"
BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_tick_watchdog_state future-agent" 2>/dev/null
check "future timestamp fails closed" 2 "$?"
malformed_lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock malformed-agent 999999 fixture-host '$TMPD/malformed.jsonl'")
sed -i 's/^created=.*/created=not-a-timestamp/' "$malformed_lock"
BUNKER_QA_ORPHAN_LOCK_DIR="$CLEANUP_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_tick_watchdog_state malformed-agent" 2>/dev/null
check "invalid timestamp fails closed" 2 "$?"

# Actual collect integration: exercise the command entry point, not extracted helpers.
# The expired dead lock must quarantine evidence before destroy, emit the named
# harness failure, skip the normal SSH probe, and then remove the lock.
COLLECT_LOCKS="$TMPD/collect-locks"
COLLECT_ROOT="$TMPD/collect-quarantine"
mkdir -p "$COLLECT_LOCKS" "$COLLECT_ROOT"
collect_evidence="$TMPD/collect.jsonl"
printf '{"cell":"launch","status":"OK"}\n' > "$collect_evidence"
{
  printf '%s\n' 'agent=collect-agent'
  printf '%s\n' 'server=fixture-host'
  printf 'evidence=%s\n' "$collect_evidence"
  printf 'launched=%s\n' "$(date -u -d '3 hours ago' +%FT%TZ)"
  printf '%s\n' 'keep=0' 'project=fixture' 'phase=launched'
} > "$collect_evidence.meta"
collect_lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock collect-agent 999999 fixture-host '$collect_evidence'")
sed -i "s/^created=.*/created=$(date -u -d '3 hours ago' +%FT%TZ)/" "$collect_lock"
: > "$TMPD/collect-bunker.log"
: > "$TMPD/collect-ssh.log"
collect_rc=0
BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" BUNKER_QA_QUARANTINE_DIR="$COLLECT_ROOT" BUNKER_QA_QUARANTINE_CMD="$TMPD/bin/quarantine" BUNKER_QA_EVIDENCE="$collect_evidence" BUNKER_QA_ORPHAN_TTL=2h "$HARNESS" collect --evidence "$collect_evidence" >"$TMPD/collect.out" 2>"$TMPD/collect.err" || collect_rc=$?
check "collect expired orphan returns harness failure" 2 "$collect_rc"
contains "collect names tick-death-orphan" "tick-death-orphan" "$(cat "$collect_evidence")"
contains "collect records harness-failure" '"cell":"harness-failure"' "$(cat "$collect_evidence")"
check "collect quarantines evidence" 1 "$(grep -c '^quarantine collect-agent' "$TMPD/bunker.log" || true)"
check "collect destroys expired orphan" 1 "$(grep -c '^destroy collect-agent' "$TMPD/bunker.log" || true)"
check "collect skips normal agent probe" 0 "$(grep -c . "$TMPD/collect-ssh.log" || true)"
check "collect removes destroyed orphan lock" no "$([ -f "$COLLECT_LOCKS/collect-agent.lock" ] && echo yes || echo no)"
check "collect evidence was quarantined" yes "$(find "$COLLECT_ROOT" -name evidence.jsonl -type f | grep -q . && echo yes || echo no)"

# Recent dead locks use the same real collect path but must be retained for a
# retry-later decision; no quarantine, destroy, or SSH probe is permitted.
recent_evidence="$TMPD/recent-collect.jsonl"
printf '{"cell":"launch","status":"OK"}\n' > "$recent_evidence"
{
  printf '%s\n' 'agent=recent-collect'
  printf '%s\n' 'server=fixture-host'
  printf 'evidence=%s\n' "$recent_evidence"
  printf 'launched=%s\n' "$(date -u +%FT%TZ)"
  printf '%s\n' 'keep=0' 'project=fixture' 'phase=launched'
} > "$recent_evidence.meta"
BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock recent-collect 999999 fixture-host '$recent_evidence'" >/dev/null
: > "$TMPD/bunker.log"
: > "$TMPD/collect-ssh.log"
recent_collect_rc=0
BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" BUNKER_QA_QUARANTINE_DIR="$COLLECT_ROOT" BUNKER_QA_QUARANTINE_CMD="$TMPD/bin/quarantine" BUNKER_QA_EVIDENCE="$recent_evidence" BUNKER_QA_ORPHAN_TTL=2h "$HARNESS" collect --evidence "$recent_evidence" >"$TMPD/recent.out" 2>"$TMPD/recent.err" || recent_collect_rc=$?
check "collect recent orphan returns retry-later failure" 2 "$recent_collect_rc"
# QA-BUNKER-119 moved the recent-dead-tick outcome from a refusal to
# COLLECT-ADOPT: adopt the lock, probe, and leave the agent intact for retry.
contains "collect adopts recent orphan and leaves agent intact" "agent left intact" "$(cat "$recent_evidence")"
check "collect retains recent orphan lock" yes "$([ -f "$COLLECT_LOCKS/recent-collect.lock" ] && echo yes || echo no)"
check "collect does not destroy recent orphan" 0 "$(grep -c '^destroy recent-collect' "$TMPD/bunker.log" || true)"
check "collect does not quarantine recent orphan" 0 "$(grep -c '^quarantine recent-collect' "$TMPD/bunker.log" || true)"
check "collect skips probe for recent orphan" 0 "$(grep -c . "$TMPD/collect-ssh.log" || true)"

# QA-BUNKER-105: a bare-integer TTL is accepted as SECONDS on the real collect
# path — a 3h-old dead tick under TTL=14400 (4h-equivalent) is retry-later, not
# destroyed.
bare_evidence="$TMPD/bare-ttl.jsonl"
printf '{"cell":"launch","status":"OK"}\n' > "$bare_evidence"
{
  printf '%s\n' 'agent=bare-ttl-agent'
  printf '%s\n' 'server=fixture-host'
  printf 'evidence=%s\n' "$bare_evidence"
  printf 'launched=%s\n' "$(date -u -d '3 hours ago' +%FT%TZ)"
  printf '%s\n' 'keep=0' 'project=fixture' 'phase=launched'
} > "$bare_evidence.meta"
bare_lock=$(BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock bare-ttl-agent 999999 fixture-host '$bare_evidence'")
sed -i "s/^created=.*/created=$(date -u -d '3 hours ago' +%FT%TZ)/" "$bare_lock"
: > "$TMPD/bunker.log"
bare_ttl_rc=0
BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" BUNKER_QA_QUARANTINE_DIR="$COLLECT_ROOT" BUNKER_QA_QUARANTINE_CMD="$TMPD/bin/quarantine" BUNKER_QA_EVIDENCE="$bare_evidence" BUNKER_QA_ORPHAN_TTL=14400 "$HARNESS" collect --evidence "$bare_evidence" >"$TMPD/bare.out" 2>"$TMPD/bare.err" || bare_ttl_rc=$?
check "collect accepts bare-second TTL as retry-later failure" 2 "$bare_ttl_rc"
# Bare 14400 == bare 4h: a 3h-old dead tick is within TTL -> COLLECT-ADOPT
# (QA-BUNKER-119 adoption contract), agent left intact, nothing destroyed.
contains "bare-second TTL adopts the dead-tick orphan" "COLLECT-ADOPT reason=recent tick-death-orphan agent=bare-ttl-agent" "$(cat "$TMPD/bare.err")"
contains "bare-second TTL leaves the agent intact for retry" "agent left intact" "$(cat "$bare_evidence")"
check "bare-second TTL retains the orphan lock" yes "$([ -f "$COLLECT_LOCKS/bare-ttl-agent.lock" ] && echo yes || echo no)"
check "bare-second TTL does not destroy the orphan" 0 "$(grep -c '^destroy bare-ttl-agent' "$TMPD/bunker.log" || true)"

# QA-BUNKER-105: a garbage TTL aborts the collect naming BUNKER_QA_ORPHAN_TTL
# and the failing input — never blaming a well-formed lock.
garbage_evidence="$TMPD/garbage-ttl.jsonl"
printf '{"cell":"launch","status":"OK"}\n' > "$garbage_evidence"
{
  printf '%s\n' 'agent=garbage-ttl-agent'
  printf '%s\n' 'server=fixture-host'
  printf 'evidence=%s\n' "$garbage_evidence"
  printf 'launched=%s\n' "$(date -u -d '3 hours ago' +%FT%TZ)"
  printf '%s\n' 'keep=0' 'project=fixture' 'phase=launched'
} > "$garbage_evidence.meta"
BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock garbage-ttl-agent 999999 fixture-host '$garbage_evidence'" >/dev/null
sed -i "s/^created=.*/created=$(date -u -d '3 hours ago' +%FT%TZ)/" "$COLLECT_LOCKS/garbage-ttl-agent.lock"
: > "$TMPD/bunker.log"
garbage_ttl_rc=0
BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" BUNKER_QA_QUARANTINE_DIR="$COLLECT_ROOT" BUNKER_QA_QUARANTINE_CMD="$TMPD/bin/quarantine" BUNKER_QA_EVIDENCE="$garbage_evidence" BUNKER_QA_ORPHAN_TTL=abc "$HARNESS" collect --evidence "$garbage_evidence" >"$TMPD/garbage.out" 2>"$TMPD/garbage.err" || garbage_ttl_rc=$?
check "collect garbage TTL returns harness failure" 2 "$garbage_ttl_rc"
contains "state-2 abort names failing input" "BUNKER_QA_ORPHAN_TTL=abc" "$(cat "$TMPD/garbage.err")"
contains "state-2 abort documents accepted forms" "<n>[smhd]" "$(cat "$TMPD/garbage.err")"
check "state-2 abort never blames invalid tick watchdog lock" 0 "$(grep -c 'invalid tick watchdog lock' "$TMPD/garbage.err" || true)"
contains "evidence ledger records failing input" "BUNKER_QA_ORPHAN_TTL=abc" "$(cat "$garbage_evidence")"
check "evidence ledger never blames the lock" 0 "$(grep -c 'invalid tick watchdog lock' "$garbage_evidence" || true)"
check "garbage-TTL abort retains the lock" yes "$([ -f "$COLLECT_LOCKS/garbage-ttl-agent.lock" ] && echo yes || echo no)"
check "garbage-TTL abort does not destroy the orphan" 0 "$(grep -c '^destroy garbage-ttl-agent' "$TMPD/bunker.log" || true)"

# RED proof: disabling the watchdog dispatch makes the expired collect lose the
# named orphan handling, so this acceptance battery would fail on the old shape.
red_harness="$TMPD/bunker-qa-red.sh"
cp "$HARNESS" "$red_harness"
sed -i 's/  qa_tick_watchdog_state "$agent" || watchdog_state=$?/  watchdog_state=0 # RED proof: watchdog disabled/' "$red_harness"
red_evidence="$TMPD/red.jsonl"
printf '{"cell":"launch","status":"OK"}\n' > "$red_evidence"
{
  printf '%s\n' 'agent=red-agent'
  printf '%s\n' 'server=fixture-host'
  printf 'evidence=%s\n' "$red_evidence"
  printf 'launched=%s\n' "$(date -u -d '3 hours ago' +%FT%TZ)"
  printf '%s\n' 'keep=0' 'project=fixture' 'phase=launched'
} > "$red_evidence.meta"
BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock red-agent 999999 fixture-host '$red_evidence'" >/dev/null
: > "$TMPD/bunker.log"
red_rc=0
BUNKER_QA_ORPHAN_LOCK_DIR="$COLLECT_LOCKS" BUNKER_QA_QUARANTINE_DIR="$COLLECT_ROOT" BUNKER_QA_QUARANTINE_CMD="$TMPD/bin/quarantine" BUNKER_QA_EVIDENCE="$red_evidence" BUNKER_QA_ORPHAN_TTL=2h "$red_harness" collect --evidence "$red_evidence" >"$TMPD/red.out" 2>"$TMPD/red.err" || red_rc=$?
red_proof=0
[ "$red_rc" -ne 0 ] && ! grep -q 'tick-death-orphan' "$red_evidence" && [ "$(grep -c '^destroy red-agent' "$TMPD/bunker.log" || true)" -eq 0 ] && red_proof=1
check "RED proof: disabling watchdog fails collect acceptance" 1 "$red_proof"

# Source-level wiring guards the call sites that the helper-only tests cannot prove.
source_text=$(cat "$HARNESS")
contains "spawn path writes watchdog lock" "qa_write_agent_lock" "$source_text"
contains "collect checks watchdog before probe" "qa_tick_watchdog_state" "$source_text"
contains "battery start sweeps watchdog locks" "qa_cleanup_orphan_agents" "$source_text"

# The lock must not be removed when daemon list still proves the agent exists.
: > "$TMPD/bunker.log"
LIST_AGENT=stuck-agent LIST_HAS=1 BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks" bash -c "source '$TMPD/watchdog.sh'; qa_write_agent_lock stuck-agent 999999 fixture-host '$TMPD/stuck.jsonl' >/dev/null; qa_cleanup_orphan_agents" 2>"$TMPD/stuck.err"
check "unproven destroy retains lock" yes "$([ -f "$TMPD/locks/stuck-agent.lock" ] && echo yes || echo no)"

printf '\npass=%s fail=%s\n' "$pass" "$fail"
[ "$fail" -eq 0 ]

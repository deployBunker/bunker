#!/usr/bin/env bash
# Offline regression for the collect fallback order and diagnostics.
set -uo pipefail
umask 077
HARNESS="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh"
TMPD=$(mktemp -d)
trap 'rm -rf "$TMPD"' EXIT
mkdir -p "$TMPD/bin" "$TMPD/home" "$TMPD/locks" "$TMPD/fixture/bunker-fixture-agent/qa-logs-42"
printf '%s\n' '{"cell":"ci-pass","status":"OK","ts":"2026-01-01T00:00:00Z"}' > "$TMPD/fixture/bunker-fixture-agent/qa-evidence.jsonl"
printf 'saved log\n' > "$TMPD/fixture/bunker-fixture-agent/qa-logs-42/ci.log"
tar -czf "$TMPD/archive.tgz" -C "$TMPD/fixture" bunker-fixture-agent
tar -czf "$TMPD/exec.tgz" -C "$TMPD/fixture/bunker-fixture-agent" qa-evidence.jsonl qa-logs-42
: > "$TMPD/key"
cat > "$TMPD/bin/ssh" <<'STUB'
#!/usr/bin/env bash
printf 'ssh %s\n' "$*" >> "$CALLS"
case "$*" in
  */var/backups/bunker/*) [ "$MODE" = archive ] && cat "$ARCHIVE" && exit 0; exit 1 ;;
  *) echo 'fixture ssh connection refused' >&2; exit 255 ;;
esac
STUB
cat > "$TMPD/bin/bunker" <<'STUB'
#!/usr/bin/env bash
printf 'bunker %s\n' "$*" >> "$CALLS"
case "$1" in
  exec) [ "$MODE" = running ] && exit 75; [ "$MODE" = exec ] && cat "$EXEC_TAR" && exit 0; exit 1 ;;
  destroy|list) exit 0 ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$TMPD/bin/ssh" "$TMPD/bin/bunker"
export HOME="$TMPD/home" PATH="$TMPD/bin:$PATH" CALLS="$TMPD/calls" ARCHIVE="$TMPD/archive.tgz" EXEC_TAR="$TMPD/exec.tgz"
export BUNKER_QA_HOST_KEY="$TMPD/key" BUNKER_QA_COLLECT_SSH_TIMEOUT=2 BUNKER_QA_ORPHAN_LOCK_DIR="$TMPD/locks"
fail=0
check() { if "$@"; then echo "ok: $*"; else echo "FAIL: $*"; fail=$((fail+1)); fi; }
for MODE in exec archive fail running; do
  export MODE
  ev="$TMPD/$MODE.jsonl"
  : > "$ev"; : > "$CALLS"
  printf 'agent=fixture-agent\nserver=fixture-host\nevidence=%s\nlaunched=%s\n' "$ev" "$(date -u +%FT%TZ)" > "$ev.meta"
  printf 'Agent created: fixture-agent\nSSH port: 2424\n' > "$ev.agent-fixture-agent.spawn"
  out=$(bash "$HARNESS" collect --evidence "$ev" 2>&1); rc=$?
  printf 'scenario=%s rc=%s output=%s\n' "$MODE" "$rc" "$out"
  if [ "$MODE" = fail ]; then
    check test "$rc" -eq 2
    check grep -q 'ssh, exec, archive failed; port=2424 ssh_stderr=fixture ssh connection refused' <<< "$out"
    check grep -q '/var/backups/bunker/' "$CALLS"
    check grep -q '^bunker exec fixture-agent' "$CALLS"
    check test ! -e "$ev.logs/qa-logs-42/ci.log"
    check bash -c '! grep -q "^bunker destroy" "$1"' _ "$CALLS"
  elif [ "$MODE" = running ]; then
    check test "$rc" -eq 0
    check grep -q 'RUNNING agent=fixture-agent' <<< "$out"
    check bash -c '! grep -q "^bunker destroy\|/var/backups/bunker/" "$1"' _ "$CALLS"
  else
    check test "$rc" -eq 0
    check grep -q "COLLECT-FALLBACK $MODE" <<< "$out"
    check grep -q '^bunker exec fixture-agent' "$CALLS"
    check grep -q '"cell": "ci-pass"' "$ev"
    check grep -q 'saved log' "$ev.logs/qa-logs-42/ci.log"
    check grep -q '^bunker destroy fixture-agent' "$CALLS"
    if [ "$MODE" = archive ]; then check grep -q '/var/backups/bunker/' "$CALLS"; else check bash -c '! grep -q /var/backups/bunker/ "$1"' _ "$CALLS"; fi
  fi
done
printf 'failures=%s\n' "$fail"
[ "$fail" -eq 0 ]

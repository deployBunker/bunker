#!/usr/bin/env bash
# Regression for QA-BUNKER-PERF-1 + QA-BUNKER-111:
#   - a stalled spawn or agent probe must not consume the caller's launch budget
#     without a named diagnosis (PERF-1), and
#   - a spawn that only overran its per-attempt DEADLINE is a headroom limit:
#     spawn_agent returns the distinct rc 2, both callers grade a TIMEOUT cell
#     (never a product spawn FAIL), and the default deadline carries its
#     measurement note (QA-BUNKER-111).
set -uo pipefail
HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh}"
TMPD="${TMPDIR:-/tmp}/qa_bunker_perf1.$$"
mkdir -p "$TMPD/bin" "$TMPD/home/.bunker/keys" "$TMPD/repo"
trap 'rm -rf "$TMPD"' EXIT
sed -n '/^qa_slice_cpus() {/,/^}$/p' "$HARNESS" > "$TMPD/fns.sh"
sed -n '/^qa_slice_args() {/,/^}$/p' "$HARNESS" >> "$TMPD/fns.sh"
sed -n '/^spawn_agent() {/,/^}$/p' "$HARNESS" >> "$TMPD/fns.sh"

cat > "$TMPD/bin/bunker" <<'STUB'
#!/usr/bin/env bash
sleep 3
STUB
chmod +x "$TMPD/bin/bunker"

# A stalled bunker spawn is bounded, names each retry, and grades as a DEADLINE
# (rc 2) rather than a spawn defect (rc 1).
out=$(HOME="$TMPD/home" PATH="$TMPD/bin:$PATH" BUNKER_QA_SPAWN_TIMEOUT=1 \
  BUNKER_QA_RETRY_SLEEP=0 EVIDENCE="$TMPD/evidence.jsonl" \
  bash -c "source '$TMPD/fns.sh'; repo='$TMPD/repo'; SERVER=fixture; TTL=4h; BUNKER_QA_HOST_KEY=unused; spawn_agent" 2>&1)
rc=$?
if ! printf '%s\n' "$out" | grep -q 'spawn attempt 1 timed out after 1s (observed wall [0-9]*s) on fixture' \
  || ! printf '%s\n' "$out" | grep -q 'spawn attempt 3 timed out after 1s (observed wall [0-9]*s) on fixture'; then
  echo "FAIL: spawn timeout was not bounded and diagnosed: $out"
  exit 1
fi
if [ "$rc" -ne 2 ]; then
  echo "FAIL: an all-attempts-deadline spawn must return rc 2 (deadline), got rc=$rc: $out"
  exit 1
fi
if ! printf '%s\n' "$out" | grep -q 'SPAWN-DEADLINE: all 3 spawn attempts exceeded the 1s per-attempt deadline'; then
  echo "FAIL: the all-attempts-deadline verdict line is missing: $out"
  exit 1
fi

# Both callers must grade the deadline class as TIMEOUT and exit on a distinct rc.
timeout_cells=$(grep -c '"cell":"run_battery","status":"TIMEOUT"' "$HARNESS")
if [ "${timeout_cells:-0}" -ne 2 ]; then
  echo "FAIL: expected 2 TIMEOUT grading call sites in $HARNESS, found ${timeout_cells:-0}"
  exit 1
fi
if [ "$(grep -c 'spawn_agent_rc' "$HARNESS")" -lt 2 ]; then
  echo "FAIL: a caller still grades every nonzero spawn_agent rc as a product FAIL"
  exit 1
fi
if ! grep -q 'BUNKER_QA_SPAWN_TIMEOUT:-120' "$HARNESS"; then
  echo "FAIL: the spawn deadline default was not raised off 45s"
  exit 1
fi
if ! grep -q 'MEASUREMENT behind the default' "$HARNESS"; then
  echo "FAIL: the raised default carries no measurement note"
  exit 1
fi

# Return a known agent id, then stall the SSH reachability probe.
cat > "$TMPD/bin/bunker" <<'STUB'
#!/usr/bin/env bash
case "${1:-}" in
  spawn) echo 'Agent created: abc12345' ;;
esac
exit 0
STUB
cat > "$TMPD/bin/ssh" <<'STUB'
#!/usr/bin/env bash
sleep 3
STUB
chmod +x "$TMPD/bin/bunker" "$TMPD/bin/ssh"

# A stalled agent reachability probe is bounded, named, and cleaned up — and it
# is NOT the deadline class (an id was produced), so rc stays 1.
out=$(HOME="$TMPD/home" PATH="$TMPD/bin:$PATH" BUNKER_QA_PROBE_TIMEOUT=1 \
  BUNKER_QA_RETRY_SLEEP=0 EVIDENCE="$TMPD/evidence.jsonl" \
  bash -c "source '$TMPD/fns.sh'; qa_write_agent_lock() { return 0; }; qa_remove_agent_lock() { return 0; }; agent_ssh_port() { echo 22; }; repo='$TMPD/repo'; SERVER=fixture; TTL=4h; BUNKER_QA_HOST_KEY=unused; spawn_agent" 2>&1)
rc=$?
if [ "$rc" -ne 1 ]; then
  echo "FAIL: a reachability defect must stay rc 1 (spawn defect), got rc=$rc: $out"
  exit 1
fi
if ! printf '%s\n' "$out" | grep -q 'spawn attempt 1 produced agent abc12345 but ssh reachability probe failed (rc=124; timeout=1s)'; then
  echo "FAIL: probe timeout diagnosis missing: $out"
  exit 1
fi
if ! printf '%s\n' "$out" | grep -q 'spawn attempt 3 produced agent abc12345 but ssh reachability probe failed (rc=124; timeout=1s)'; then
  echo "FAIL: probe timeout retries were not bounded and diagnosed: $out"
  exit 1
fi
# The production default must stay well below the 180s outer call ceiling.
if ! grep -q 'BUNKER_QA_PROBE_TIMEOUT:-30' "$HARNESS"; then
  echo "FAIL: agent SSH probe default is not below the outer 180s ceiling"
  exit 1
fi
echo "PASS: stalled spawn grades TIMEOUT rc=2 (never a product FAIL); stalled probes stay rc=1; default deadline 120s carries its measurement note"

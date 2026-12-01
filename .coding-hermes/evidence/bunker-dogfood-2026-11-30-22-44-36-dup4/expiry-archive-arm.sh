#!/usr/bin/env bash
set -u
set -o pipefail

CLI=/home/kara/.hermes/cache/scratch/bunker-d4-qmP8Qp/bunker
OUT=/home/kara/.hermes/cache/scratch/bunker-d4-qmP8Qp/evidence
SERVER=bunker-drs-01
SSH=(ssh -o BatchMode=yes -o ConnectTimeout=10 "$SERVER")
mkdir -p "$OUT"

ts() { date -u +%Y-%m-%dT%H:%M:%SZ; }
now_ns() { date +%s%N; }

"$CLI" version >"$OUT/version.txt" 2>&1
sha256sum "$CLI" >"$OUT/binary.sha256"
"$CLI" list --server "$SERVER" --status all >"$OUT/list-before.txt" 2>&1
"${SSH[@]}" 'find /var/backups/bunker -maxdepth 1 -type f -name "*.tar.gz" -printf "%T@ %s %f\n"' >"$OUT/archive-host-before.txt" 2>&1

run_arm() {
  local id="$1" label="$2" marker="$3"
  local t0 t1 rc spawn_s expiry notfound_s reaper_obs
  echo "=== arm $label agent=$id start=$(ts) ===" >"$OUT/arm-${label}.txt"

  t0=$(now_ns)
  /usr/bin/time -f '%e' -o "$OUT/spawn-${label}.time" \
    "$CLI" spawn --server "$SERVER" --ttl 1m --preset open "$id" \
    >"$OUT/spawn-${label}.raw" 2>"$OUT/spawn-${label}.err"
  rc=$?
  t1=$(now_ns)
  spawn_s=$(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.3f", (b-a)/1000000000 }')
  sed -E 's/^(  API Key:).*/\1      <REDACTED-agent-api-key>/' \
    "$OUT/spawn-${label}.raw" >"$OUT/spawn-${label}.txt"
  echo "spawn_rc=$rc spawn_wall_s=$spawn_s $(ts)" >>"$OUT/arm-${label}.txt"
  if [ "$rc" -ne 0 ]; then
    cat "$OUT/spawn-${label}.err" >>"$OUT/arm-${label}.txt"
    return 1
  fi
  cat "$OUT/spawn-${label}.txt" >>"$OUT/arm-${label}.txt"

  "$CLI" info "$id" --server "$SERVER" >"$OUT/info-${label}.txt" 2>&1
  expiry=$(sed -n 's/^  Expires At: \+//p' "$OUT/info-${label}.txt" | head -1)
  if [ -z "$expiry" ]; then
    expiry=$(sed -n 's/^  Expires: \+//p' "$OUT/spawn-${label}.txt" | head -1)
  fi
  echo "expiry_observed=$expiry" >>"$OUT/arm-${label}.txt"

  "$CLI" exec "$id" --server "$SERVER" -- sh -c "set -eu; mkdir -p /home/bunker-${id}/archive-proof /home/bunker-${id}/.local/share/docker/fake-layer; printf '%s\n' '${marker}' > /home/bunker-${id}/archive-proof/marker.txt; head -c 2097152 /dev/urandom > /home/bunker-${id}/archive-proof/payload.bin; printf '%s\n' 'runtime-scratch-must-not-be-archived' > /home/bunker-${id}/.local/share/docker/fake-layer/runtime-only.txt; sha256sum /home/bunker-${id}/archive-proof/marker.txt /home/bunker-${id}/archive-proof/payload.bin" \
    >"$OUT/seed-${label}.txt" 2>"$OUT/seed-${label}.err"
  seed_rc=$?
  echo "seed_rc=$seed_rc $(ts)" >>"$OUT/arm-${label}.txt"
  if [ "$seed_rc" -ne 0 ]; then
    cat "$OUT/seed-${label}.err" >>"$OUT/arm-${label}.txt"
    "$CLI" destroy "$id" --server "$SERVER" --force >"$OUT/cleanup-${label}.txt" 2>&1
    return 2
  fi

  reaper_t0=$(now_ns)
  notfound_s=""
  reaper_obs=""
  for i in $(seq 1 120); do
    if ! "$CLI" info "$id" --server "$SERVER" >"$OUT/info-poll-${label}.txt" 2>&1; then
      reaper_obs=$(now_ns)
      notfound_s=$(awk -v a="$reaper_t0" -v b="$reaper_obs" 'BEGIN { printf "%.3f", (b-a)/1000000000 }')
      echo "not_found_first_observed_after_s=$notfound_s poll_n=$i at=$(ts)" >>"$OUT/arm-${label}.txt"
      break
    fi
    sleep 2
  done
  if [ -z "$notfound_s" ]; then
    echo "TIMEOUT waiting for TTL reap after 240s $(ts)" >>"$OUT/arm-${label}.txt"
    return 3
  fi
  sleep 5

  "${SSH[@]}" "find /var/backups/bunker -maxdepth 1 -type f -name 'bunker-${id}-*.tar.gz' -printf '%T@ %s %p\n'" \
    >"$OUT/archive-path-${label}.txt" 2>&1
  archive=$(awk '{print $3}' "$OUT/archive-path-${label}.txt" | tail -1)
  if [ -z "$archive" ]; then
    echo "ARCHIVE_NOT_FOUND for $id $(ts)" >>"$OUT/arm-${label}.txt"
    return 4
  fi
  echo "archive=$archive" >>"$OUT/arm-${label}.txt"
  "${SSH[@]}" "stat -c 'mode=%a owner=%U:%G size=%s mtime=%y' '$archive'" >"$OUT/archive-stat-${label}.txt" 2>&1
  "${SSH[@]}" "sha256sum '$archive'" >"$OUT/archive-sha-${label}.txt" 2>&1
  "${SSH[@]}" "tar -tzf '$archive'" >"$OUT/archive-members-${label}.txt" 2>"$OUT/archive-list-err-${label}.txt"
  "${SSH[@]}" "tar -xOzf '$archive' ./archive-proof/marker.txt" >"$OUT/archive-marker-${label}.txt" 2>"$OUT/archive-marker-err-${label}.txt"
  mv_rc=$?
  if [ "$mv_rc" -ne 0 ]; then
    "${SSH[@]}" "tar -xOzf '$archive' archive-proof/marker.txt" >"$OUT/archive-marker-${label}.txt" 2>>"$OUT/archive-marker-err-${label}.txt"
  fi
  marker_sha=$(sha256sum "$OUT/archive-marker-${label}.txt" | awk '{print $1}')
  marker_members=$(grep -c 'archive-proof/marker.txt$' "$OUT/archive-members-${label}.txt" || true)
  docker_members=$(grep -c '\.local/share/docker/fake-layer/runtime-only.txt$' "$OUT/archive-members-${label}.txt" || true)
  payload_members=$(grep -c 'archive-proof/payload.bin$' "$OUT/archive-members-${label}.txt" || true)
  printf 'archive_marker_member_count=%s archive_marker_sha256=%s docker_runtime_member_count=%s payload_member_count=%s\n' "$marker_members" "$marker_sha" "$docker_members" "$payload_members" >>"$OUT/arm-${label}.txt"
  printf 'archive_spawn_s=%s ttl_reap_notfound_s=%s total_s=%.3f\n' "$spawn_s" "$notfound_s" "$(awk -v a="$(awk -v x="$spawn_s" 'BEGIN {print x}')" -v b="$notfound_s" 'BEGIN {print a+b}')" >>"$OUT/arm-${label}.txt"
  echo "end=$(ts)" >>"$OUT/arm-${label}.txt"
  return 0
}

run_arm df-d4-arc1 cold 'DF-D4-COLD-marker-019a'
cold_rc=$?
run_arm df-d4-arc2 warm 'DF-D4-WARM-marker-019b'
warm_rc=$?

"${SSH[@]}" 'journalctl -u bunkerd --since "-10 min" --no-pager' >"$OUT/bunkerd-journal.txt" 2>&1
grep -a -E 'df-d4-arc[12]|expire|reap|archive' "$OUT/bunkerd-journal.txt" >"$OUT/bunkerd-journal-filtered.txt" 2>&1
"$CLI" list --server "$SERVER" --status all >"$OUT/list-after.txt" 2>&1
"${SSH[@]}" 'find /var/backups/bunker -maxdepth 1 -type f -name "*.tar.gz" -printf "%T@ %s %f\n"' >"$OUT/archive-host-after.txt" 2>&1
printf 'cold_rc=%s warm_rc=%s finished=%s\n' "$cold_rc" "$warm_rc" "$(ts)" >"$OUT/RESULT.txt"
exit $(( cold_rc != 0 || warm_rc != 0 ))

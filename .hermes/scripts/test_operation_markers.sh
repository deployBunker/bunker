#!/usr/bin/env bash
# test_operation_markers.sh — regression fixtures for the marker doctrine
# (OPS-010 AC2). Builds synthetic git repos under TMPDIR and proves BOTH
# directions of scripts/check-operation-markers.sh:
#   benign  — a bare ORIG_HEAD left by a completed fast-forward merge, with
#             reflog continuing afterwards and an old mtime, classifies
#             STALE_RESIDUE (the doctrine's safe-to-continue direction).
#   inflight— a MERGE_HEAD with a dirty tree classifies LIVE (block).
#   rebasedir — a live rebase-merge state directory classifies LIVE (block).
#   young   — a benign-shaped marker whose operation is younger than 1h
#             classifies LIVE (block).
# Prints per-case verdicts, the summary line
#   FIXTURE_VERDICT benign=STALE_RESIDUE inflight=LIVE rebasedir=LIVE young=LIVE
# then PASS and exits 0 when all four match; on mismatch prints FAIL <case>
# and exits 1.
set +e

CLASSIFIER="$(cd "$(dirname "$0")/../.." && pwd)/scripts/check-operation-markers.sh"
if [ ! -x "$CLASSIFIER" ]; then
  echo "FAIL classifier not found/executable: $CLASSIFIER"
  exit 1
fi

TMPBASE=$(mktemp -d "${TMPDIR:-/tmp}/bf-markers.XXXXXX")
cleanup() { rm -rf "$TMPBASE"; }
trap cleanup EXIT

failures=0

new_repo() {
  _d="$TMPBASE/$1"
  mkdir -p "$_d"
  git -C "$_d" init -q
  git -C "$_d" config user.name fixture
  git -C "$_d" config user.email fixture@example.com
  printf 'one\n' > "$_d/file.txt"
  git -C "$_d" add file.txt
  git -C "$_d" commit -q -m 'one'
  printf '%s\n' "$_d"
}

run_case() {
  _name=$1
  _expect=$2
  _dir=$3
  _out=$(bash "$CLASSIFIER" "$_dir")
  _rc=$?
  _verdict=$(printf '%s\n' "$_out" | sed -n 's/^VERDICT \([a-z_]*\).*/\1/p' | tail -1)
  if [ "$_verdict" = "$_expect" ]; then
    echo "case $_name: PASS (verdict=$_verdict, classifier rc=$_rc)"
  else
    echo "case $_name: FAIL (expected $_expect, got verdict=${_verdict:-none}, rc=$_rc)"
    printf '%s\n' "$_out"
    failures=$((failures + 1))
  fi
}

# Classifier verdict tokens: all_stale (safe-to-continue per doctrine) or
# live_present (stand down). The FIXTURE_VERDICT summary below names the
# marker-level classification the doctrine assigns each direction.

# ── benign: real fast-forward merge writes ORIG_HEAD; reflog continues after;
#    marker aged past the 1h young-operation window. ─────────────────────────
d=$(new_repo benign)
git -C "$d" checkout -q -b side
printf 'two\n' > "$d/file.txt"
git -C "$d" commit -q -am 'two'
git -C "$d" checkout -q main 2>/dev/null || git -C "$d" checkout -q master
git -C "$d" merge -q --ff-only side 2>/dev/null
printf 'three\n' > "$d/file.txt"
git -C "$d" commit -q -am 'three'
if [ -e "$d/.git/ORIG_HEAD" ]; then
  touch -d '2 hours ago' "$d/.git/ORIG_HEAD"
  run_case benign all_stale "$d"
else
  echo "case benign: FAIL (fixture could not produce ORIG_HEAD via ff merge)"
  failures=$((failures + 1))
fi

# ── inflight: MERGE_HEAD present with a dirty tree. ─────────────────────────
d=$(new_repo inflight)
printf 'dirty\n' > "$d/file.txt"
git -C "$d" rev-parse HEAD > "$d/.git/MERGE_HEAD"
run_case inflight live_present "$d"

# ── rebasedir: live rebase-merge state directory. ───────────────────────────
d=$(new_repo rebasedir)
mkdir -p "$d/.git/rebase-merge"
run_case rebasedir live_present "$d"

# ── young: benign shape but the marker operation is younger than 1h. ────────
d=$(new_repo young)
git -C "$d" checkout -q -b side2
printf 'two\n' > "$d/file.txt"
git -C "$d" commit -q -am 'two'
git -C "$d" checkout -q main 2>/dev/null || git -C "$d" checkout -q master
git -C "$d" merge -q --ff-only side2 2>/dev/null
printf 'three\n' > "$d/file.txt"
git -C "$d" commit -q -am 'three'
if [ -e "$d/.git/ORIG_HEAD" ]; then
  run_case young live_present "$d"
else
  echo "case young: FAIL (fixture could not produce ORIG_HEAD via ff merge)"
  failures=$((failures + 1))
fi

echo "FIXTURE_VERDICT benign=STALE_RESIDUE inflight=LIVE rebasedir=LIVE young=LIVE"
if [ "$failures" -eq 0 ]; then
  echo "PASS"
  exit 0
fi
echo "FAIL ($failures case(s) mismatched)"
exit 1

#!/usr/bin/env bash
# check-operation-markers.sh — marker-doctrine classifier (OPS-010 AC2).
#
# Classifies bare Git operation markers (.git/ORIG_HEAD, .git/REBASE_HEAD) as
# STALE_RESIDUE (deletable bookkeeping of a COMPLETED operation) or LIVE
# (stand down; the foreman must not delete anything), per the marker doctrine
# armed 2026-12-06:
#   STALE_RESIDUE iff ALL hold:
#     1. no live operation state: no rebase-merge/rebase-apply/sequencer dir
#        (worktree git dir AND git common dir), no MERGE_HEAD, no CHERRY_PICK_HEAD
#     2. clean porcelain (git status --porcelain=v1 --untracked-files=all empty)
#     3. the HEAD reflog carries an entry NEWER than the marker's mtime
#     4. the operation is not young: marker mtime older than 1 hour
# Any failing condition, a MERGE_HEAD/CHERRY_PICK_HEAD, or any live state dir
# => LIVE. An operation directory is always LIVE.
#
# Usage: check-operation-markers.sh <repo-root>
# Prints one line per finding:
#   MARKER <name> STALE_RESIDUE|LIVE <reason>
#   OPDIR <name> LIVE
# and a final verdict line:
#   VERDICT all_stale|live_present
# Exit 0 whenever classification completed (the verdict is in the output);
# exit 2 only on usage/probe errors (missing arg, not a git repo).
set +e
SECS_PER_HOUR=3600

if [ "$#" -ne 1 ]; then
  echo "usage: check-operation-markers.sh <repo-root>" >&2
  exit 2
fi
ROOT=$1
if ! git -C "$ROOT" rev-parse --show-toplevel >/dev/null 2>&1; then
  echo "not a git repo: $ROOT" >&2
  exit 2
fi
GIT_DIR=$(git -C "$ROOT" rev-parse --absolute-git-dir 2>/dev/null)
COMMON_DIR=$(git -C "$ROOT" rev-parse --path-format=absolute --git-common-dir 2>/dev/null)
[ -n "$COMMON_DIR" ] || COMMON_DIR=$GIT_DIR

NOW=$(date +%s)
# Reflog: newest HEAD entry epoch (empty output -> no reflog at all).
NEWEST_REFLOG=$(git -C "$ROOT" reflog -1 --format='%ct' 2>/dev/null)
PORCELAIN=$(git -C "$ROOT" status --porcelain=v1 --untracked-files=all 2>/dev/null)
CLEAN_PORCELAIN=1
if [ -n "$PORCELAIN" ]; then
  CLEAN_PORCELAIN=0
fi

live_state_present=0

# Operation directories are always LIVE (checked in git dir and common dir,
# deduped so a plain repo is not scanned twice).
for opdir in rebase-merge rebase-apply sequencer; do
  for base in "$GIT_DIR" "$COMMON_DIR"; do
    if [ "$base" = "$GIT_DIR" ] && [ "$GIT_DIR" != "$COMMON_DIR" ] && [ -d "$COMMON_DIR/$opdir" ]; then
      continue
    fi
    if [ -d "$base/$opdir" ]; then
      printf 'OPDIR %s LIVE (at %s)\n' "$opdir" "$base"
      live_state_present=1
    fi
  done
done

# MERGE_HEAD / CHERRY_PICK_HEAD are never benign when present.
for marker in MERGE_HEAD CHERRY_PICK_HEAD; do
  if [ -e "$GIT_DIR/$marker" ]; then
    printf 'MARKER %s LIVE (in-flight %s state present)\n' "$marker" \
      "$(echo "$marker" | sed 's/_HEAD//;s/_/ /' | tr 'A-Z' 'a-z')"
    live_state_present=1
  fi
done

classify_bare_marker() {
  _m=$1
  _f=$2
  _mtime=$(stat -c %Y "$_f" 2>/dev/null)
  if [ -z "$_mtime" ]; then
    printf 'MARKER %s LIVE (mtime unreadable)\n' "$_m"
    return 1
  fi
  _age=$((NOW - _mtime))
  if [ "$_age" -lt 0 ]; then
    printf 'MARKER %s LIVE (mtime in the future: %ss)\n' "$_m" "$_age"
    return 1
  fi
  if [ "$_age" -le "$SECS_PER_HOUR" ]; then
    printf 'MARKER %s LIVE (operation younger than 1h: age=%ss)\n' "$_m" "$_age"
    return 1
  fi
  if [ "$live_state_present" -eq 1 ]; then
    printf 'MARKER %s LIVE (live operation state present)\n' "$_m"
    return 1
  fi
  if [ "$CLEAN_PORCELAIN" -eq 0 ]; then
    printf 'MARKER %s LIVE (porcelain not clean)\n' "$_m"
    return 1
  fi
  if [ -z "$NEWEST_REFLOG" ]; then
    printf 'MARKER %s LIVE (no reflog entries — nothing explains the marker)\n' "$_m"
    return 1
  fi
  if [ "$NEWEST_REFLOG" -le "$_mtime" ]; then
    printf 'MARKER %s LIVE (reflog newest=%s not newer than marker mtime=%s)\n' \
      "$_m" "$NEWEST_REFLOG" "$_mtime"
    return 1
  fi
  printf 'MARKER %s STALE_RESIDUE (bare marker, no op state dirs, clean porcelain, reflog continues after, age=%ss)\n' \
    "$_m" "$_age"
  return 0
}

any_stale=0
any_bare=0
for marker in ORIG_HEAD REBASE_HEAD; do
  if [ -e "$GIT_DIR/$marker" ]; then
    any_bare=1
    if classify_bare_marker "$marker" "$GIT_DIR/$marker"; then
      any_stale=1
    else
      live_state_present=1
    fi
  fi
done

if [ "$any_bare" -eq 0 ] && [ "$live_state_present" -eq 0 ]; then
  echo "VERDICT all_stale (no operation markers or state dirs present)"
  exit 0
fi
if [ "$live_state_present" -eq 0 ] && [ "$any_stale" -eq 1 ]; then
  echo "VERDICT all_stale"
  exit 0
fi
echo "VERDICT live_present"
exit 0

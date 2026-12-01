#!/usr/bin/env bash
# delivery-7 provenance census for tick bunker-dogfood-2026-12-01-03-03-09
set -u
R=/home/kara/deployBunker/bunker
E="$R/.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309-dup7"
mkdir -p "$E"
cd "$R" || exit 1

{
echo "# delivery-7 census $(date -u +%FT%TZ)"
echo
echo "## parity"
git rev-list --left-right --count HEAD...origin/main
git log -1 --format='%H %ci %s'
git status --porcelain
echo
echo "## product-source delta be640713..HEAD (cmd internal proto go.mod go.sum e2e)"
git diff --name-only be640713..HEAD -- cmd internal proto go.mod go.sum e2e | wc -l
echo
echo "## full delta be640713..HEAD (non .coding-hermes)"
git diff --name-only be640713..HEAD | grep -v '^\.coding-hermes/' 
echo
echo "## board counts at HEAD blob"
for f in tasks.jsonl events.jsonl; do
  echo -n "$f rows: "
  git show HEAD:.coding-hermes/board/$f | jq -c . 2>/dev/null | wc -l
done
echo
echo "## tasks: rows / distinct ids / duplicate ids (from HEAD blob)"
git show HEAD:.coding-hermes/board/tasks.jsonl | jq -r 'select(.id!=null)|(.id|tostring)' | sort > /tmp/d7_ids.txt
wc -l < /tmp/d7_ids.txt
sort -u /tmp/d7_ids.txt | wc -l
uniq -d /tmp/d7_ids.txt | head -20
echo
echo "## status tally (tasks, HEAD blob)"
git show HEAD:.coding-hermes/board/tasks.jsonl | jq -s '[.[].status] | group_by(.) | map({status:.[0], n:length})'
echo
echo "## events: rows + duplicate numeric/null id classes"
git show HEAD:.coding-hermes/board/events.jsonl | jq -c . | wc -l
git show HEAD:.coding-hermes/board/events.jsonl | jq -r 'select(.id==null)|"null"' | wc -l
git show HEAD:.coding-hermes/board/events.jsonl | jq -r 'select(.id!=null)|(.id|tostring)' | sort | uniq -d | head
echo
echo "## dogfood rows from this tick"
git show HEAD:.coding-hermes/board/tasks.jsonl | jq -c 'select((.id|tostring)|test("^DF-BUNKER-(136|137|138)$")) | {id,status,priority,worktree,branch,ac_len:((.acceptance_criteria//"")|length),files:(.files//null)}'
echo
echo "## events referencing those rows"
for id in DF-BUNKER-136 DF-BUNKER-137 DF-BUNKER-138; do
  echo -n "$id: "
  git show HEAD:.coding-hermes/board/events.jsonl | jq -r --arg i "$id" 'select((.task_id//"")==$i or (.id|tostring)==$i) | .event_type' | sort | uniq -c | tr '\n' ' '
  echo
done
echo
echo "## evidence dirs committed for this tick"
git ls-tree -r --name-only HEAD -- .coding-hermes/evidence/ | grep '2026-12-01-030309' | awk -F/ '{print $3}' | sort | uniq -c
echo
echo "## record artifacts present at HEAD"
for p in docs/dogfood/2026-12-01-operator-rbac.md docs/dogfood/diagnostics.md skills/bunker-usage/SKILL.md .coding-hermes/dogfood-log.md; do
  echo -n "$p: "; git cat-file -e "HEAD:$p" 2>/dev/null && echo present || echo MISSING
done
echo
echo "## AC pins"
grep -n 'agentLifecycleProcedures\|adminOnlyProcedures' internal/auth/rbac.go | head -5
grep -n 'outside the operator role' internal/auth/rbac.go | head -3
echo -n "GetSpawnProgress in rbac.go: "; grep -c 'GetSpawnProgress' internal/auth/rbac.go
grep -n 'statusDialTimeout *=' internal/cli/status.go
grep -n 'listDialTimeout *=' internal/cli/list.go
grep -n '#### Operators and RBAC' README.md
} > "$E/census.txt" 2>&1

tail -n 200 "$E/census.txt"

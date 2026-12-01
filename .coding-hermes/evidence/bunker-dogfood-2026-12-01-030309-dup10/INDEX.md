# Bunker dogfood — delivery 10 provenance receipt

Tick: `bunker-dogfood-2026-12-01-03-03-09`
Receipt generated: 2026-12-01T05:34Z
Verdict: `RECORDS-ONLY-DUPLICATE-FIRE` (no fresh product arm, no new row)

## Dispatch provenance

- This is the tenth recorded delivery of the tick label. `agent.log*` carries ten distinct `agent.turn_context` `history=0` lines, all in session `6dd66221-854d-4108-837b-d1d29e7995f8`:
  2026-11-30 22:03:21, 22:30:38, 22:50:20, 22:58:51, 23:18:49, 23:33:27, 23:45:41, 23:57:01, 2026-12-01 00:12:49, 00:27:37 EST.
- The 22:03:21 fire is the completed operator/RBAC product walk (run 37). Deliveries 2-9 are records-only receipts; delivery 2 closed both open clauses.
- Live scheduler API at 05:29Z: tick `bunker-dogfood-2026-12-01-03-03-09` remains `status=running`, `spawned_at=2026-11-30T22:03:09-05:00`, `completed_at=""`, with `tokens_in`, `tokens_out`, `cost_usd`, `commits`, `files_changed`, `nudge_count`, `worker_count` all zero. The close path has never received a completion signal (labelled inference; close path not observable from inside the lane).

## Tree and product delta

- Fresh `git fetch origin` immediately before census. `git rev-parse HEAD` = `616e00a315f084d93dc8baec6a21517079ca19d9` = `git rev-parse origin/main`.
- `git rev-list --left-right --count HEAD...origin/main` = `0	0`.
- Working tree `git status --porcelain=v1 --untracked-files=all` was empty before this receipt's evidence directory was created.
- `git diff --name-only be640713b57615dc1c5557d07d1d574952d42df8..HEAD -- cmd internal proto go.mod go.sum e2e` printed nothing. The product surface is byte-identical to the tree the covering install battery graded.

## Install leg (covered, not relaunched, not a silent pass)

- Re-read from the battery manifest itself: `~/.hermes/qa/evidence/bunker/qa-20261130T235022Z/manifest.json` has `evidence_rows=28`, `evidence_sha256=a9913be9e1d2b9ede4c13096eb168ef8287fafb47386588b08063db09b6f31e6`.
- That battery's own `target-binding` row: `status=OK`, `head=be640713b57615dc1c5557d07d1d574952d42df8`, `identity_source=origin-remote`, `repo=bunker`, `remote=git@github.com:deployBunker/bunker.git`.
- Since the product delta above is empty, this battery still grades this tree. No battery was due and none was launched.

## Board census (committed blob at the tip)

- `git show HEAD:.coding-hermes/board/tasks.jsonl`: 1024 rows / 1024 distinct ids / zero duplicate task ids.
- Status census: 777 complete, 215 pending, 25 done, 3 blocked, 1 each closed/completed/in_progress/review.
- `git show HEAD:.coding-hermes/board/events.jsonl`: 1962 rows. Pre-existing legacy event classes remain (numeric id `1211` twice; 37 id-less rows), counted separately and not introduced here.
- `boardctl -C .coding-hermes/board validate --fail-on dangling-dep`: `RESULT: OK (1006 warning(s))`; no duplicate task id.
- DF-BUNKER-136/137/138 each occur exactly once, all `pending`, `worktree=null`, `branch=null`. Events: 136 one `task_created`; 137 and 138 one `task_created` plus one `audit` each. No row filed, no row status changed.

## AC-pin decay check

- `internal/auth/rbac.go`: `agentLifecycleProcedures` at line 50/56, `adminOnlyProcedures` at line 72/76, fallback denial string at line 97; `GetSpawnProgress` still has zero matches in `rbac.go`.
- `internal/cli/status.go:156`: `const statusDialTimeout = 5 * time.Second` (design comment at line 140).
- `internal/cli/list.go:31`: `listDialTimeout = 3 * time.Second`.
- `README.md:492`: `#### Operators and RBAC (GAP-130)`.
- No drift; the three pending rows still describe live premises.

## Carried records defect

- DF-BUNKER-137's `reasoning` still cites `audit-operator-window.txt`, a filename absent from the committed evidence tree. The verbatim `GetSpawnProgress permission_denied` → `SpawnAgent ok` window is present in the committed delivery-1 evidence directory. Row premise is confirmed; pointer fix belongs to the owning foreman. Row text left as filed.

## Performance

- No user-facing operation was executed this fire, so no timing was measured and no PERF row is minted.
- Prior coverage stands: spawn 9-12.7 s warm (owned by PERF-022); exec/info/metrics/heartbeat sub-second; 5 s status dial bound and 3 s list bound are deliberate constants.

## Records

- DuckBrain key: `/dogfood/2026-12-01/tick-03-03-09-delivery10`, namespace `bunker`, record id `a9870ed3-feff-436e-b3ba-4344db477ac3`, partition `event/2026-12/`.
- Disk readback: one exact-key hit and one record-id hit in `/home/kara/duckbrain/namespaces/bunker/event/2026-12/current.jsonl`.
- Log entry appended to `.coding-hermes/dogfood-log.md` for this delivery.
- No product arm, board row, row status, source, visibility or permission changed; no credential minted; no agent spawned or destroyed.

## Unverified boundary

- Whether the tick-completion signal ever reaches the scheduler's close path: ten deliveries, row still running with zero telemetry (labelled inference).
- The 22:30:38 dispatch left no trace in board/log/evidence; unresolved from `agent.log` alone (carried from delivery 2).
- DF-BUNKER-137's dead pointer remains the owning foreman's item.

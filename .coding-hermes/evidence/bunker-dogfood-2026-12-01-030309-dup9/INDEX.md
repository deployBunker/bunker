# Evidence — bunker-dogfood-2026-12-01-030309-dup9 (delivery 9)

Delivery 9 provenance receipt for scheduler tick `bunker-dogfood-2026-12-01-03-03-09`.
Records-only: no fresh product arm, no rows, no row-status change, no source change.

## Facts re-derived this fire (not inherited)

- Delivery census: 9 `agent.log` `agent.turn_context` history=0 lines carry the label
  (22:03:21, 22:30:38, 22:50:20, 22:58:51, 23:18:49, 23:33:27, 23:45:41, 23:57:01 EST on
  2026-11-30, plus 00:12:49 EST 2026-12-01 = this fire's own dispatch stamp). All in
  session `6dd66221-854d-4108-837b-d1d29e7995f8`; model labels vary, the session id does
  not. This fire is delivery 9.
- Dispatch plane, read live from the scheduler API at fire start: tick row
  `status=running`, `spawned_at=2026-11-30T22:03:09-05:00`, `completed_at` empty, and
  tokens_in/out, cost, commits, files_changed, nudge_count, worker_count all `0` after
  nine deliveries. Nine deliveries of one tick label in ~2.25h is scheduler
  duplicate-dispatch evidence for the scheduler owner, not a bunker product row.
- Product delta: `git diff --name-only be640713..HEAD -- cmd internal proto go.mod go.sum e2e`
  prints nothing (exit 0, empty). HEAD `06e04828` == `origin/main`, parity
  `0 0` after a fresh `git fetch origin main`. Working tree clean before this fire's
  evidence dir.
- Install leg: covered, not relaunched. Battery manifest
  `~/.hermes/qa/evidence/bunker/qa-20261130T235022Z/manifest.json`: 28 evidence rows,
  sha256 `a9913be9e1d2b9ede4c13096eb168ef8287fafb47386588b08063db09b6f31e6`; its own
  `target-binding` row (read this fire) names `head=be640713b57615dc1c5557d07d1d574952d42df8`
  and `identity_source=origin-remote`. Tally re-counted this fire from `evidence.jsonl` in
  the manifest's own unit: **13 OK / 5 FAIL / 3 INFO / 2 N/A / 2 SKIPPED / 2 UNVERIFIED /
  1 WARN = 28** (delivery 7's correction reproduced; run 37's original 25-token summary
  stays corrected). `fresh-install OK`, `upgrade OK`. Not a silent pass; no new battery.
- Board, from the committed blob at `origin/main` (fetched this fire):
  `tasks.jsonl` 1024 rows / 1024 distinct ids / zero duplicate task ids; statuses from
  the committed blob: 777 complete, 215 pending, 25 done, 3 blocked, 1 each
  closed/completed/in_progress/review. `events.jsonl` 1962 rows with the two pre-existing
  legacy duplicate-id classes (numeric id `1211` twice; 37 id-less rows), counted
  separately — not introduced by this lane. DF-BUNKER-136/137/138 each occur exactly
  once, all `pending`, `worktree=null`, `branch=null`, acceptance criteria present
  (739/582/530 chars). `boardctl validate -C .coding-hermes/board` → `RESULT: OK
  (1006 warning(s))`; warnings are the pre-existing canon/legacy classes and none names a new id.
- AC pins re-grepped at this HEAD: `internal/auth/rbac.go` carries the default-deny
  role tables and fallback denial still (delivery 2's line anchors); `GetSpawnProgress`
  has ZERO matches in `internal/auth`; `internal/cli/status.go:156` still declares
  `statusDialTimeout = 5 * time.Second` (comment line 140), `internal/cli/list.go:31`
  still declares `listDialTimeout = 3 * time.Second`. No drift; the three pending rows
  still describe live premises.
- Dead-pointer record (first named delivery 7, re-derived here): DF-BUNKER-137's
  `reasoning` still cites "arm `audit-operator-window.txt` in the evidence dir"; that
  filename is not in the committed tree. The verbatim record lives in the committed
  files `14-…audit…` sibling files under
  `.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309/arms/` — specifically the
  master audit window arm (GetSpawnProgress permission_denied before SpawnAgent ok).
  Left for DF-BUNKER-137's owning foreman; row text untouched.
- Performance: no PERF row. No user-facing operation was measured this fire; run 37's
  numbers stand (spawn 9–12.7 s owned by PERF-022; sub-second exec/info/metrics/heartbeat;
  5 s status dial bound). A records-only receipt is not evidence for a new timing.
- Unverified carried: whether the tick-completion signal ever reaches the scheduler's
  close path (nine delivered dispatches, tick row still running with zero telemetry —
  labelled inference; the close path is not observable from inside the lane). The
  22:30:38 dispatch left no trace in board/log/evidence (delivery 2's answer stands
  unchanged).

## This fire's records

- DuckBrain run key `/dogfood/2026-12-01/tick-03-03-09-delivery9` in namespace `bunker`
  (record id quoted in the entry; verified once on the partition file).
- This INDEX. No rows, no status changes, no source code, no visibility/permission
  change, no credential minted, no agent spawned or destroyed.

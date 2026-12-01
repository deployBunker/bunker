# bunker-dogfood-2026-12-01-03-03-09 delivery 8 (records-only provenance receipt)

Fire identity: the 23:57:01 EST dispatch of tick `bunker-dogfood-2026-12-01-03-03-09`.
Census: 8 `agent.log` `agent.turn_context` history=0 lines carry the label (22:03:21,
22:30:38, 22:50:20, 22:58:51, 23:18:49, 23:33:27, 23:45:41, 23:57:01 — all session
6dd66221). This fire is the last of these.

Read-only product arm: none. Run 37's operator/RBAC walk remains this tick's completed
product arm; every open clause it left was answered by deliveries 2-7, so this delivery is
the provenance receipt only. No fresh surface invented, no walk re-run, no row minted.
Performance: no user-facing operation measured; no PERF row.

## Contents
- `parity.txt` — HEAD a8d2d8f4 == origin/main, 0/0 after a fresh fetch; worktree clean except this evidence dir.
- `tick-row.json` — live scheduler tick row: status=running, spawned 2026-11-30T22:03:09-05:00, completed_at null, zero telemetry after 8 deliveries.
- `census.txt` — tasks.jsonl 1024 rows / 1024 distinct ids / zero duplicate task ids; events.jsonl 1962 rows (id 1211 2x, 37 id-less rows; both pre-existing).
- `rows-136-138.jsonl` — owned rows' live fields (all pending, worktree/branch null, one create event each).
- `row-pointer-check.md` — DF-BUNKER-137's dead pointer is still unresolved at this tip.
- `product-source-delta.txt` — `be640713..HEAD` has no cmd/internal/proto/go.mod/go.sum/e2e path.
- `install-coverage.txt` — battery at `~/.hermes/qa/evidence/bunker/qa-20261130T235022Z` (28 rows, sha256 a9913be9...f31e6, target-binding head be640713) still grades this tree; covered, not relaunched, not a silent skip.

## Dispositions
- No board row, no status change, no audit event appended (lane rule: never modify board state).
- DuckBrain key: `/dogfood/2026-12-01/tick-03-03-09-delivery8`, id 3cd826a4-7ccf-4f92-a0d7-8d9120b7743c,
  verified on disk in `namespaces/bunker/event/2026-12/current.jsonl` line 1 (one key hit, id hit).
- No source changed, no visibility or permission changed, no credential minted, no agent spawned or destroyed.

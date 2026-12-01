# Dogfood delivery 18 — bunker-dogfood-2026-12-01-03-03-09 (records-only provenance receipt)

Tick: `bunker-dogfood-2026-12-01-03-03-09`
Dispatch: 2026-12-01 04:12:02 EST (09:12:02Z), `agent.log` `agent.turn_context` `history=0`
line, session `6dd66221-854d-4108-837b-d1d29e7995f8`. Delivery ordinal: **18** of this tick
label (18 unique `turn_context` timestamps, 2026-11-30 22:03:21 → 2026-12-01 04:12:02,
`dispatch-census.txt`).
Verdict: **RECORDS-ONLY-DUPLICATE-FIRE** — product surface unchanged since the covering
install battery's graded tree, no fresh arm justified.

## Why this is not a fresh product arm

- `product-delta.txt` is **empty (0 bytes)**, re-derived this fire at the NEW tip:
  `git diff --name-only 53399d7a0fc011174caf82d612453a602edfcbc0..4bd88d92 -- cmd internal
  proto go.mod go.sum e2e`. A sibling landed two board-only commits mid-fire
  (`467067e6`, `4bd88d92` — bunker-foreman tick `06-54-43` close-out of SURF-019 rework v2;
  one board row + two events + `.gitreins/tasks.yaml`), so the prior receipt's HEAD sentence
  was already stale; the product allowlist delta was re-computed at the sibling's tip, not
  inherited.
- Every surface this tick has walked is recorded: operator/RBAC walk (deliveries 1-2, report
  `docs/dogfood/2026-12-01-operator-rbac.md`), fresh-machine install battery (delivery 11),
  the `status` vs `list` agent-count divergence on `bunker-las-03` (delivery 15 → row
  `DF-BUNKER-139`), read-verb timings (delivery 17). No open clause remains on any walked
  surface.

## Dispatch plane (the actionable fact — carried clause answered)

`tick-row.json` re-read from `http://127.0.0.1:9090/api/v1/ticks?limit=500`:

| field | value |
|---|---|
| status | `failed` (terminal) |
| spawned_at | `2026-11-30T22:03:09-05:00` |
| completed_at | `2026-12-01T01:03:28-05:00` |
| dispatch_outcome / reason | `no` / `unavailable` |
| error | `gateway HTTP 502 and exec fallback disabled: gateway POST: HTTP 502: timed out` |
| tokens_in / out / cost / nudge_count / worker_count | all 0 |

Delivery 17's open question — whether the failed tick keeps re-driving — is ANSWERED: yes.
The label re-delivered 4 more times after that row was written, always into the ONE session
id `6dd66221`, and the scheduler minted no new tick rows for the lane since (the three
bunker-dogfood tick rows `22-01-19` / `22-44-36` / `03-03-09` are all `failed` with the
identical error). Mechanism stated as inference (retry/close path not observable from inside
the lane): the re-drive keeps serving the same tick id without updating its dispatch state.
Fresh census for the owner row **`OPS-002`**: 18 failed/timeout `bunker-*` ticks in the
500-row ticks window (`bunker-failed-ticks.tsv`), this lane contributing 3 of them; an audit
event (id `1795277313244535950`) was appended to `OPS-002` with these facts. No new row
minted, no row status touched.

## Tree and board (from the committed blob at the tip)

- HEAD at capture `4bd88d92` == `origin/main`, `rev-list --left-right --count` = `0 0`
  (`head.txt`, `remote-main.txt`, `parity.txt`). Working tree CLEAN prior to this fire's
  additions; `tree-state.txt` empty. The ` M .gitreins/tasks.yaml` the prior entries carried
  was index stat dirt — `git diff` empty; sibling `4bd88d92` itself updates that file.
- `tasks.jsonl` 1025 rows / 1025 distinct ids / 0 duplicate ids; status spread identical to
  deliveries 16-17 (`board-census.json`).
- `boardctl validate -C .coding-hermes/board --fail-on dangling-dep` → `RESULT: OK (1005
  warning(s))`, rc=0, `0 [error]` lines (`board-validate-errors.txt`, `-tail.txt`).
- `DF-BUNKER-136/137/138/139` each occur once, all `pending`, `worktree=null`,
  `branch=null` at `4bd88d92`.

## AC pins re-grepped at 4bd88d92 (`ac-pins.txt`) — no drift

`README.md:492` `#### Operators and RBAC (GAP-130)`; `operatorDeniedReason`
`internal/auth/rbac.go:90` (applied `:119`); zero `GetSpawnProgress` hits under
`internal/auth/` (DF-BUNKER-137 premise still live); `statusDialTimeout`
`internal/cli/status.go:156`; `listDialTimeout` `internal/cli/list.go:31`; red-proof commit
`78bb5cc7` reachable (the SURF-019 spike merge); `countRegistered` `internal/agent/inventory.go:452`,
tracker-backed `ListAgents` anchor unchanged in `internal/server/service.go`.

## Install leg: covered, not relaunched, not a silent pass

`install-coverage.txt` re-derives coverage from the battery ledger itself:
`~/.hermes/qa/evidence/bunker/qa-20261201T063127Z/` (`bunker-qa.sh`), evidence sha256
`f0fb8000…f1e7ea`, `fresh-install` = **OK** on a clean agent, `target-binding` = OK at
graded tree `53399d7a`. Product delta since that tree empty → no battery due. Every FAIL
class in that ledger already has a pending owner row; none re-filed.

## Performance — honestly empty

Read verbs were timed by delivery 17 on a byte-identical product tree:
`status --server bunker-las-03` 1.13 s; `list --server bunker-las-03 --status all` 0.38 s;
`list --status all` 0.42 s (all rc=0, ~16.6 GB maxrss none, single cold invocations). Nothing
a user would feel → no profile warranted, **no PERF row filed**. `PERF-022` spawn numbers
(9-12.7 s) stand and were not re-timed.

## Carried items (unchanged, not re-filed)

- `DF-BUNKER-137`'s `reasoning` still cites absent `audit-operator-window.txt`; real artefacts
  under `.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309/arms/`. Owning foreman's fix.
- Root-only state of the 4 registry-only records behind `DF-BUNKER-139` remains unproven from
  the controller.
- Deliveries 13 and 14 left no log entry, evidence dir or commit — with this fire the log
  accounts 18 of 18 deliveries (`dispatch-census.txt`).

## Files in this directory

`INDEX.md` (this file), `dispatch-census.txt`, `tick-row.json`, `project-row.json`,
`head.txt`, `remote-main.txt`, `parity.txt`, `tree-state.txt`, `product-delta.txt`,
`board-census.json`, `board-validate-errors.txt`, `board-validate-full.txt`,
`board-validate-tail.txt`, `bunker-failed-ticks.tsv`, `install-coverage.txt`,
`install-verify.txt`, `ac-pins.txt`.

No source change, no product data change, no row filed, no row status changed, no visibility
or permission change, no credential minted, no agent spawned or destroyed by this lane.

ch:trace tick=bunker-dogfood-2026-12-01-03-03-09 evidence=.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309-dup18/ verdict=RECORDS-ONLY-DUPLICATE-FIRE

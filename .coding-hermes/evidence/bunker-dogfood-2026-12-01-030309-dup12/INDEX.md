# Bunker dogfood — delivery 12 (records-only duplicate-fire receipt)

Tick: `bunker-dogfood-2026-12-01-03-03-09`
Receipt generated: 2026-12-01T07:05Z
Verdict: `RECORDS-ONLY-DUPLICATE-FIRE`

## Dispatch provenance

- `agent.log*` carries **12** `agent.turn_context` `history=0` lines for this tick label, all in session `6dd66221-854d-4108-837b-d1d29e7995f8`: 2026-11-30 22:03:21, 22:30:38, 22:50:20, 22:58:51, 23:18:49, 23:33:27, 23:45:41, 23:57:01; 2026-12-01 00:12:49, 00:27:37, 00:45:08, and this fire at 01:51:03 EST (06:51:03Z). `gateway.log*` answers 0 hits, so `agent.log` is the dispatch family on this api_server host.
- The live project API (`project.json`) says the tick row is **failed**: `status=failed`, `completed_at=2026-12-01T01:03:28-05:00` (06:03:28Z), `error="gateway HTTP 502 and exec fallback disabled: gateway POST: HTTP 502: timed out"`, `tokens_in=0`, `tokens_out=0`, `cost_usd=0`, `nudge_count=0`, `worker_count=0`, while recording `commits=19`, `files_changed=120`. This fire's turn stamp (06:51:03Z) is **after** that close, so this is a post-close redelivery of an already-failed tick, not a fresh assignment. Project row remains `enabled=true`.
- Duplicate-dispatch/close-plane evidence belongs to the scheduler owner; it is not a bunker product row and no row is filed for it.

## Tree and product delta

- Fresh `git fetch origin main`; HEAD `abaf1bb0bf69508097a698899b7ea45c9ae7aecd` == `origin/main` (`git rev-list --left-right --count HEAD...origin/main` = `0 0`), working tree clean.
- Product allowlist diff `53399d7a0fc011174caf82d612453a602edfcbc0..HEAD` over `cmd internal proto go.mod go.sum e2e` is **empty**.
- The wider path check `53399d7a..HEAD` excluding `.coding-hermes` and `.gitreins` is also empty. Commits after the graded tip are records/board only: `00fc9c4d` (SURF-013 closeout + wave manifest), `c870d773` (foreman board event), `abaf1bb0` (delivery 11 receipt). No product-code path moved.
- No `REBASE_HEAD` / `MERGE_HEAD` / `CHERRY_PICK_HEAD` operation marker was present; `git status --short` was empty at census.

## Install leg (covered, not re-run, not a silent pass)

- Delivery 11 ran the fresh-machine battery at product tip `53399d7a0fc011174caf82d612453a602edfcbc0`: `target-binding status=OK head=53399d7a... identity_source=origin-remote remote=git@github.com:deployBunker/bunker.git`.
- `fresh-install` = **OK**: clean `bunker-mvp` agent `98c6b1f4` (Go 1.27.4) compiled the tree with `go build ./...` and empty module cache. `collect` = OK; agent was destroyed and is absent from `bunker list`.
- Evidence: `~/.hermes/qa/evidence/bunker/qa-20261201T063127Z/evidence.jsonl` and the committed copy `.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309-dup11/battery-launch.jsonl`, both sha256 `f0fb8000f666a326a192f032999c19bb53e68753099a49adab634a2f80f1e7ea`; 29 rows / 26,911 bytes. Tally: **14 OK / 7 FAIL / 2 INFO / 2 N/A / 2 SKIPPED / 1 UNVERIFIED / 1 WARN**.
- The surviving FAILs already have owner rows: lint -> QA-BUNKER-102; clean-machine tests -> DF-BUNKER-129; ci-act -> QA-BUNKER-094; upgrade -> QA-BUNKER-101; chaos-disconnect/corruption/resource -> QA-BUNKER-095/115/121.
- Transport re-probed this fire: `bunker-qa.sh status` at 07:05:16Z reports `server bunker-mvp`, `bunkerd=active docker=yes act=no uidmap=yes`; `bunker-qa.sh resolve` with the repo identity prints `/home/kara/deployBunker/bunker` and exits 0. The deferral is therefore not host/credential unavailability — it is product-surface identity with delivery 11's graded tree.

## Board census (committed tip)

- `tasks.jsonl`: 1024 rows / 1024 distinct ids / zero duplicate ids; statuses: 778 complete, 214 pending, 25 done, 3 blocked, 1 in_progress, 1 closed, 1 completed, 1 review.
- `events.jsonl`: 1965 rows; legacy classes unchanged (id `1211` twice; 37 id-less rows).
- `boardctl validate --fail-on dangling-dep`: `RESULT: OK (1006 warning(s))`, none naming a new id.
- DF-BUNKER-136/137/138 each once, all `pending`, `worktree=null`, `branch=null`; criteria lengths 739/582/530.

## AC-pin decay check

- `internal/auth/rbac.go`: lifecycle table at 50/56 (`agentLifecycleProcedures`), admin-only table at 72/76 (`adminOnlyProcedures`), `operatorDeniedReason` at 90-98 with the default-deny return at 97, and `agent:self` denial at 125; `GetSpawnProgress` has zero hits under `internal/auth`.
- `internal/cli/status.go:156` `statusDialTimeout = 5 * time.Second`; `internal/cli/list.go:31` `listDialTimeout = 3 * time.Second`.
- `README.md:492` `#### Operators and RBAC (GAP-130)`.
- No drift; the three pending rows still describe live premises.

## Carried records defect

- DF-BUNKER-137's `reasoning` still cites `audit-operator-window.txt`, which is absent from the committed evidence tree. The verbatim `GetSpawnProgress permission_denied` -> `SpawnAgent ok` window is in the committed delivery-1 evidence directory (`arms/17-master-audit-operator-window.out` and `arms/22-audit-operator-window-extract.txt`). The pointer fix belongs to the owning foreman; row text is left as filed.

## Sibling state (left running)

- `bunker-mvp` currently has four agents: `96af9a35` (created 04:21:37Z), `cf-node`, `b9d9dc9b` (created 06:36:15Z, TTL 10:36:15Z), `ci-e2e-01`.
- `b9d9dc9b` is not named by this tick's logs or evidence and was not created by this lane this fire. It is a foreign co-present agent; left intact, not touched.

## Performance

- No user-facing operation was measured this fire and no PERF row is minted. Delivery 11's install compile took ~36 s on a clean 4-core agent; that is provisioning cost, not a request-path measurement. Existing `PERF-022` spawn numbers (9-12.7 s) and the sub-second exec/info/metrics/heartbeat observations stand. A records-only receipt is not evidence for a new timing.

## Records and write scope

- Evidence directory: `.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309-dup12/` (`INDEX.md`, `dispatch-census.txt`, `tree.txt`, `install-coverage.txt`, `board-census.json`, `ac-pins.txt`, `sibling-agent.txt`, `project.json`, `performance.txt`).
- Dogfood log entry appended for this delivery; commit is path-limited to the log and this evidence directory.
- DuckBrain record key `/dogfood/2026-12-01/tick-03-03-09-delivery12` in namespace `bunker`, written after the receipt commit and read back.
- No source, board row/status, visibility or permission change; no credential minted; no agent spawned or destroyed; the foreign agent `b9d9dc9b` was left running.

## Unverified

- Whether the scheduler's close path will stop redelivering this failed tick: the row is already failed and this delivery arrived 48 minutes after `completed_at`; the retry/requeue mechanism is not observable from inside the lane (labelled inference).
- The 22:30:38 dispatch still left no trace in board/log/evidence; carried from delivery 2.
- DF-BUNKER-137's dead pointer remains the owning foreman's item.

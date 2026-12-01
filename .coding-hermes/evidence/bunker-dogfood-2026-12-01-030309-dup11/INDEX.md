# Bunker dogfood — delivery 11 (install arm, product delta landed mid-fire)

Tick: `bunker-dogfood-2026-12-01-03-03-09`
Receipt generated: 2026-12-01T06:45Z
Verdict: `INSTALL-FRESH-PASS-ON-LANDED-PRODUCT-DELTA`

## Dispatch provenance

- Eleventh recorded delivery of the tick label: eleven `agent.turn_context` `history=0` lines, all session `6dd66221-854d-4108-837b-d1d29e7995f8`, 2026-11-30 22:03:21 through 2026-12-01 00:45:08 EST. This is the 00:45:08 dispatch.
- Live scheduler row at fire end: `status=running`, `spawned_at=2026-11-30T22:03:09-05:00`, `completed_at=""`, `tokens_in/out`, `cost_usd`, `commits`, `files_changed`, `nudge_count`, `worker_count` all zero after eleven deliveries. Close path not observable from inside the lane (labelled inference). Scheduler duplicate-dispatch evidence, not a bunker product row.

## Tree and why this became an install arm

- At 06:03Z: HEAD `3cc401c6e9fad61f07f8868ff8a4d9bf8d484a1d` = origin/main, product delta `be640713..HEAD` empty.
- Mid-fire the bunker foreman landed and pushed `8fbbe3a7` (`imagespec: add build-essential to the stock userland (SURF-013)`), then two board-only commits (`53399d7a` harvest, `00fc9c4d`/`c870d773` SURF-013 closeout). At receipt end HEAD `c870d773c48604e70d5f38876b99d783378ea6f6` = origin/main (`rev-list` `0 0`); product delta `53399d7a..c870d773` is empty.
- Product delta at the graded tip `53399d7a` over `be640713..53399d7a`: `internal/imagespec/parse.go`, `internal/imagespec/spec.go`, `internal/imagespec/stock_toolchain_test.go`.
- The earlier "covered by qa-20261130T235022Z" reading was true only for `3cc401c6`; it is **void** for `53399d7a`. Hence a fresh battery.

## Install leg (fresh machine, at 53399d7a)

- Command: `BUNKER_QA_EVIDENCE=/home/kara/deployBunker/bunker/.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309-dup11/battery-launch.jsonl ~/.hermes/scripts/bunker-qa.sh launch /home/kara/deployBunker/bunker --keep`
- Agent `98c6b1f4` on `bunker-mvp`, created 06:09:16Z, 4 CPU / 4 GiB, Go 1.27.4 bootstrapped, launched battery 06:09:43Z.
- `target-binding`: `status=OK head=53399d7a0fc011174caf82d612453a602edfcbc0 identity_source=origin-remote repo=bunker remote=git@github.com:deployBunker/bunker.git`.
- **`fresh-install` = OK**: clean agent, empty module cache, `go build ./...` compiled the new tree (dependencies downloaded; no artifact expected).
- `go test ./internal/imagespec/ -count=1` on the controller: `ok github.com/deployBunker/bunker/internal/imagespec 0.029s`.
- Battery completed and collected: raw ledger 29 rows / 26,911 bytes, sha256 `f0fb8000f666a326a192f032999c19bb53e68753099a49adab634a2f80f1e7ea`; bundle `/home/kara/.hermes/qa/evidence/bunker/qa-20261201T063127Z` (`manifest.json` same hash, 29 rows).
- Tally: **14 OK / 7 FAIL / 2 INFO / 2 N/A / 2 SKIPPED / 1 UNVERIFIED / 1 WARN**.
- FAIL classes and existing owners: lint errcheck (`internal/apikey/store.go:93`, `internal/auth/mtls_test.go:269/277/369/377`, `internal/fsclient/...`) -> QA-BUNKER-102; clean-machine tests + ci-pass/ci-act host-capability and `internal/tunnel` -> DF-BUNKER-129 / QA-BUNKER-094; upgrade (`bunker-shim-tools==0.2.0` not installable) -> QA-BUNKER-101; chaos-disconnect/corruption/resource -> QA-BUNKER-095/115/121.
- No new board row: every surviving FAIL class already has an open owner row; filing would duplicate. No id minted.
- Destroy: `bunker destroy 98c6b1f4 --server bunker-mvp`; `bunker list --server bunker-mvp --status all` shows 4 agents, none `98c6b1f4`.

## Board census (committed blob at c870d773)

- `tasks.jsonl`: 1024 rows / 1024 distinct ids / **zero duplicate task ids**; 778 complete, 214 pending, 25 done, 3 blocked, 1 in_progress, 1 each closed/completed/review.
- `events.jsonl`: 1965 rows; legacy classes unchanged (id `1211` twice; 37 id-less rows).
- `boardctl validate --fail-on dangling-dep`: rc=0, `RESULT: OK (1007 warning(s))`.
- DF-BUNKER-136/137/138 each once, `pending`, unclaimed, criteria 739/582/530 chars.

## AC-pin decay check

- `internal/auth/rbac.go` 50/56 (`agentLifecycleProcedures`), 72/76 (`adminOnlyProcedures`), 97 fallback denial; `GetSpawnProgress` zero hits under `internal/auth`.
- `internal/cli/status.go:156` `statusDialTimeout = 5 * time.Second`; `internal/cli/list.go:31` `listDialTimeout = 3 * time.Second`; `README.md:492` `#### Operators and RBAC (GAP-130)`.
- No drift.

## Carried records defect

- DF-BUNKER-137 still cites `audit-operator-window.txt` (absent). Real artifacts: `.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309/arms/17-master-audit-operator-window.out` and `.../22-audit-operator-window-extract.txt`. Owning foreman's pointer fix; row text left as filed.

## Concurrent sibling writer

- `8fbbe3a7` is the foreman's SURF-013 product change, disclosed because it invalidated the early records-only reading.
- Foreman board/`.gitreins/tasks.yaml` dirty state was not edited and is not in this commit.

## Performance

- No PERF row. Install compile ~36 s on a clean 4-core agent; no headline user operation timed. A records/install receipt is not a new latency finding. `PERF-022` spawn numbers stand.

## Records

- Evidence directory: `.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309-dup11/` (`INDEX.md`, `census.json`, `battery-launch.jsonl`, `product-delta.txt`, `ac-pins.txt`, `dispatch-census.txt`, `sibling-writer.txt`, `tick-row.json`).
- Log entry updated in `.coding-hermes/dogfood-log.md`; verdict `INSTALL-FRESH-PASS-ON-LANDED-PRODUCT-DELTA`.
- DuckBrain corrected record: `/dogfood/2026-12-01/tick-03-03-09-delivery11-install` (supersedes `...-delivery11`).
- No source, board row/status, visibility or permission change; no credential minted; no agent left running.

## Unverified boundary

- Whether the tick-completion signal ever reaches the scheduler's close path: eleven deliveries, row still running with zero telemetry (labelled inference).
- The 22:30:38 dispatch left no trace in board/log/evidence; carried from delivery 2.
- DF-BUNKER-137's dead pointer remains the owning foreman's item.

# Bunker dogfood — delivery 16 records-only provenance receipt

- Tick: `bunker-dogfood-2026-12-01-03-03-09`
- Fire: 2026-12-01 03:21:30 EST (2026-12-01T08:21:30Z), session `6dd66221-854d-4108-837b-d1d29e7995f8`
- Receipt written: 2026-12-01 03:35:34 EST (2026-12-01T08:35:34Z)
- Target: `/home/kara/deployBunker/bunker` (canonical product), lane stand-in `/home/kara/.hermes/stand-in/dogfood/bunker`
- Verdict: `RECORDS-ONLY-DUPLICATE-FIRE`
- Product arm: **not run this fire**. No product code moved since the graded tree; the duplicate-fire doctrine applies: no new walk, no re-time, no row minted, no id used.
- Carried row: `DF-BUNKER-139` is still `pending` (P2), created 2026-12-01T08:16:19Z; this receipt does not re-file it.
- Install leg: covered, not relaunched. Fresh-machine battery `qa-20261201T063127Z` is bound to product commit `53399d7a`; `fresh-install=OK`, `target-binding=OK`, ledger sha256 `f0fb8000f666a326a192f032999c19bb53e68753099a49adab634a2f80f1e7ea`, 29 rows. Since then only records/docs landed, so no new battery was due.
- Performance: no new measurement and no PERF row. A duplicate fire with no product delta is not evidence for a new timing; delivery 15's stored read timings remain the last numbers.
- Integrity: `.gitreins/tasks.yaml` is modified in the shared checkout by another writer (SURF-019 status `in_progress` -> `complete`, completed_at 2026-12-01T08:16:53Z). It was not authored by this lane and was left untouched. Only this evidence directory and the dogfood log entry are written by this delivery.
- No source change, no board mutation, no repo visibility or permission change, no credential minted, no agent spawned or destroyed.

## Evidence files

- `dispatch-census.txt` — every logged `agent.turn_context` firing for this tick label.
- `tick-row.json` — live scheduler tick row.
- `tick-history.txt` — latest three `bunker-dogfood` tick rows.
- `project-row.json` — live scheduler project row (enabled state and failure counters).
- `tree.txt` — HEAD, parity with origin/main, status, product-delta and commit list.
- `git-status.txt` — porcelain status, including the foreign `.gitreins/tasks.yaml` edit.
- `product-delta.txt` — path diff from the graded product tree `53399d7a` to HEAD.
- `install-coverage.txt` — battery manifest, ledger identity and row tally.
- `install-manifest.json`, `install-evidence.sha256` — copied manifest and the ledger digest recomputed this fire.
- `board-census.txt`, `board-status-counts.txt`, `board-duplicate-ids.txt`, `board-events-census.txt` — current board counts and legacy event classes.
- `board-row-DF-BUNKER-139.json` — carried finding, still pending.
- `board-validate-tail.txt` — `boardctl validate --fail-on dangling-dep` result.
- `ac-pins.txt` — acceptance-criteria pins at this tip.
- `performance.txt` — why no PERF row is honest here, with the last measured numbers.
- `dogfood-log-tail-before.txt` — pre-append log tail and counts.

## Unverified

- Whether the failed tick will keep re-driving; the close/retry path is not observable from inside the lane. The tick row still says `status=failed` while this delivery is executing.
- The ownership of the pre-existing `.gitreins/tasks.yaml` edit; its timestamp matches an external SURF-019 task completion, but no lane attribution was proven.
- Whether the 4 registry-only agent records on `bunker-las-03` are live-but-lost, stopped, or expired. That remains the acceptance work on `DF-BUNKER-139`; the registry store is root-only.

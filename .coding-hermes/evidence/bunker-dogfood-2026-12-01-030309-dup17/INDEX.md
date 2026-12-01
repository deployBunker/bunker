# Dogfood delivery 17 — bunker-dogfood-2026-12-01-03-03-09 (records-only provenance receipt)

Tick: `bunker-dogfood-2026-12-01-03-03-09`
Dispatch: 2026-12-01 03:52:05 EST (08:52:05Z), `agent.log` `agent.turn_context` history=0 line,
session `6dd66221-854d-4108-837b-d1d29e7995f8`, model label `gpt-6.1-sol`.
Delivery ordinal: **17** of this tick label (`dispatch-census.txt`).
Verdict: **RECORDS-ONLY-DUPLICATE-FIRE** — product surface unchanged, no fresh arm justified.

## Why this is not a fresh product arm

- `product-delta.txt` is **empty**: `git diff --name-only 53399d7a0fc011174caf82d612453a602edfcbc0..HEAD -- cmd internal proto go.mod go.sum e2e`.
  The product tree is byte-identical to the tree the covering install battery graded.
- Every surface this tick has already walked is recorded, with no open clause:
  run 37 (operator/RBAC walk, delivery 1-2), delivery 11 (fresh-machine install battery), delivery 15
  (`status` vs `list` census divergence on `bunker-las-03` → row `DF-BUNKER-139`).
- The duplicate-fire doctrine therefore licenses a provenance receipt: no new walk, no re-time for a
  new finding, no row minted, no id used.

## Dispatch plane (the actionable fact)

Live re-read from `http://127.0.0.1:9090/api/v1/ticks?limit=500` at fire time (`tick-row.json`):

| field | value |
|---|---|
| status | `failed` |
| spawned_at | `2026-11-30T22:03:09-05:00` |
| completed_at | `2026-12-01T01:03:28-05:00` (06:03:28Z) |
| error | `gateway HTTP 502 and exec fallback disabled: gateway POST: HTTP 502: timed out` |
| tokens_in / tokens_out / cost_usd / nudge_count / worker_count | 0 / 0 / 0 / 0 / 0 |
| commits / files_changed | 19 / 120 |

Project row `bunker-dogfood` (`project-row.json`): `enabled=true`, `last_tick_status=failed`,
`consecutive_failures=1`, `infra_streak=3`, `cooldown_s=259200`, empty `disabled_at`/`disabled_by`.
The tick has been terminal-`failed` for ~2h50m and has since been re-driven 4 more times
(deliveries 14-17). The close/retry path is not observable from inside the lane; this is
scheduler-owner evidence, not a bunker product row.

## Tree and board (from the committed blob at the tip)

- HEAD `fc12c5ddb6085e2c9913421ec8d4f53253a394a8` == `origin/main`; `rev-list --left-right --count` = `0 0` (`tree.txt`).
- Working tree carried one pre-existing modification, `.gitreins/tasks.yaml`, not touched and excluded from this commit.
- `tasks.jsonl`: 1025 rows / 1025 distinct ids / zero duplicate task ids (`board-census.json`).
- `events.jsonl`: 1973 rows, 37 id-less legacy rows, one legacy duplicate numeric id `1211` — counted separately, none introduced here.
- `boardctl validate -C .coding-hermes/board --fail-on dangling-dep` → `RESULT: OK (1005 warning(s))`, rc=0 (`board-validate-tail.txt`).
- `DF-BUNKER-136/137/138/139` each occur once, all `pending`, `worktree=null`, `branch=null`.

## DF-BUNKER-139 premise re-verified read-only (no row touched)

Same minute, same ONLINE server (`bunker-las-03`, daemon 0.2.1, uptime 19d 11h):

```
bunker status --server bunker-las-03   ->  Agents: 0/8 ... (4 registered agents)
bunker list   --server bunker-las-03 --status all  ->  No agents found.
bunker list   --status all             ->  No agents found.   (default server resolves to bunker-las-03)
```

Divergence still live; identical mechanism to the filed row, so no duplicate row is minted.
Mechanism anchors re-grepped at this tip and unchanged (`ac-pins.txt`):
`internal/server/service.go:680` `ListAgents` (tracker-backed), `internal/agent/inventory.go:452`
`countRegistered` adding `m.registry.Live()` at `:464`.
What state the four registry-only records are in (live-but-lost / stopped-intact / expired) is still
unproven — `/var/lib/bunkerd/agents.jsonl` is root-only — and remains the owned probes on that row.

## Install leg: covered, not relaunched, not a silent pass

`install-coverage.txt` re-derives the coverage from the battery manifest itself this fire:
`~/.hermes/qa/evidence/bunker/qa-20261201T063127Z/` (`bunker-qa.sh`, 29 rows / 26,911 bytes,
evidence sha256 `f0fb8000…f1e7ea`), whose `target-binding` row says
`status=OK head=53399d7a0fc011174caf82d612453a602edfcbc0 identity_source=origin-remote`.
`fresh-install` = **OK** (`go build ./...` on a clean `bunker-mvp` agent with an empty module cache).
Tally in the ledger's own unit: **14 OK / 7 FAIL / 2 INFO / 2 N/A / 2 SKIPPED / 1 UNVERIFIED / 1 WARN = 29**.
Product delta since that target is empty, so no battery is due. Every FAIL class already has an owner
row (`QA-BUNKER-102` lint, `DF-BUNKER-129` clean-machine tests, `QA-BUNKER-094` ci-act,
`QA-BUNKER-101` upgrade, `QA-BUNKER-095/115/121` chaos).

## Performance

Three read verbs re-timed on the unchanged tree (`performance.txt`), single cold invocation each:
`status --server bunker-las-03` 1.13 s / 16,568 KB; `list --server bunker-las-03 --status all`
0.38 s / 16,624 KB; `list --status all` 0.42 s / 16,684 KB. Nothing a user would feel; no profile
warranted and **no PERF row filed**. `PERF-022` spawn numbers (9-12.7 s) stand and were not re-timed.

## Carried items (unchanged, not re-filed)

- `DF-BUNKER-137` still cites absent `audit-operator-window.txt`; the real artefacts are
  `.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309/arms/17-master-audit-operator-window.out`
  and `.../arms/22-audit-operator-window-extract.txt`. Owning foreman's fix.
- Deliveries 13 (02:17:08) and 14 (02:28:43) still left no log entry, evidence dir or commit.
- `bunker-las-03` disk at 84% (185.8 / 220.6 GB) and `/tmp` HOST-SHARED (pam_namespace drop-in missing) —
  both already disclosed by prior fires; observations, not new rows.

## Files in this directory

`INDEX.md` (this file), `dispatch-census.txt`, `tick-row.json`, `project-row.json`, `head.txt`,
`remote-main.txt`, `parity.txt`, `tree.txt`, `product-delta.txt`, `board-census.json`,
`board-validate-tail.txt`, `install-coverage.txt`, `manifest.json`, `ac-pins.txt`,
`status-las03.txt`, `status-las03.time`, `list-las03.txt`, `list-las03.time`, `list-default.txt`,
`list-vs-census.txt`, `performance.txt`.

No source change, no board row, no row-status change, no visibility or permission change,
no credential minted, no agent spawned or destroyed by this lane.

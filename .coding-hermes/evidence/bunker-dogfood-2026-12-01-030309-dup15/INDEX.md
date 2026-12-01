# bunker-dogfood-2026-12-01-03-03-09 — delivery 15 evidence index

Tick: `bunker-dogfood-2026-12-01-03-03-09` (scheduler row status `failed`, see `tick-row.json`)
Fire: 15th delivered dispatch of this tick label, 2026-12-01T02:54:15 EST (07:54Z)
Product tree: `/home/kara/deployBunker/bunker` at `78bb5cc7e75c7a77fa00f48e2b47cc45ffa14d6e` == `origin/main`
CLI under test: shipped `./bunker`, `bunker version` = **0.4.0**, built 2026-11-29 05:16 (20,970,317 bytes)
Daemon probed: `bunker-las-03`, daemon Version **0.2.1** (CLI/daemon skew noted below)
Verdict: **PRODUCT-ARM + ONE ROW FILED** (`DF-BUNKER-139`), install leg covered (not relaunched, not skipped)

## 1. Dispatch census (this tick has been delivered fifteen times)

`agent.log*` carries **15** `agent.turn_context` history=0 lines for the label, all in session
`6dd66221-854d-4108-837b-d1d29e7995f8`; `gateway.log*` answers zero, so `agent.log` is the dispatch
family on this api_server host. Stamps (EST): 22:03:21, 22:30:38, 22:50:20, 22:58:51, 23:18:49,
23:33:27, 23:45:41, 23:57:01 (Nov 30); 00:12:49, 00:27:37, 00:45:08, 01:51:03, 02:17:08, 02:28:43,
02:54:15 (Dec 1). Full list with per-delivery model labels: `dispatch-census.txt`.

Delivery→entry map (built by pairing each stamp with the committed log entry that records it):

| delivery | stamp | recorded? |
|---|---|---|
| 1 | 22:03:21 | yes — operator/RBAC walk (run 37) |
| 2 | 22:30:38 | yes — but the entry states this dispatch itself left no board/log/evidence trace |
| 3–12 | 22:50:20 … 01:51:03 | yes — deliveries 3,4,5,6,7,8,9,10,11,12 |
| **13** | **02:17:08** | **NO — no log entry, no evidence dir, no commit** |
| **14** | **02:28:43** | **NO — no log entry, no evidence dir, no commit** |
| 15 | 02:54:15 | this fire |

Twelve entries exist for this label (`.coding-hermes/dogfood-log.md`, `grep -c 'delivery 13|14|15'` = 0
before this one). Deliveries 13 and 14 are undocumented: no `dup13`/`dup14` evidence directory, and no
commit in the window (git log shows `89e5554c` delivery 12 at 02:13:17, then the foreman landings at
02:42:50 / 02:57:08 / 02:57:31). They are named here rather than silently inherited as "twelve fires".

Dispatch plane, re-read live (`ticks-500.json`, `tick-row.json`, `project-row.json`):
tick `status=failed`, `spawned_at=2026-11-30T22:03:09-05:00`, `completed_at=2026-12-01T01:03:28-05:00`,
`error="gateway HTTP 502 and exec fallback disabled: gateway POST: HTTP 502: timed out"`, yet
`commits=19 files_changed=120` with `tokens_in=0 tokens_out=0 cost_usd=0 nudge_count=0 worker_count=0`.
Project row: `enabled=true`, `last_tick_status=failed`, `consecutive_failures=1`, `infra_streak=3`,
not disabled. The three most recent bunker-dogfood ticks are ALL failed with that identical 502
(`03-03-09`, `22-44-36`, `22-01-19`, see `tick-history.txt`) — the dogfood lane lands work but its
close path never receives a completion signal, and the tick is then re-driven. That is
scheduler-owner material (not a bunker product row), reported here for the fifth fire running.

## 2. Tree and product delta

`tree.txt`. Parity `HEAD 78bb5cc7 == origin/main` (`rev-list --left-right --count` = `0	0`).
Product allowlist diff `53399d7a..HEAD` over `cmd internal proto go.mod go.sum e2e` is **EMPTY**: the
product surface is byte-identical to the tree the covering install battery graded.
Sibling commits landed mid-fire and are disclosed, not claimed: `5121cb4e` (docs: SURF-019 spike),
`a026712e` + `78bb5cc7` (foreman board/merge). None touches the allowlist.

## 3. The fresh arm — a user session against a live daemon (read-only)

Commands and full transcripts: `list-vs-census.txt`. Nothing was spawned, stopped or destroyed.

The probe a user performs ("is anything running?") produced two daemon surfaces disagreeing inside
the same minute on the same ONLINE server:

```
$ bunker status --server bunker-las-03
  Agents:   0/8
  Residue:  0 orphan users, 0 orphan homes, 0 orphan keys, 0 stale linger entries (4 registered agents)

$ bunker list --server bunker-las-03 --status all
bunker: reading server "bunker-las-03"
No agents found.
```

`--status all`, `--status stopped` and the bare form all answer "No agents found.". Code anchors read
(not modified): `internal/server/service.go:681` ListAgents sources `s.tracker.List()` only, while
`internal/agent/inventory.go:452` `countRegistered` = tracker + `registry.Live()`, rendered by
`internal/cli/status.go:604`. Root cause attribution is left to the owner: `/var/lib/bunkerd/agents.jsonl`
is root-only, so whether those 4 records are live-but-lost (SPAWN-REG-001 class), stopped-and-intact,
or expired (DF-BUNKER-116 class) is **not proven** and not claimed. Filed as `DF-BUNKER-139` (P2),
with a regression-test AC and a live-agreement AC.

## 4. Install leg — covered, not relaunched, never a silent pass

`install-coverage.txt`. Manifest `~/.hermes/qa/evidence/bunker/qa-20261201T063127Z/manifest.json`
(harness `bunker-qa.sh`) points at ledger `evidence.jsonl`, sha256
`f0fb8000f666a326a192f032999c19bb53e68753099a49adab634a2f80f1e7ea`, 29 rows / 26,911 bytes.
Re-counted this fire in the ledger's own unit: **14 OK / 7 FAIL / 2 INFO / 2 N/A / 2 SKIPPED /
1 UNVERIFIED / 1 WARN = 29**. `target-binding status=OK head=53399d7a… identity_source=origin-remote
remote=git@github.com:deployBunker/bunker.git`; `fresh-install=OK` (clean `bunker-mvp` agent on an empty
module cache, `go build ./...`). The product delta since `53399d7a` is empty, so no battery is due.
The FAILs keep their owners: QA-BUNKER-102 (lint debt), DF-BUNKER-129 (clean-machine test reds),
QA-BUNKER-094 (ci-act attribution), QA-BUNKER-101 (upgrade cell), QA-BUNKER-095/115/121 (chaos).

## 5. Board census (committed blob; workdir blob identical)

`board-census.txt`. `tasks.jsonl` 1025 rows / 1025 distinct ids / zero duplicate task ids (status
census: 778 complete, 212 pending, 25 done, 3 blocked, 4 in_progress, 1 each closed/completed/review;
the 1025th row is this fire's `DF-BUNKER-139`). `events.jsonl` 1973 rows: **37** rows carry no `id`
field (`jq -r 'select(has("id")|not)' | wc -l` counts pretty-printed OUTPUT LINES, not objects — 450
was a rig artefact of that mistake, re-counted properly here) and one legacy numeric duplicate `1211`.
`boardctl validate -C .coding-hermes/board --fail-on dangling-dep` → `RESULT: OK (1006 warning(s))`,
none naming a new id. DF-BUNKER-136/137/138 each present exactly once, `pending`, unclaimed
(ac 739/582/530); 136 has one `task_created` event, 137/138 have `task_created` + one `audit` each.
`DF-BUNKER-139` has its `task_created` event.

## 6. AC pins re-derived at 78bb5cc7 (no drift)

`ac-pins.txt`: `internal/auth/rbac.go` lifecycle table at 50/56, admin-only table at 72/76, default-deny
return at 97; `GetSpawnProgress` = 0 hits under `internal/auth`; `internal/cli/status.go:156`
`statusDialTimeout = 5 * time.Second`; `internal/cli/list.go:31` `listDialTimeout = 3 * time.Second`;
`README.md:492` `#### Operators and RBAC (GAP-130)`.

Carried records defect, re-derived and still unresolved: `DF-BUNKER-137`'s `reasoning` cites
`audit-operator-window.txt`, which is absent from the committed tree; the real artefacts are
`.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309/arms/17-master-audit-operator-window.out`
and `.../arms/22-audit-operator-window-extract.txt`. Not rewritten here — it belongs to the row's
owning foreman.

## 7. Performance (Step 2b) — measured, no PERF row

`performance.txt`. Read-path numbers at this tip, `/usr/bin/time -f 'WALL=%e MAXRSS_KB=%M rc=%x'`:

| operation | wall | maxrss | rc |
|---|---|---|---|
| `bunker list --server bunker-las-03` (first call) | 0.63 s | 17,136 KB | 0 |
| `bunker status --server bunker-las-03` (warm) | 0.48 s | 16,628 KB | 0 |
| `bunker status` (active server, warm) | 0.51 s | 16,824 KB | 0 |
| `bunker status --all` (7 registered servers, 3 unreachable) | 5.01 s | 20,852 KB | 2 |
| `bunker registry list` (local-file verb, non-root) | 0.00 s | 14,668 KB | 1 |

Nothing here is slow enough for a user to feel: every single-server read verb answers in ~0.5 s, and the
5 s aggregate is three unreachable hosts whose connect timeouts dominate, not product compute. No
profile was warranted, so **no PERF row was filed** — filing one would devalue the real ones. The
`rc=2` on `--all` is a client-config refusal, not a latency signal: `hermes-fleet-01` has a 62-hex
`cert_pin` (needs 64) and the CLI fails closed with a re-pin command.

## 8. Environment observations carried into the receipt only (no row)

- CLI 0.4.0 against daemon 0.2.1 on `bunker-las-03`; the `/tmp HOST-SHARED` warning (`pam_namespace`
  drop-in missing) is the documented version-gated behaviour of a pre-isolation daemon — the CLI
  reports it honestly rather than claiming isolation.
- `bunker status --all` on the control host prints the same daemon twice under two names
  (`karaHermes-mde-7840hs` and a second alias, identical URL and counters) and 13 orphan keys behind
  0 registered agents — the live premise of the pending `DF-BUNKER-117`, corroborated, not re-filed.
- Fleet inventory coverage is working as designed and loudly: 6 declared / 3 failing
  (`bunker-las-01` PORT_MISMATCH on :19090, `bunker-las-04` and `cube-las-00` UNREACHABLE), rc≠0.
- Disk 84% on las-03 — INFRA-BACKUP-003 territory, unchanged, no row here.

## 9. What this fire did NOT do

No source change, no visibility or permission change, no credential minted, no agent spawned, stopped
or destroyed, no existing row status touched. One new row filed (`DF-BUNKER-139`). The duplicate-fire
doctrine's other arms (re-running run 37's operator/RBAC walk, relaunching the install battery) were
correctly not repeated: the product tree is byte-identical to the graded one and delivery 1's walk left
no open clause. The one genuinely new observation — the census/list divergence on a host no earlier
fire of this tick had probed — is what made this a product arm instead of a bare provenance receipt.

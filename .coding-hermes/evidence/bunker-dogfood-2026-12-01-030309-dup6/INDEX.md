# Evidence — bunker-dogfood-2026-12-01-030309-dup6 (records-only delivery 6)

Tick `bunker-dogfood-2026-12-01-03-03-09`, sixth recorded delivery. This fire ran no
new product arm and filed no board row. The product arm remains run 37's operator/RBAC
walk; deliveries 2-5 were records-only receipts. This fire is the provenance receipt
for the sixth dispatch, with a live install-teardown re-check.

## Tree and dispatch plane

- Tested tree: HEAD `9ea3e8d245741610d57a6b1c84498691711dd50e`; `origin/main` is the
  same commit; `git rev-list --left-right --count HEAD...origin/main` = `0 0`;
  working tree clean, no `.git/index.lock`.
- Dispatch census: six `agent.turn_context` history=0 lines for the label, all in
  session `6dd66221-854d-4108-837b-d1d29e7995f8`:
  2026-11-30 22:03:21, 22:30:38, 22:50:20, 22:58:51, 23:18:49, 23:33:27 EST.
  This fire is the 23:33:27 dispatch (04:33Z).
- Scheduler tick row: `status=running`, `outcome` empty,
  `spawned_at=2026-11-30T22:03:09-05:00`, `completed_at` empty; `commits=0`,
  `files_changed=0`, `tokens_in=0`, `tokens_out=0`, `cost_usd=0.0`,
  `nudge_count=0`, `worker_count=0`. At 2026-12-01T04:39:36Z the tick was 1.61 h
  old. The close path has not received a completion signal after six deliveries
  (labelled inference; the close path is not observable from inside the lane).

## Product delta and install coverage

- The prior install battery's own `target-binding` row names tested head
  `be640713b57615dc1c5557d07d1d574952d42df8`.
- `git diff --name-only be640713..HEAD -- cmd internal proto go.mod go.sum e2e` is
  EMPTY. The only non-record delta since that tree is `.gitreins/tasks.yaml`,
  `Makefile`, `pyproject.toml`, `docs/dogfood/2026-12-01-operator-rbac.md`,
  `docs/dogfood/diagnostics.md`, and `skills/bunker-usage/SKILL.md`. No product
  source changed, so the battery still grades this product tree.
- Install battery: `~/.hermes/qa/evidence/bunker/qa-20261130T235022Z`, 28 rows,
  sha256 `a9913be9e1d2b9ede4c13096eb168ef8287fafb47386588b08063db09b6f31e6`,
  `fresh-install` OK, `upgrade` OK (v0.2.0 tree -> HEAD reinstall clean).
  Covered, not relaunched, and not silently passed.
- Teardown re-checked live: `bunker list --server dedi-2 --status all` -> rc=0
  `No agents found.`; `bunker info 0fcbbbbb --server dedi-2` -> rc=1 `not_found`.
  `bunker status --server dedi-2` -> ONLINE v0.2.1, Agents 0/50.
  `bunker-qa.sh status` -> `server bunker-mvp`, `bunkerd=active docker=yes act=no uidmap=yes`.
- Host disclosure for any future launch: `/tmp: HOST-SHARED` and
  `Net mode: shared ... NOT tenant isolation`. No launch this fire; a launch now
  would grade install-proven / isolation-UNVERIFIED on this host.

## Board state (committed blob at HEAD)

- `HEAD:.coding-hermes/board/tasks.jsonl` = 1024 rows, duplicate task ids NONE.
  Statuses: complete 777, pending 215, done 25, blocked 3, closed 1, completed 1,
  in_progress 1, review 1.
- `HEAD:.coding-hermes/board/events.jsonl` = 1962 rows. Pre-existing legacy
  hygiene: id `1211` appears twice and 37 rows have no id. `boardctl validate -C
  .coding-hermes/board` -> `RESULT: OK (1006 warning(s))`; no duplicate task id.
- `DF-BUNKER-136` P2, `DF-BUNKER-137` P3, `DF-BUNKER-138` P3 each occur exactly
  once, all `pending`, `worktree=null`, `branch=null`; acceptance criteria present
  at 739/582/530 chars. Event trail: one `task_created` each; 137 and 138 also
  carry one `audit` event. No row filed and no row status touched this fire.

## AC-pin decay check

- `internal/auth/rbac.go:56` still defines `agentLifecycleProcedures`; `:76`
  still defines `adminOnlyProcedures`; the fallback denial is still at `:97`.
- `git grep -n GetSpawnProgress HEAD -- internal/auth/rbac.go` returns no match
  (rc=1), so the progress RPC remains outside both role tables.
- `internal/cli/status.go:156` still declares `statusDialTimeout = 5 * time.Second`;
  `internal/cli/list.go:31` still declares `listDialTimeout = 3 * time.Second`;
  README `#### Operators and RBAC (GAP-130)` is still at line 492.
- No drift; the three pending rows still describe live premises.

## Performance

- No user-facing operation was measured this fire and no PERF row is minted.
  The walk's measured numbers stand: spawn 9-12.7 s (owned by `PERF-022`);
  sub-second exec/info/metrics/heartbeat; 5 s status dial bound. A records-only
  receipt is not evidence for a new timing.

## Records and hygiene

- No source changed, no board row status or ownership touched, no credential
  minted, no repo visibility or permission changed, no agent spawned or destroyed.
- No new integration report, diagnostics section, or usage-skill change: this fire
  produced no product finding.
- Repository writes: this evidence directory and one appended dogfood-log entry.
- `ch:trace tick=bunker-dogfood-2026-12-01-03-03-09 report=docs/dogfood/2026-12-01-operator-rbac.md evidence=.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309-dup6/ verdict=RECORDS-ONLY-DUPLICATE-FIRE`

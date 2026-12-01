# Evidence — bunker-dogfood-2026-12-01-030309-dup5 (records-only delivery 5)

Tick `bunker-dogfood-2026-12-01-03-03-09`, fifth recorded delivery. This fire ran no
new product arm: delivery 1 completed the operator/RBAC walk, delivery 2 closed its
two open clauses, and deliveries 3-4 were records-only receipts. This fire is the
provenance receipt for the fifth dispatch plus an install-citation correction.

## Tree and dispatch plane

- Tested HEAD: `877193983e723ccf55a8debab69e9a91ba75c686`; `origin/main` equals it;
  `git rev-list --left-right --count HEAD...origin/main` = `0 0`.
- Dispatch census: five `agent.turn_context` history=0 lines in `agent.log`, all in
  session `6dd66221-854d-4108-837b-d1d29e7995f8`, at 2026-11-30 22:03:21, 22:30:38,
  22:50:20, 22:58:51 and 23:18:49 local. `gateway.log*` carries zero lines for the
  label, so the counting family on this api_server host is `agent.log`.
- Scheduler tick row: `status=running`, `spawned_at=2026-11-30T22:03:09-05:00`,
  `completed_at=""`, and every telemetry counter zero after five deliveries. The
  close path has not received a completion signal; that close-path state is not
  observable from inside the lane (labelled inference).

## Product delta and install coverage

- The battery's own `target-binding` row names tested head
  `be640713b57615dc1c5557d07d1d574952d42df8`, not `b9b73189` as deliveries 2-4
  state. Record correction only; the product-source conclusion is unchanged.
- `git diff --name-only be640713..HEAD -- cmd internal proto go.mod go.sum e2e` is
  EMPTY. `git diff --name-only b9b73189..be640713` on the same allowlist is also
  empty, so either cited base names the same product bytes.
- The only non-record delta since `be640713` is `Makefile`, `pyproject.toml`,
  `docs/dogfood/2026-12-01-operator-rbac.md`, `docs/dogfood/diagnostics.md` and
  `skills/bunker-usage/SKILL.md` — the walk's own records and the Python shim pin.
- Install battery: `~/.hermes/qa/evidence/bunker/qa-20261130T235022Z`, manifest
  `evidence_rows=28`, `evidence_sha256=a9913be9e1d2b9ede4c13096eb168ef8287fafb47386588b08063db09b6f31e6`,
  `fresh-install` OK, `upgrade` OK. Covered, not relaunched, and not silently passed.
- Transport re-census at 04:25Z: `bunker list --server dedi-2 --status all` -> rc=0
  `No agents found.`; `bunker-qa.sh status` -> `server bunker-mvp`,
  `bunkerd=active docker=yes act=no uidmap=yes`.

## Board state (committed blob)

- At census tip `877193983e`: `HEAD:.coding-hermes/board/tasks.jsonl` = 1024 rows;
  duplicate task ids NONE; `events.jsonl` = 1959 rows.
- Mid-fire sibling commit `f1e2ccef` landed at 23:26:32 EST (SURF-021 close; board
  row edit + one event + `.gitreins/tasks.yaml` + waves manifest). At that current
  tip: 1024 tasks, 1961 events, duplicate task ids NONE.
- DF-BUNKER-136/137/138 each occur exactly once, all `pending`, `worktree=null`,
  `branch=null`; acceptance criteria present at 739/582/530 chars. Re-read at
  `f1e2ccef`: unchanged.
- Event trail: DF-BUNKER-136 one `task_created`; DF-BUNKER-137 and -138 one
  `task_created` plus one `audit` each.
- The concurrent foreman's board/events/tasks, `.gitreins/tasks.yaml` and waves
  manifest were left byte-untouched by this fire; that foreman committed them as
  `f1e2ccef`. This fire wrote no board row and changed no row status.

## AC-pin decay check

- `internal/auth/rbac.go:56-70` still defines `agentLifecycleProcedures`;
  `:76-86` still defines `adminOnlyProcedures`; the fallback denial is still at
  `:97`.
- `git grep -n GetSpawnProgress HEAD -- internal/auth/rbac.go` returns no match
  (rc=1), so the progress RPC remains outside both role tables.
- `internal/cli/status.go:156` still declares `statusDialTimeout = 5 * time.Second`.
- `internal/cli/list.go:31` still declares `listDialTimeout = 3 * time.Second`.
- README `#### Operators and RBAC (GAP-130)` is still at line 492.
- No drift; the three pending rows still describe live premises.

## Records and hygiene

- DuckBrain key `/dogfood/2026-12-01/tick-03-03-09-delivery5`, record id
  `73ef32ff-0900-4de5-9ab1-11985716ac8f`, namespace `bunker`, partition
  `event/2026-11/`; verified on disk with one key hit and one id hit in
  `current.jsonl`.
- No source changed, no row status or ownership touched, no credential minted, no
  repo visibility or permission changed, no agent spawned or destroyed.
- No new integration report, diagnostics section, or usage-skill change: this fire
  produced no product finding.
- This fire's repository writes are this evidence directory and one appended
  dogfood-log entry.

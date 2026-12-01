# Evidence — bunker-dogfood-2026-12-01-030309-dup4 (records-only delivery 4)

Tick `bunker-dogfood-2026-12-01-03-03-09`, fourth recorded delivery. This fire ran no
new product arm: delivery 1 completed the operator/RBAC walk and deliveries 2–3 closed
both clauses it left open. Per the duplicate-fire doctrine this is a provenance receipt
plus the AC-pin decay check, not a re-walk.

## Tree and dispatch plane

- Tested HEAD: `4d9c7c687c9ff10cf803859ec07f1cd18d1654d2`; `origin/main` equals it;
  `git rev-list --left-right --count HEAD...origin/main` = `0 0`.
- Dispatch census (from `census.txt`): four `agent.turn_context` deliveries at
  2026-11-30 22:03:21, 22:30:38, 22:50:20 and 22:58:51 local, all in session
  `6dd66221-854d-4108-837b-d1d29e7995f8`. `inbound message` carriers: zero.
- Scheduler tick row (`tick-row.json`): `status=running`, `spawned_at=2026-11-30T22:03:09-05:00`,
  `completed_at=""`, and every telemetry counter (`tokens_in`, `tokens_out`, `cost_usd`,
  `commits`, `files_changed`, `nudge_count`, `worker_count`) is zero after four
  deliveries. The close path has not received a completion signal; the exact close-path
  state is not observable from inside the lane (labelled inference).

## Product delta and install coverage

- `product-source-delta.txt` is empty: `git diff --name-only b9b73189..HEAD -- cmd
  internal proto go.mod go.sum e2e` has no Go product path.
- `tooling-delta.txt` names only `Makefile` and `pyproject.toml` (the Python shim/tools
  pin), so the install battery that ran at source `b9b73189` still covers this tree.
  The install leg is covered, not relaunched, and not silently passed.

## AC-pin decay check on this tick's pending rows

`rows.jsonl` shows each of DF-BUNKER-136, DF-BUNKER-137 and DF-BUNKER-138 exactly once,
all `pending`, with `worktree=null` and `branch=null` (unclaimed). `event-counts.json`
shows exactly one `task_created` event per row. Their committed evidence trees resolve
under `evidence-tree.txt` (54 files across the delivery-1 and delivery-2 directories).

- DF-BUNKER-136 anchor set: README `#### Operators and RBAC (GAP-130)` at line 492 and
  the `operator create` examples at 503/509 still describe the surface; the CLI's own
  connect flow is unchanged. Evidence arms 01–02 and 23 exist in the committed tree.
  No drift; premise still pending.
- DF-BUNKER-137 anchor set: `internal/auth/rbac.go:72` and `:76` still define
  `adminOnlyProcedures`; the fallback denial remains `:97`. `git grep -n
  GetSpawnProgress HEAD -- internal/auth/rbac.go` returns no match (exit 1), so the
  progress RPC is still outside both allowlists. Evidence arms 09, 17 and 22 exist.
  No drift; premise still pending.
- DF-BUNKER-138 anchor set: `internal/cli/status.go:156` still declares
  `statusDialTimeout = 5 * time.Second` and `internal/cli/list.go:31` still declares
  `listDialTimeout = 3 * time.Second`. The status test file has no auth-denied fixture
  at this HEAD, which is consistent with the row still being pending rather than with a
  closed fix. Evidence arms 05, 19 and 20 exist. No drift.

## Board state

- `board-hashes.txt` and `event-hashes.txt` each show the worktree blob equal to the
  `origin/main` blob AT CENSUS TIME; this fire did not mutate either board file.
- Census: `tasks.jsonl` 1024 rows, zero duplicate task ids; `events.jsonl` 1959 rows,
  two pre-existing legacy duplicate-id classes (`1211`, `None`) counted separately and
  not introduced here.
- Concurrent sibling writer disclosed: at 04:08:29Z the bunker foreman closed
  `SURF-021` (`pending`→`complete`, `commit_hash=4d9c7c68`) and appended
  `task_completed` event `1795277313244535934`; those edits are unstaged and were left
  untouched (`sibling-numstat.txt`, `sibling-tasks-diff.txt`,
  `sibling-events-diff.txt`). `rows-closeout.jsonl` re-reads DF-BUNKER-136/137/138
  after that sibling edit: all still pending and unclaimed. The only worktree change
  this fire owns is the dogfood log plus this directory.

## Records and hygiene

- DuckBrain key `/dogfood/2026-12-01/tick-03-03-09-delivery4`, record id
  `ee2f45d5-45ef-435e-af05-f20fc71f6014`, in namespace `bunker`, verified once on disk in
  `event/2026-11/current.jsonl` line 318. The MCP recall call timed out after 300 s and
  was not retried; disk readback is the proof of record.
- No source changed, no row status or ownership touched, no credential minted, no repo
  visibility or permission changed. No product agent was spawned, so there was no agent
  teardown.
- This fire's only repository writes are this evidence directory and one appended
  dogfood-log entry.

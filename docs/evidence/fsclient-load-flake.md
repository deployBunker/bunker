# QA-BUNKER-131 — `internal/fsclient` suite-load flake: load model + determinism arm

## 1. Identified assertion (the one this note is about)

The load-sensitive surface is the BFS-062 **record-observation** arms: they
sample the published `InvalidationState` struct — the shape that carries the
`Refresh` block (`QueueRefusedFullTotal`, `SkippedOversizeTotal`,
`AbsentReason`) and then `FrameLimit` / `FrameLimitReason` — inside a **fixed**
`waitFor` window, and fail with the whole struct dump when that window is
missed:

| test | fixed wall | assertion (by name) |
|---|---|---|
| `TestBFS062TheRecordNamesAndCountsTheFrameLimit` (`invalidate_bfs062_rule_test.go`) | 3s | `st.FrameLimit != nil && st.FrameLimit.OverLimitTotal > 0` ("the record never reported the frame condition") |
| `TestBFS062TheRecordNamesAndCountsTheFrameLimit` (same file) | 3s | `s.Mode == ModePoll && s.Mechanism == MechanismEvents && s.Available` ("the channel did not reach the declared poll after the condition") |
| `TestBFS062AnUnholdableDeclarationRefusesTheChannel` (same file) | 3s | `st.FrameLimit != nil && st.FrameLimit.OverLimitTotal > 0` ("an unholdable declaration produced no named condition") |
| `TestBFS062ALegalOversizedFrameIsNamedCountedAndNotRetried` (`invalidate_bfs062_test.go`) | 3s | the named/reconnect fork ("a legal … produced NEITHER a named condition nor a reconnect") and the declared-poll fallback ("the frame condition did not degrade the channel …") |
| `TestBFS062TheReaderFollowsTheDeclaration` (same file) | 5s / 3s | `recA.dropped(bfs062FirstPath())` and `bfs062Named(invB)` |
| `TestBFS062TheClassificationDoesNotFireOnOrdinaryFrames` (same file) | 3s | `rec.dropped("src/main.go")` |

The guard log's failing output tail ends at `FrameLimitReason:}` — i.e. the same
`InvalidationState` dump these arms produce — which is why the row names this
family as the suspected shape.

## 2. Load model (measured)

| leg | result | wall |
|---|---|---|
| standalone package (`go test -count=1 -short ./internal/fsclient/`) | ok | 41.858s (foreman tick `2026-12-07-00-37-35` on `d461914b`) |
| standalone package, same commit, this task | ok | 42.235s |
| standalone package, this task's fix commit, double run 1 | ok | 42.855s |
| standalone package, this task's fix commit, double run 2 | ok | 42.464s |
| **concurrent full suite** (`go test -count=1 -short -timeout 1200s ./…` on the gitreins guard go_tests lane) | **FAIL** | **59.893s** in `internal/fsclient` |

The evidence the row carries:

- guard logs `guard-20261207T015248.178439Z.log` (go_tests lane, 96.3s wall) and
  `guard-20261206T201010.469403Z.log` (rotated by the time of this task; named on
  the row). The fuller tail that names the struct shape is in
  `guard-20261207T020603.768378Z.log` (go_tests lane, 172.9s):
  `…QueueRefusedFullTotal:<nil> SkippedOversizeTotal:<nil> AbsentReason:} FrameLimit:0x… FrameLimitReason:}`,
  then `FAIL github.com/deployBunker/bunker/internal/fsclient 59.893s`.
- judge runs `ed9aceae` and `8b6a017c` graded `d461914b` tier1-only FAIL (the
  tier-1 `go_tests` lane red; tier-2 skipped because tier-1 red).
- this task's own guard run (post-commit, `gitreins guard --full`, whole tree)
  is `guard-20261207T044412.758527Z.log`, Tier 1 PASS (secrets / go_build /
  go_lint / go_tests); the bare `gitreins guard` on the now-empty index was a
  DEGRADED PASS with no Go files staged (`guard-20261207T043640.399400Z.log`).

In-package stress runs made the contention shape visible: 8 and then 14 CPU
burners (`yes >/dev/null`, 16-core box) kept the package green at 43.359s
(loadavg 42.9) and 47.669s (loadavg 53.8). The red arm is the **concurrent
full-suite** contention, not CPU saturation by itself: the package's record-observation windows settle slowly under the
rest of the tree's contention, which is exactly what the guard lane does.

## 3. Load-free determinism arm (chosen: (1) retry-within-test)

The package already knows this lesson: `hotBudget(t, nominal)`
(`internal/fsclient/hotfixture_test.go`, INT-CI-059-R2) derives a poll budget
from the host instead of widening a bare literal:

    budget = nominal * 3 * clamp(ceil(loadavg)/NumCPU, 1, 2)

The nominal stays the caller's value, the condition stays the exact assertion,
and only the observation wall is host-scaled. That is the arm chosen here: the
BFS-062 record-observation walls listed above route through
`hotBudget(t, …)`.

Why this and not the others:

- **retry-within-test (chosen)** — it keeps every predicate, keeps every
  negative case red at its bound, and scales the window to the host. Same
  precedent as INT-CI-059-R2's BFS-037 budgets and INT-CI-089's BFS-060
  liveness fixes.
- **load-free fixture** would mean injecting the resource instead of racing
  it. For these arms that would throw away the real relation the row is
  testing: the consumer must observe the published record the channel actually
  produced.
- **testing.Short() skip** was rejected — it would leave the deterministic core
  unexercised under the very load the row names.
- A bare sleep was rejected outright; the bound is polled, not slept.

## 4. Repro recipe

The cheapest faithful re-run is the guard lane itself: run the package inside
the concurrent full suite rather than alone.

```sh
# inside the repo checkout the guard lane is graded from
go test -count=1 -short -timeout 1200s ./...
# the red lane is the one above; the specific red package is
go test -count=1 -short ./internal/fsclient/
```

On an otherwise idle box you can approximate it without the full suite by
running the package alongside CPU burners (this task measured 8/14 `yes`
processes to loadavg 42.9/53.8 with the package still green — the red arm
needs the suite-level contention, not just CPU pressure).

The exact in-tree repro of the guard run is:
`cd /home/kara/deployBunker/bunker && timeout 900 gitreins guard`, on the
canonical checkout, while other lanes are running. That is the arm the judge
graded `d461914b` on, and it is the arm this note is about.

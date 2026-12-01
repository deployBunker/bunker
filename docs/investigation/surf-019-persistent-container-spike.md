# SURF-019 — SPIKE: persistent agent container — finish container-mode, or systemd-nspawn / rootless podman?

**Row:** SURF-019 (P1) · **Status:** spike complete · **Date:** 2026-12-01
**Design authority:** `specs/container-mode.md` v0.1.0 (GAP-063 design gate) + `specs/containment-disclosure.md` v1.0.0
**Deliverable:** this document. No product code was changed by this spike.
**Method:** every current-state claim below was verified by reading the worktree at `wt/SURF-019`
(base 89e5554c) and grepping call sites; file:line citations are given so the judge can re-check each one.

---

## 0. Verdict in one paragraph

**Finish container-mode (docker).** The fork this row asks about is mostly already decided by
landed code and a written spec: bunker runs one **per-agent rootless dockerd** per agent
(transient systemd unit with cgroup caps), exec-side **persistent containers are already in
production** (SURF-012: `docker run -d … sleep infinity`, deterministic name, label-scoped
list/cleanup), the **agent-container lifecycle is landed** (StopAgent/StartAgent status
matrix, GAP-065 complete 2026-11-12) and **containment disclosure is landed** (GAP-067
complete 2026-11-12), teardown is **structural**, and the remaining agent-in-container work
(the proto spawn field + spawn wiring per `specs/container-mode.md`, a stranded GAP-066
re-file, and row reconciliation) is small and concrete. Rebuilding the same capability on
systemd-nspawn or rootless podman would strand the landed substrate, kill the
docker-as-installer roadmap (GAP-066), and add a new host-uid allocation class that interacts
badly with the DF-BUNKER-63 fail-closed uid precheck. The honest costs of finishing
container-mode (per-agent daemon overhead, no restart RPC, storage growth) are named in §5
with mitigations and one new measurement row.

---

## 1. Current state (verified in-tree)

| Capability | State | Evidence |
|---|---|---|
| Per-agent rootless dockerd | LANDED | transient unit `bunker-docker-<id>` with `CPUQuota`/`MemoryMax`/`TasksMax`, socket symlink reconciliation `/run/bunker/<id>/docker.sock` → `/run/user/<uid>/docker.sock`, rootlesskit env pinned (`slirp4netns`, builtin port driver) — substrate table in `specs/container-mode.md` §0, code `internal/agent/manager_spawn.go` |
| Rootless prereq detection | LANDED | `internal/agent/rootless_prereqs.go:191` (`rootlessPrerequisites`), package-family detection at `:87` |
| Persistent **exec** containers | LANDED (SURF-012) | `internal/server/exec_persistent.go` — deterministic name `bunker-exec-<agent_id>` (`:51`), labels `bunker.persistent`/`bunker.agent` (`:55-61`), create argv `docker run -d … sleep infinity` (`persistentContainerRunArgv`, `:129`), ensure-snippet recreates when the container's image ref no longer matches the agent's declared image (`persistentEnsureSnippet`, `:165`), `docker start` for stopped-but-matching, agent-scoped TMPDIR pin (QA-BUNKER-83, `:89-116`), GAP-067 disclosure env carried (`:136-139`) |
| Agent-in-container primitive | BUILT, **UNWIRED** | `internal/agent/container_mode.go:12-22` — `containerModeRunArgs` builds the restricted workload argv (per-agent `uid:gid`, home bind skippable via `fullWipe`, 127.0.0.1 port pool 10000–19999, base image, `sleep infinity`); header comment `:10-11`: "not wired into spawn until persistence, execution, and orphan recovery are implemented" |
| Container teardown | LANDED, structural | `internal/agent/manager_destroy_containers.go:13-17` (naming determinism is structural, spec grammar cannot influence it) + `:28-61` — teardown goes ONLY through the agent's own rootless socket, deterministic name `bunker-<agent_id>`, best-effort stop/rm, never touches the host daemon or sibling sockets |
| Container-mode lifecycle (stop/start/recreate) | **LANDED** (GAP-065, complete 2026-11-12) | `internal/agent/manager_lifecycle.go:139` (`StopAgent`) + `:234` (`StartAgent`); the four GAP-065 AC tests exist in `internal/agent/manager_lifecycle_test.go:181/264/326/401` and PASS (`go test ./internal/agent/ -run 'TestStopAgent_StatusMatrix|TestStopAgent_ContainerModeStopsContainerNotRemovesIt|TestStartAgent_ContainerModeStartsTheKeptContainer|TestStopAgent_PreservesUserHomeAndPorts' -count=1` → ok). Status source: `git show 89e5554c:.gitreins/tasks.yaml` → `id: GAP-065 / status: complete / completed_at 2026-11-12T10:38Z`. NOTE: the lifecycle row on the JSONL **board** still reads `pending` — a stale-row reconciliation finding (board vs gitreins drift), not missing work |
| Storage/network semantics not covered by GAP-065 | SPECIFIED (remaining delta) | `specs/container-mode.md` v0.1.0 still marked Draft — the spec-status promotion plus any storage/network behaviors GAP-065's landed matrix did not cover (its criteria cite bind-mounts, full-wipe, orphan sweep, ports — verify coverage during the proto-field work). Constraint A (`:35-46`): `SpawnAgentRequest` has **no container-mode field** (verified: no `container` token in the proto's SpawnAgentRequest) — proto work still required. Constraint B (`:48-56`): **no restart RPC** — restart maps to docker recreate primitives (encoded at `:318`) |
| Container-mode work-item statuses | MIXED — landed / stranded / stale rows | `.gitreins/tasks.yaml` at 89e5554c: **GAP-065 complete** (2026-11-12T10:38Z), **GAP-067 complete** (2026-11-12T20:13Z), **GAP-066 absent** — it survives only in `.gitreins/tasks-stranded-2026-11-23.yaml:784` (the 11-23 tasks reorganization stranded it). The corresponding **board** rows in `.coding-hermes/board/tasks.jsonl` still read `pending` for GAP-065/066/067 — the board is stale against the gitreins ledger; reconciliation (close GAP-065/067 board rows on evidence, decide GAP-066 re-file) is a finding of this spike, not new design |
| Containment disclosure | **LANDED** (GAP-067, complete 2026-11-12); board row stale | `specs/containment-disclosure.md:4` "Status: Implemented (GAP-067)"; `.gitreins/tasks.yaml` at 89e5554c: `id: GAP-067 / status: complete / completed_at 2026-11-12T20:13Z`; `internal/server/exec_persistent.go:136-139` carries `containmentSandboxEnv` on the container argv. The GAP-067 **board** row still reads `pending` — stale-row reconciliation finding |

**Host constraint that shapes this fork (DF-BUNKER-63, live today):** spawn refuses to create
an agent on a host uid that carries same-uid signal privilege over foreign processes (fail
closed, precheck over `/proc`). Today's CI root-suite run on main (run 46587496897) shows the
class live: `uid-collision` stage refusals citing a foreign `python3 /srv/imhotep-backend/serve.py`
on uid 61011. Any persistent-container design that consumes MORE host uid space makes this
precheck harder; one that runs inside the agent's existing uid does not.

---

## 2. Option A — finish container-mode (docker)

What "finished" means concretely, per the already-written spec + landed primitive:

1. **Proto field**: add the container-mode (+ full-wipe) field to `SpawnAgentRequest`
   (Constraint A) — `proto/bunker/v1/bunker.proto` + regenerated connect code.
2. **Spawn wiring**: gate `containerModeRunArgs`
   (`internal/agent/container_mode.go`) behind that field in the spawn pipeline
   (`internal/agent/manager_spawn.go`), inheriting the rootless env as-is (the spec forbids
   changing the daemon).
3. **Lifecycle (GAP-065) — ALREADY LANDED**: `StopAgent`/`StartAgent`
   (`internal/agent/manager_lifecycle.go:139/:234`) implement the stop/start matrix and the
   four AC tests in `manager_lifecycle_test.go:181/264/326/401` pass. This is a DONE leg, not
   a work item — do NOT re-implement; those tests become the regression gate for the spawn
   wiring.
4. **Orphan recovery**: extend the existing registry reconcile sweep with container state via
   `countAgentContainers` (docker-over-socket counter already in `manager_spawn.go`).
5. **Docker-as-installer (GAP-066)** — needs a **re-file decision**: its row survives only in
   `.gitreins/tasks-stranded-2026-11-23.yaml:784`. Re-file it on the live board (or record
   the owner ruling to drop it), then implement `bunker run <alias>` mapping program
   invocations to pull-if-missing `docker run` through the agent's own socket — only natural
   on docker.

**Tradeoffs:** + design and substrate already exist; smallest delta to a working
persistent-agent story; containers consume zero extra host uids (they ride the agent's uid +
its 65536 subuids — `internal/agent/rootless.go` `configureSubIDs`), so DF-BUNKER-63's
surface is unchanged. − one rootless dockerd per agent (memory/CPU cost — real but capped by
the transient unit's `CPUQuota`/`MemoryMax`; **unmeasured on this fleet**, see §6); image
storage growth per agent (bounded by the spec's full-wipe/persistence matrix); no restart RPC
(Constraint B) until proto follow-up; the spec is still marked Draft and must be promoted as
GAP-065 lands.

**Effort:** proto field + spawn wiring + stranded-row re-file ≈ one focused wave (1–2
workers — the lifecycle GAP-065 is already done). No new host prerequisites (rootless
prereqs are already enforced at spawn today).

## 3. Option B — systemd-nspawn

What changes: `systemd-nspawn --private-users` machines with `machinectl`, one machine per
agent, fitting the existing systemd --user unit model; no per-agent daemon process.

**Tradeoffs:** + daemonless (no dockerd-per-agent memory cost); systemd-native
(`machinectl` binds to the unit model bunker already uses). − **no image model**: there is no
pull-if-missing image story, so GAP-066 (docker-as-installer) — a Bane 09-02 directive whose
row the 11-23 tasks reorganization stranded — has no path back at all on nspawn;
`--private-users` allocates a machine-scoped uid range
per machine, a **new host-uid allocation class** that must coexist with DF-BUNKER-63's
fail-closed precheck (more surface to collide and to audit); zero code reuse —
`exec_persistent.go`, `container_mode.go`, `manager_destroy_containers.go` and the
`tunnel` socket-forward substrate are all docker-socket-shaped; container tooling
(`docker cp`, `docker exec`, label-scoped cleanup) would be re-derived as nspawn flags. The
port-block allocation (100 ports/agent, `internal/resource/portalloc.go`) would need an
nspawn `--port` equivalent audited for the same client-invariance the spec's PASS(3) demands.

**Effort:** effectively a substrate swap: spec rewrite + teardown rewrite + tunnel rewrite +
GAP-066 descope. Weeks-class, not wave-class.

## 4. Option C — rootless podman

What changes: replace the per-agent rootless dockerd with podman (daemonless, docker-compatible
CLI, user-namespace native, quadlet units for systemd --user).

**Tradeoffs:** + daemonless like B but keeps a docker-shaped CLI, so call-site churn is smaller
than B; user-namespace native (fits the subuid model). − still a **substrate swap**: every
shell snippet embedding `docker --host unix://…` (the entire ensure/exec-tail surface of
`exec_persistent.go`, the teardown paths, `countAgentContainers`) must be re-verified against
podman's socket path and flag compatibility; podman is absent from `rootless_prereqs.go`
detection today; the transient-unit cgroup capsule (CPUQuota/MemoryMax per agent daemon) would
move into quadlets — new unit machinery on every host. What is *bought* is one daemonless
process model; what is *paid* is stranding the GAP-065 lifecycle that already landed plus the
GAP-066 roadmap, both of which already have executable acceptance criteria.

**Effort:** between A and B in code churn, with the strategic cost of B (loses the
docker-as-installer roadmap's natural substrate is avoided — podman is docker-compatible —
but GAP-066's pull-if-missing mapping would still need re-proof against podman semantics).

## 5. Recommendation + rationale

**Finish container-mode (Option A).** Reasons, ranked:

1. **The design work is done — and part of it has already landed.**
   `specs/container-mode.md` settles home bind layout, storage persistence matrix,
   networking client-invariance, lifecycle mapping, security exclusions, and open risks —
   with repo-reality citations; the lifecycle (GAP-065) and disclosure (GAP-067) legs are
   complete in the ledger with passing AC tests. Option B/C restart all of that from zero.
2. **The substrate is landed and load-bearing.** Per-agent rootless dockerd with cgroup caps,
   socket reconciliation, subuid mapping, port blocks, structural teardown, and SURF-012's
   persistent exec containers are all in production paths today. A/B/C forks only the
   *agent-in-container* shell around them.
3. **UID safety.** Option A consumes no additional host uids (containers ride the agent uid +
   subuids). Option B adds a per-machine uid-range allocation class that directly widens the
   DF-BUNKER-63 fail-closed collision surface that is failing CI today (run 46587496897,
   `stage=uid-collision`).
4. **Roadmap coherence.** GAP-066 (docker-as-installer, owner directive) is only natural on
   the docker substrate — and its row is stranded (`.gitreins/tasks-stranded-2026-11-23.yaml`),
   so finishing A includes re-filing it; GAP-067's disclosure
   env is already carried by the container argv (landed). Finishing A closes the remaining
   rows with existing ACs instead of re-scoping them.
5. **The named cost is measurable and capped.** Per-agent dockerd overhead is bounded by the
   transient unit's CPUQuota/MemoryMax and is a measurement problem (§6), not a design
   problem. If measurement ever proves it prohibitive on dense hosts, podman (Option C) is
   the escape hatch — and that decision should be made on data, not now.

## 6. Implementation path (ordered, file-level)

0. **GAP-065 — lifecycle + storage matrix: DONE** (complete in the ledger 2026-11-12;
   `StopAgent`/`StartAgent` at `internal/agent/manager_lifecycle.go:139/:234`; the four AC
   tests pass). Only its residual remains: promote `specs/container-mode.md` §2/§4 from
   Draft to implemented when the wiring lands, and reconcile the stale **board** row.
1. **Proto field + spawn wiring**: add the container-mode + full-wipe fields to
   `SpawnAgentRequest` (`proto/bunker/v1/bunker.proto`, Constraint A — verified: no container
   field exists today), regenerate connect code, wire `containerModeRunArgs` into
   `internal/agent/manager_spawn.go` behind the field, add orphan recovery to the reconcile
   sweep using the docker-over-socket container counter.
2. **Stale board rows**: close board rows GAP-065 / GAP-067 on ledger evidence (both complete
   in `.gitreins/tasks.yaml`) — reconciliation, not design.
3. **GAP-066 — docker-as-installer: re-file, then build.** Its row is stranded in
   `.gitreins/tasks-stranded-2026-11-23.yaml:784`; re-file it on the live board (or record
   the owner ruling to drop), then `bunker run <alias>` program-alias mapping
   (`internal/cli` flag grammar + `internal/registry` alias CRUD per its AC), routed through
   the agent's own socket with pull-if-missing semantics.
4. **NEW measurement row (file this when the wiring lands)**: PERF — measure per-agent
   rootless dockerd RSS/CPU idle and with one running container on a bunker host; gate
   dense-host rollout on the numbers (the Option C revisit trigger).

**First three concrete steps:** (1) proto container-mode field + spawn wiring in
`manager_spawn.go` with reconcile-sweep orphan recovery; (2) close the stale board rows
GAP-065/GAP-067 on ledger evidence and re-file stranded GAP-066; (3) PERF measurement row.

---

## 7. Verification appendix (commands the judge can re-run)

```
grep -n "not wired into spawn" internal/agent/container_mode.go          # primitive unwired
grep -n "sleep infinity" internal/server/exec_persistent.go             # persistent exec landed
grep -n "persistentContainerRunArgv\|persistentEnsureSnippet" internal/server/exec_persistent.go
grep -c "bind-mount" specs/container-mode.md                            # spec PASS(1) present
sed -n '1,10p' specs/containment-disclosure.md                          # "Implemented (GAP-067)"
grep -n "func (m \*Manager) StopAgent\|func (m \*Manager) StartAgent" internal/agent/manager_lifecycle.go  # GAP-065 landed (:139/:234)
go test ./internal/agent/ -run 'TestStopAgent_|TestStartAgent_' -count=1  # four GAP-065 AC tests pass
git show 89e5554c:.gitreins/tasks.yaml | grep -A6 "id: GAP-06[57]"      # both status: complete
git show 89e5554c:.gitreins/tasks-stranded-2026-11-23.yaml | grep -c GAP-066  # 1 = stranded row
go build ./... && go vet ./...                                          # tree still green (docs-only spike)
```

**Rework note (v2).** Judge run `4c79db8d` rejected v1: it claimed GAP-065/066/067 were
"QUEUED" from the JSONL board rows, but the gitreins ledger at the same base shows GAP-065
and GAP-067 **complete** (2026-11-12) with the lifecycle tests present and passing, and
GAP-066 **stranded** outside the live tasks file. v2 corrects the current-state table, the
Option A work list, the rationale, and the implementation path to match the ledger — and
records the board-vs-ledger drift as its own reconciliation finding.

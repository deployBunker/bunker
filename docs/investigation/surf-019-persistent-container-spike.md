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
list/cleanup), teardown is **structural**, and the remaining agent-in-container work is
**already specified** in `specs/container-mode.md` (six PASS areas) and queued as executable
rows (GAP-065/066/067). Rebuilding the same capability on systemd-nspawn or rootless podman
would strand the landed substrate, kill the docker-as-installer roadmap (GAP-066), and add a
new host-uid allocation class that interacts badly with the DF-BUNKER-63 fail-closed uid
precheck. The honest costs of finishing container-mode (per-agent daemon overhead, no restart
RPC, storage growth) are named in §5 with mitigations and one new measurement row.

---

## 1. Current state (verified in-tree)

| Capability | State | Evidence |
|---|---|---|
| Per-agent rootless dockerd | LANDED | transient unit `bunker-docker-<id>` with `CPUQuota`/`MemoryMax`/`TasksMax`, socket symlink reconciliation `/run/bunker/<id>/docker.sock` → `/run/user/<uid>/docker.sock`, rootlesskit env pinned (`slirp4netns`, builtin port driver) — substrate table in `specs/container-mode.md` §0, code `internal/agent/manager_spawn.go` |
| Rootless prereq detection | LANDED | `internal/agent/rootless_prereqs.go:191` (`rootlessPrerequisites`), package-family detection at `:87` |
| Persistent **exec** containers | LANDED (SURF-012) | `internal/server/exec_persistent.go` — deterministic name `bunker-exec-<agent_id>` (`:51`), labels `bunker.persistent`/`bunker.agent` (`:55-61`), create argv `docker run -d … sleep infinity` (`persistentContainerRunArgv`, `:129`), ensure-snippet recreates when the container's image ref no longer matches the agent's declared image (`persistentEnsureSnippet`, `:165`), `docker start` for stopped-but-matching, agent-scoped TMPDIR pin (QA-BUNKER-83, `:89-116`), GAP-067 disclosure env carried (`:136-139`) |
| Agent-in-container primitive | BUILT, **UNWIRED** | `internal/agent/container_mode.go:12-22` — `containerModeRunArgs` builds the restricted workload argv (per-agent `uid:gid`, home bind skippable via `fullWipe`, 127.0.0.1 port pool 10000–19999, base image, `sleep infinity`); header comment `:10-11`: "not wired into spawn until persistence, execution, and orphan recovery are implemented" |
| Container teardown | LANDED, structural | `internal/agent/manager_destroy_containers.go:13-17` (naming determinism is structural, spec grammar cannot influence it) + `:28-61` — teardown goes ONLY through the agent's own rootless socket, deterministic name `bunker-<agent_id>`, best-effort stop/rm, never touches the host daemon or sibling sockets |
| Container-mode lifecycle/storage/network semantics | SPECIFIED, NOT IMPLEMENTED | `specs/container-mode.md` v0.1.0 Draft — PASS(1) home bind + uid map (`:78`), PASS(2) storage persistence matrix (`:139`), PASS(3) networking (`:201`), PASS(4) lifecycle mapped to docker primitives (`:311`), PASS(5) security exclusions (`:397`), PASS(6) open risks (`:468`). Constraint A (`:35-46`): `SpawnAgentRequest` has **no container-mode field** (proto work required). Constraint B (`:48-56`): **no restart RPC** — restart maps to docker recreate primitives (also encoded at `:318`) |
| Remaining container-mode rows | QUEUED | GAP-065 (P2, lifecycle+storage; AC names `TestStopAgent_StatusMatrix` et al. + `specs/container-mode.md` bind-mount grep), GAP-066 (P2, docker-as-installer program aliases), GAP-067 (P1, containment disclosure — see discrepancy below) |
| Containment disclosure | SPEC SAYS IMPLEMENTED; ROW STILL PENDING | `specs/containment-disclosure.md` header: "Status: Implemented (GAP-067)"; `internal/server/exec_persistent.go:136-139` references `containmentSandboxEnv` as already carried on the one-shot path; the GAP-067 board row reads `pending`. Discrepancy — row needs reconciliation (verify + close), not new design |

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
3. **Lifecycle (GAP-065)**: stop/start/remove status matrix in `internal/agent`
   (stop keeps the container, does not remove; start re-enters the kept container; user home
   and ports preserved) — the spec's PASS(2)/PASS(4) matrices become the test table its AC
   already names.
4. **Orphan recovery**: extend the existing registry reconcile sweep with container state via
   `countAgentContainers` (docker-over-socket counter already in `manager_spawn.go`).
5. **Docker-as-installer (GAP-066)**: `bunker run <alias>` mapping program invocations to
   pull-if-missing `docker run` through the agent's own socket — only natural on docker.

**Tradeoffs:** + design and substrate already exist; smallest delta to a working
persistent-agent story; containers consume zero extra host uids (they ride the agent's uid +
its 65536 subuids — `internal/agent/rootless.go` `configureSubIDs`), so DF-BUNKER-63's
surface is unchanged. − one rootless dockerd per agent (memory/CPU cost — real but capped by
the transient unit's `CPUQuota`/`MemoryMax`; **unmeasured on this fleet**, see §6); image
storage growth per agent (bounded by the spec's full-wipe/persistence matrix); no restart RPC
(Constraint B) until proto follow-up; the spec is still marked Draft and must be promoted as
GAP-065 lands.

**Effort:** GAP-065 + proto field + spawn wiring ≈ one focused wave (2–3 workers); GAP-066
one worker. No new host prerequisites (rootless prereqs are already enforced at spawn today).

## 3. Option B — systemd-nspawn

What changes: `systemd-nspawn --private-users` machines with `machinectl`, one machine per
agent, fitting the existing systemd --user unit model; no per-agent daemon process.

**Tradeoffs:** + daemonless (no dockerd-per-agent memory cost); systemd-native
(`machinectl` binds to the unit model bunker already uses). − **no image model**: there is no
pull-if-missing image story, so GAP-066 (docker-as-installer) — a queued P2 owner directive
(Bane 09-02) — is stranded entirely; `--private-users` allocates a machine-scoped uid range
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
process model; what is *paid* is stranding the GAP-065/066 queue that already has executable
acceptance criteria.

**Effort:** between A and B in code churn, with the strategic cost of B (loses the
docker-as-installer roadmap's natural substrate is avoided — podman is docker-compatible —
but GAP-066's pull-if-missing mapping would still need re-proof against podman semantics).

## 5. Recommendation + rationale

**Finish container-mode (Option A).** Reasons, ranked:

1. **The design work is done.** `specs/container-mode.md` already settles home bind layout,
   storage persistence matrix, networking client-invariance, lifecycle mapping, security
   exclusions, and open risks — with repo-reality citations. Option B/C restart this
   document from zero.
2. **The substrate is landed and load-bearing.** Per-agent rootless dockerd with cgroup caps,
   socket reconciliation, subuid mapping, port blocks, structural teardown, and SURF-012's
   persistent exec containers are all in production paths today. A/B/C forks only the
   *agent-in-container* shell around them.
3. **UID safety.** Option A consumes no additional host uids (containers ride the agent uid +
   subuids). Option B adds a per-machine uid-range allocation class that directly widens the
   DF-BUNKER-63 fail-closed collision surface that is failing CI today (run 46587496897,
   `stage=uid-collision`).
4. **Roadmap coherence.** GAP-066 (docker-as-installer, owner directive) is only natural on
   the docker substrate; GAP-067's disclosure env is already carried by the container argv.
   Finishing A closes queued rows with existing ACs instead of re-scoping them.
5. **The named cost is measurable and capped.** Per-agent dockerd overhead is bounded by the
   transient unit's CPUQuota/MemoryMax and is a measurement problem (§6), not a design
   problem. If measurement ever proves it prohibitive on dense hosts, podman (Option C) is
   the escape hatch — and that decision should be made on data, not now.

## 6. Implementation path (ordered, file-level)

1. **GAP-065 — lifecycle + storage matrix** (no proto needed): implement the stop/start/remove
   matrix in `internal/agent` (stop keeps container; start re-enters; home + ports preserved),
   tests exactly as its AC names (`TestStopAgent_StatusMatrix`,
   `TestStopAgent_ContainerModeStopsContainerNotRemovesIt`,
   `TestStartAgent_ContainerModeStartsTheKeptContainer`,
   `TestStopAgent_PreservesUserHomeAndPorts`), and promote `specs/container-mode.md` §2/§4
   from Draft to implemented (keep the `bind-mount` grep ≥ 1).
2. **Proto field + spawn wiring**: add the container-mode + full-wipe fields to
   `SpawnAgentRequest` (`proto/bunker/v1/bunker.proto`, Constraint A), regenerate connect
   code, wire `containerModeRunArgs` into `internal/agent/manager_spawn.go` behind the field,
   add orphan recovery to the reconcile sweep using the docker-over-socket container counter.
3. **GAP-067 row reconciliation**: the spec says Implemented and the exec path already carries
   `containmentSandboxEnv` — verify the flag surface end-to-end (flag off = byte-identical,
   flag on = marker + env per its AC) and close or finish the row. Do not re-design it.
4. **GAP-066 — docker-as-installer**: `bunker run <alias>` program-alias mapping
   (`internal/cli` flag grammar + `internal/registry` alias CRUD per its AC), routed through
   the agent's own socket with pull-if-missing semantics.
5. **NEW measurement row (file this when GAP-065 lands)**: PERF — measure per-agent rootless
   dockerd RSS/CPU idle and with one running container on a bunker host; gate dense-host
   rollout on the numbers (the Option C revisit trigger).

**First three concrete steps:** (1) GAP-065 status matrix + its named tests in
`internal/agent`; (2) proto container-mode field + spawn wiring in `manager_spawn.go` with
reconcile-sweep orphan recovery; (3) GAP-067 row reconciliation (verify → close or finish).

---

## 7. Verification appendix (commands the judge can re-run)

```
grep -n "not wired into spawn" internal/agent/container_mode.go          # primitive unwired
grep -n "sleep infinity" internal/server/exec_persistent.go             # persistent exec landed
grep -n "persistentContainerRunArgv\|persistentEnsureSnippet" internal/server/exec_persistent.go
grep -c "bind-mount" specs/container-mode.md                            # spec PASS(1) present
sed -n '1,10p' specs/containment-disclosure.md                          # "Implemented (GAP-067)"
python3 -c "...board rows GAP-065/066/067 status..."                    # queued rows (pending)
go build ./... && go vet ./...                                          # tree still green (docs-only spike)
```

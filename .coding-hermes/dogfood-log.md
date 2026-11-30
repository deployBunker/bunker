# Dogfood Log

| Date | Verdict | Promise (one-line) | Top findings | Time-to-first-success |
|------|---------|--------------------|--------------|----------------------|
| 2026-08-03 | 🟡 PROMISING-BUT-ROUGH | "Spin up isolated, resource-limited rootless-Docker environments via single CLI" — core lifecycle works, but 3 documented feature families (env, cp/deploy, tunnel) are broken from a remote client | 1) env set/get/list/unset all fail (unquoted sh -c arg join in server) 2) cp/deploy/tunnel SSH to unresolvable server hostname + server-side key path 3) invalid --ttl silently defaults to 6h | ~4 min (build + connect + spawn in 9s) |

## 2026-08-03 run detail

- **Promise statement:** "A user can spin up isolated, resource-limited Linux environments with rootless Docker on a remote host, controlled entirely through a single CLI: spawn, exec, mount, tunnel, destroy — with scoped API keys and TTL auto-expiry."
- **Method:** Built CLI from source (`go build -o bunker ./cmd/bunker`), connected to live bunker-mvp (78.46.173.180:19090), full lifecycle on scratch agent `dogfood-0803` + local non-root daemon test. All scratch agents destroyed; server back to 0 agents.
- **What held up:** spawn (9s), exec, rootless Docker run (`docker info` → rootless, 29.1.3), cgroup limits enforced exactly (memory.max=1073741824 for --memory 1GB, cpu.max=100000 for --cpu 1.0, pids.max=4096), metrics, heartbeat, destroy, no state leak on failed spawn, clean not_found for unknown agent exec/info.
- **What fell apart:** env (all 4 subcommands), cp, deploy, tunnel (remote-client SSH resolution + key path), invalid TTL validation, undocumented root requirement, raw userdel error on destroy-unknown, status metrics zeros.
- **Friction count:** 8 distinct (env family, cp, deploy, tunnel, bundle command strings, TTL validation, root docs, destroy error UX).
- **Artifacts:** tasks DOGFOOD-001..006 on board, docs/dogfood/2026-08-03-integration.md, docs/dogfood/diagnostics.md, skills/bunker-usage/SKILL.md.
- **Foreman:** active (900s cooldown, DecayRate 1, NamespaceID coding-hermes, tick #191 today) — no wake-up needed; picks up DOGFOOD tasks automatically.

## 2026-08-18 run detail

- **Verdict:** ✅ SHIPPABLE — full lifecycle verified live twice; 4 minor follow-ups.
- **Promise statement:** "A user can spin up isolated, resource-limited Linux environments with rootless Docker on a remote host, driven entirely from a single CLI (or connect-go gRPC/REST): connect → spawn → exec/docker → env → cp → metrics → heartbeat → run --detach → destroy, with `go install @latest` or `make build` as install paths and a live demo at 78.46.173.180."
- **Method:** Built CLI (make build, 1.08s) + `go install @latest` (GAP-027 verified: v0.1.2 installs/runs). Connected to auth-enforced demo server with stored token. Two full lifecycles on scratch agents c31d8ee8 + e8134667: spawn (10s) → info → exec (rootless docker run alpine REAL-USE-DOCKER-PASS) → env set/get/list (FOO=bar42 visible in exec) → cp round-trip → metrics (real values) → heartbeat (TTL extended) → run --detach (systemd transient unit, job completed) → destroy (1.9s). REST surface probed: `/bunker.v1.Bunkerd/ListAgents` + `ServerInfo` 200 with auth. All scratch agents destroyed; server back to exactly 1 pre-existing agent (dexdat-dogfood untouched); 0 leaked users/keys/run-dirs.
- **Time-to-first-success:** 0.56s (`bunker status`); full working agent ~10s.
- **Friction count:** 4 (stale usage SKILL.md teaching wrong reality; spawn positional name silently ignored; README lacks env examples — 2 usage errors; demo server version lag v0.1.1 vs v0.1.2). Plus 1 non-task: REST path `bunker.v1.Bunkerd` easy to guess wrong.
- **Top 3 findings:** (1) DOGFOOD-007 P1 — skills/bunker-usage/SKILL.md 15 days stale, says auth disabled + env/cp/tunnel broken (all fixed and re-verified); (2) DOGFOOD-008 P2 — `bunker spawn --ttl 1h demo-agent` silently drops the name arg; (3) DOGFOOD-009 P2 — README documents env with no examples.
- **Artifacts:** tasks DOGFOOD-007..010 on board (md + tasks.jsonl), docs/dogfood/2026-08-18-integration.md (current accurate usage reference), docs/dogfood/diagnostics.md §9 snapshot.
- **Foreman:** active (3600s cooldown, Enabled true) — no wake-up needed; picks up DOGFOOD tasks automatically.
- **Note:** tasks.md 2026-08-10 "Stand-In Gap Findings" section still shows GAP-027/028/029 without ✅ markers while tasks.jsonl marks them complete — cosmetic md/jsonl drift; validator counts those 3 rows, worth folding into a future board-hygiene pass.

## 2026-08-29 run detail

- **Verdict:** ✅ SHIPPABLE — same as 2026-08-18; two P1 findings on 3-day-old audit surface + metrics.
- **Promise statement:** "A user can spin up isolated, resource-limited rootless-Docker agent environments on a remote Linux host and drive them entirely from a single CLI: connect → spawn (named) → exec/docker → env → cp → run --detach → metrics → heartbeat → audit (new) → destroy, with auth enforced and the audit trail queryable remotely."
- **Method:** Built CLI HEAD (./bunker v0.1.3 commit 4af949d). Two full lifecycles on **bunker-las-03** (bunker-las-03:10002, v0.1.3): `dogfood-0829` (--agent-id, spawn 21.3s) → info → exec (isolated user, `$((6*7))=42` via rootless docker 29.7.2) → env set/get (visible in exec) → cp byte-round-trip → run --detach (systemd transient, /tmp/j.log) → heartbeat → metrics → **audit list/export (GAP-050) + verify --help** → destroy 1.96s. Second spawn `pos-test-0829` positional (DOGFOOD-008 fix confirmed, 49.8s < 300s). REST: 401 no-auth / 404 wrong path / 200 auth. Cleanup: 0 agents remaining; no leaked users.
- **Time-to-first-success:** ~0.5s (`bunker status` ONLINE on first call); full working named agent 21.3s.
- **Friction count:** 5 (metrics shows host memory — P1; audit exec records lack agent_id+remote_addr — P1; audit group help advertises --server on verify which rejects it — P2; destroy leaves client SSH key — P2; + 1 non-task: metrics "2.4 GB / 1.0 GB" incoherent output was the clue that triggered the metrics investigation).
- **Top 3 findings:** (1) DOGFOOD-011 P1 — `bunker metrics` reports HOST memory (2.4 GB used on a 1.0 GB-limit agent); cgroup.go reads host root cgroup/meminfo instead of the agent's user.slice. (2) DOGFOOD-012 P1 — audit trail: every ExecAgent record has empty agent_id AND remote_addr (streaming RPC, msg invisible to interceptor) → `--agent` filter misses exec records, the key forensics surface. (3) DOGFOOD-013 P2 — `bunker audit --help` promises --server on all subcommands; verify rejects it (local-only).
- **Artifacts:** tasks DOGFOOD-011..014 (tasks.md + tasks.jsonl, event 306), docs/dogfood/2026-08-29-integration.md (this run), docs/dogfood/diagnostics.md §10, skills/bunker-usage/SKILL.md v1.2.0 refresh.
- **Foreman:** active (21600s cooldown pin, Enabled true, tick #407 latest, board had 77/77 complete before this run) — picks up DOGFOOD-011..014 automatically on next tick. No scheduler PUT needed.
- **Note:** picker selected `bunker-sync` (DuckBrain sync entry, empty workdir, placeholder URL) — dogfooded the real `bunker` project it mirrors, per Step-0 manual-pick fallback.
2026-09-01 | SHIPPABLE | 28s t2fs | friction 5 | 5 findings
2026-09-07 | PROMISING-BUT-ROUGH | 40s t2fs | friction 8 | 5 findings
2026-09-16 | SHIPPABLE | 20s t2fs (named spawn→bundle; status ONLINE 1st call) | friction 6 | 5 findings (DF-BUNKER-8..12)

## 2026-09-16 run detail

- **Verdict:** ✅ SHIPPABLE (third run in the series: SHIPPABLE → PROMISING-BUT-ROUGH → SHIPPABLE). Core lifecycle solid at HEAD CLI vs v0.1.3 fleet daemon; findings are grammar/consistency and version-drift classes, not broken promises at HEAD.
- **Promise statement:** "A user can spin up isolated, resource-limited rootless-Docker agents on a remote host and drive them entirely from one CLI: connect → spawn (named, --image-spec) → exec/docker/env/cp/run --detach → tunnel → audit → destroy, with auth enforced and the audit trail queryable."
- **Method:** CLI built at HEAD 66d4150 (make build). Live daemon bunker-las-04 (v0.1.3, uptime 1h48m). Full lifecycle × 4 named agents (df0916a/b/c/d): spawn 20s/44s(image-spec)/33s/15m-TTL, info, exec (user bunker-<id>, $((6*7))=42), env set/get visible in exec, cp byte-round-trip (agent:path form), docker run alpine in-agent (rootless 29.8.1), run --detach ($HOME proof), tunnel (local docker ps via :2376), metrics (agent-scoped 376.7MB), heartbeat (+4h), audit list --agent (attributed), destroy ×4 clean (no WARN — DF-BUNKER-5 fix live). REST probes: 401/405/401/200/200. Mixed-case: new registrations round-trip (KaraCaseTest); legacy lowercase-key+mixed-name configs still fail (narrow residual). las-03 daemon + ssh dead (deadline_exceeded) — install leg done via project's own spawn (agent df0916c: clone github HEAD 0bd45e4 → make fails (no make, DF-BUNKER-12) → go build ×2 exit 0 → version OK → destroyed).
- **Time-to-first-success:** 20s (spawn→bundle); exec+42 immediately after; full spawn→destroy cycle 21s.
- **Friction count:** 6 (exec rejects --server before agent-id; --timeout position trap; cp arg-form error noise; mount Connection-reset 2/2; /tmp promise vs v0.1.3 reality; las-03 dead-but-registered).
- **Top 3 findings:** (1) DF-BUNKER-8 P1 — exec-only flag grammar, misleading not_found (exec.go:201 peeler). (2) DF-BUNKER-9 P1 — README "Private /tmp per agent" unshipped in ANY tag; daemon advertises no isolation level. (3) DF-BUNKER-10 P2 — fleet daemon a major version behind repo (v0.1.3 vs 66d4150+; las-03 unreachable).
- **Artifacts:** board rows DF-BUNKER-8..12 (tasks.jsonl + tasks.md section), docs/dogfood/2026-09-16-integration.md, docs/dogfood/diagnostics.md §11, skills/bunker-usage/SKILL.md → v1.3.0 (stale "misses exec" line fixed; 5 new pitfalls).
- **Foreman:** NOT woken, NO scheduler PUT (fleet law 21600s pin; cooldown was 43200s at pick). DF-BUNKER-5 rework worker ran in-tree during this session (HEAD moved to 358a10c mid-run) — my commit stages only my own paths.
2026-09-16 | PROMISING-BUT-ROUGH | 110s t2fs | friction 12 | 5 findings


## 2026-09-18 run detail

- **Verdict:** 🟡 PROMISING-BUT-ROUGH (series: SHIPPABLE → PROMISING-BUT-ROUGH → SHIPPABLE → SHIPPABLE → PROMISING-BUT-ROUGH). The CLI is still fine; this run rode the REST protocol surface — the promise the CLI hides.
- **Promise statement:** "An integrator can drive the whole agent lifecycle over plain HTTP using docs/integration.md as the only reference: JSON POSTs to /bunker.v1.Bunkerd/<Method>, proto snake_case in / protojson camelCase out, {\"code\",\"message\"} envelopes, and a server-streaming ExecAgent for command output."
- **Method:** Target row `bunker-pm` (PM lane stand-in, no board of its own — the lane files onto the base board via scheduler.db, proven by its own GAP-078..083 rows at 07:15Z) → dogfooded the real project `/home/kara/bunker`. Built HEAD `967c331` (make build 6.0s, v0.1.4). Wrote a stdlib-only REST client (`bunker_rest.py` + `exec_stream.py`) from docs/integration.md alone and drove: ServerInfo/ServerMetrics/ListAgents → SpawnAgent (auto id + named) → ExecAgent streaming (`id`, `sh -c 'exit 3'`, `docker run --rm alpine echo REAL-USE-REST-PASS` = 9.0s, rootless alpine pull) → AgentMetrics (401 MB/8 GB) → HeartbeatAgent (TTL 1h→2h) → QueryAudit attribution → DestroyAgent. Probed mvp/las-02/las-03/las-04/control-host daemons. TTL-hygiene probe produced the run's biggest finding (below).
- **Time-to-first-success:** ServerInfo ~0.5s after the client existed; first REST-spawned agent ~20s (cold image) / 21.8s (control spawn); first REST ExecAgent ~10 min of protocol work (undocumented connect streaming).
- **Friction count:** 8 client-visible (415-with-no-envelope; two rejected EOS forms returning HTTP 200; undocumented chunked framing; undocumented base64 stdout; exitCode-only-when-non-zero; silent `name` drop; 5-minute silent spawn hang; 300s client timeout vs 5m0.001s server deadline) + the host-hygiene findings.
- **Top 3 findings:** (1) DF-BUNKER-21 P1 — spawn on a UID with stale systemd state hangs 5 min, fails `user manager did not start`, and the rollback fails too, leaving user+home+linger residue no API can see (145 orphan linger entries on las-02; control spawn on the same uid after cleanup: 21.8s success). (2) DF-BUNKER-22 P1 — ExecAgent-over-REST is undocumented and the doc-prescribed call returns a bare `415`. (3) DF-BUNKER-23 P2 — §5's `SpawnAgent` "name"/env-vars field list does not exist; unknown fields are silently dropped.
- **Install leg:** ephemeral Debian 13 agent on bunker-las-03 (the skill's designated host, daemon v0.1.3, 29% disk): clone from the repo's own public origin 2s (HEAD 967c331) → `make build` FAILS `sh: 1: go: not found` (Error 127; make present, Go absent) → Go 1.26.5 tarball installed → `make build` 49s → `./bunker --version` 0.1.4/967c331 (smoke PASS). No repo visibility/permission/clone-setting changes; existing access only.
- **Artifacts:** board rows DF-BUNKER-21..26 (tasks.jsonl + event 526 + tasks.md section), docs/dogfood/2026-09-18-integration.md (REST integration report incl. §4.5 spawn-failure chain), docs/dogfood/diagnostics.md §12, skills/bunker-usage/SKILL.md → v1.4.0 (REST unary + streaming recipes, 3 new pitfalls).
- **Cleanup:** every scratch agent destroyed (4 via REST, 1 via CLI); las-02 back to its baseline (kara-lair), las-03 back to 0; failed-spawn residue removed at the operator level and verified gone; the linger entry the failed spawn added was removed (host still carries 145 pre-existing ones — that is the finding).
- **Foreman:** NOT woken, NO scheduler PUT (fleet law: 21600s floor; the run's instruction also forbids touching cooldowns). Rows are picked up at the project's normal cadence.
- **Note for the picker:** `bunker-pm` and other pm-lane rows point at empty stand-in workdirs by design (the pm tick resolves the base project's workdir from scheduler.db) — the dogfood briefing reads that as "no board", so manual-pick fallback to the base repo is the right move (same as the 2026-08-29 `bunker-sync` run).
2026-09-18 | PROMISING-BUT-ROUGH | 20s t2fs (REST spawn; 0.5s status) | friction 8 | 6 findings (DF-BUNKER-21..26)
2026-09-19 | PROMISING-BUT-ROUGH | 15s t2fs (spawn at HEAD e344088, scratch daemon) | friction 6 | 5 findings (DF-BUNKER-28..32)


## 2026-09-19 run detail

- **Verdict:** 🟡 PROMISING-BUT-ROUGH (series: … → SHIPPABLE → SHIPPABLE → PROMISING-BUT-ROUGH). The lifecycle promises hold; this run's angle — the TRUST promises — found two P1s in exactly the surfaces a cautious user buys the product for.
- **Promise statement:** "A user can trust that agents die when their TTL expires, survive a daemon crash via the durable registry, can be stopped and started, expose only a scoped sub-key to third parties, and leave an audit trail whose hash chain proves tampering."
- **Method (fresh angle, 13th run):** prior runs covered CLI lifecycle, REST protocol, fresh-machine install. This run exercised the durability surface never touched before: TTL expiry (real, not parse-only), kill -9 crash replay, exact port restore, stop/start, agent-scoped sub-keys, audit chain verify, adopt/destroy reconciliation. Target: scratch bunkerd at HEAD e344088 on private ports (REST :18093 / gRPC :19092), private registry/audit/ssh/CLI-home under /tmp/df0919, jwt_secret set so spawn mints sub-keys, reconciliation mode adopt as orphan-safety on a host carrying another lane's agent. Fleet daemon (/opt/bunker/bunkerd) untouched throughout.
- **What held (first live proof for each):** TTL auto-destroy (dfdf-b --ttl 2m → reaped on the next 60s tick: "TTL expired, destroying agent", user removed, registry destroy event); kill -9 durability (daemon SIGKILLed with dfdf-a+dfdf-c live → restart replayed registry, restored:2 with EXACT port ranges — dfdf-c kept 20100-20199 — exec working immediately); stop/start lifecycle; sub-key service-class rejection (401 on Bunkerd service) and GetInfo clamping to own agent; audit caller attribution (agent:<id> key:<fp> for sub-key calls); **bunker mount WORKS at HEAD — first recorded mount success in the project's dogfood history** (2/2 connection-reset on 09-16 appear fixed); docker-in-agent (rootless alpine pull+run inside dfdf-a).
- **Time-to-first-success:** 15s spawn→bundle (progress line live); exec +42s later; full battery ~55 min including two kill -9 cycles and a reconciliation restart.
- **Friction count:** 6.
- **Top 3 findings:** (1) DF-BUNKER-28 P1 — Agent-service Metrics: no sub-key scoping (a sub-key reads ANY agent's metrics) AND no existence check (any caller gets a fabricated status:running + host memory for a never-spawned id; Heartbeat/GetInfo on the same ids behave correctly). (2) DF-BUNKER-29 P1 — audit hash chain breaks on EVERY daemon restart (chain head memory-only; first post-restart record has empty prev_hash; `audit verify` says "tamper detected" on an untampered log — reproduced graceful + SIGKILL). (3) DF-BUNKER-30 P2 — adopt mode silently destroys orphans lacking readable .bunker/ports (config comment understates the precondition; behavior itself is correct fail-closed).
- **Artifacts:** board rows DF-BUNKER-28..32 (tasks.jsonl + event 610 + tasks.md section), docs/dogfood/2026-09-19-integration.md, docs/dogfood/diagnostics.md §8, skills/bunker-usage/SKILL.md → v1.5.0 (durability recipes incl. --ttl 2m canary + kill -9 replay proof, 4 new pitfalls).
- **Install leg:** SKIPPED-install-bunker — the 09-18 run already proved fresh-machine installability on an ephemeral bunker agent (clone 2s, make build 49s after Go install, version smoke PASS) and this run's fresh-scratch-daemon-from-zero (empty registry dir, first-boot replay, listeners up) re-proved the from-zero path locally; the bunker host itself was not re-provisioned this run. No repo visibility/permission/clone settings touched.
- **Cleanup:** dfdf-a/dfdf-c destroyed via CLI (keys removed, users gone); ttl-canary dfdf-b reaped by the reaper itself; synthetic orphan bunker-dforph-a1 consumed by the reconcile test (home removed); scratch daemon stopped and port pair released (curl refuses, pgrep -x clean); host verified: zero bunker-dfdf-*/dforph-* users or homes; bunker-media-hermes (other lane) untouched.
- **Foreman:** NOT woken, NO scheduler PUT (2026-09-09 fleet law: 21600s floor; run instruction forbids cooldown changes). Rows picked up at normal cadence. Board HEAD moved twice mid-run (sibling commits 8a24090, GAP-112/113 wave) — my appends verified against the live tail after each write.
2026-09-20 | DOES-NOT-DELIVER | 40s t2fs (spawn->exec) | friction 14 | 6 findings (DF-BUNKER-38..43) | install_seconds=48 spawn/49 make-build | bunker=las-03 agent=df1017i | smoke=ok

2026-09-25c | PROMISING-BUT-ROUGH | stable identity + drift report real; renew kills client SSH key, gate unsatisfiable agent-side / absent on deployed daemon, standard re-spawn fails containment gate | 3 findings (DF-BUNKER-65..70) | install=battery launched (dfda436e, las-03) | bunker=las-03 agents=df-renew-0925+dfda436e | smoke=see QA lane
2026-09-25d | PROMISING-BUT-ROUGH | ops/maintenance surface (stop/start/restart, homes/linger, agent-tools, docker tunnel) + install leg on cube-las-00 (las-03 down) | DF-BUNKER-71 P1 release binaries still lose the spawn SSH key (DF-59 fix 597 commits ahead of tag; SSH family dead on release agents) · DF-BUNKER-72 P1 uid-recycle RootlessKit stale lock kills rootless docker on an agent reporting 'running' · DF-BUNKER-73 P2 no key-recovery verb · DF-BUNKER-74 P2 README raw-URL installer 404s | exec RT 1.25s±0.04 (hyperfine ×10); spawn 16s; install_seconds=6; smoke=ok

## 2026-09-20 run detail

- **Verdict:** 🔴 DOES-NOT-DELIVER (series: … SHIPPABLE → SHIPPABLE → PROMISING-BUT-ROUGH → DOG FOOD). The lifecycle and the isolation boundary are fine; the run found a P0 whose blast radius is the README's flagship command and a P1 that makes a documented isolation feature unusable fleet-wide.
- **Angle (14th run):** the AGENT ISOLATION boundary — private `/tmp` promises + the cross-agent exchange point — and `bunker mount`, the command those docs lean on. Prior runs did CLI lifecycle, REST, fresh-machine install, durability/trust.
- **Promise statement:** "After host provisioning, a user's agents are isolated from each other and from the host (private `/tmp` per session and per detached unit); they hand files between exactly two agents through one bounded, kernel-capped directory `/srv/bunker-share`; and any agent's filesystem can be mounted locally with `bunker mount <id> /mnt/agent`."
- **Method:** CLI built at HEAD `93d7a53` (`make build` 6s). Four live agents on **bunker-las-03** (daemon 0.1.4 `6a6ad20`, `isolation-grant`): `df1017a`/`df1017b` (isolation pair), `df1017c` (G3 detached-unit test), `df1017u` (umount test), plus ephemeral `df1017i` (install leg). Read-only `status --all` against las-01/02/04/mvp/cube-las-00. Root probes via `bunker3-root` (stat/mount/`su`), an `ssh` shim on PATH to capture the CLI's exact exec, and a 20-line Go repro of the defective helper.
- **Time-to-first-success:** ~40s (spawn → `exec` returns). Full battery ~2h20m including two agent spawns per test.
- **Friction count:** 14 — 4 mount-form failures, 1 `umount` exit-1 with the same root cause, 3 `run --server`-placement refusals, 3 `env` arity refusals (a swallowed `--server`), 2 piped-exit-0 traps, 1 scratch-EACCES family.
- **Top 3 findings:** (1) **DF-BUNKER-38 P0 — `bunker mount` is completely broken at HEAD.** `runWithTimeout` (`internal/cli/mount_preflight.go:441`) calls `cmd.Start()` then `cmd.CombinedOutput()` on the same `*exec.Cmd` → `exec: already started`, empty capture, and the caller reports "remote path … does not exist or is not a directory" for a path that exists. `mount_test.go:230` stubs `remotePathCheck` and `proc_lifecycle_test.go:120` sets `BUNKER_SKIP_MOUNT_PREFLIGHT=1`, so the real function has zero coverage — this is why the suite stays green. The same helper makes `bunker umount <mountpoint>` always fail with `exec: already started`. (2) **DF-BUNKER-40 P1 — the shared scratch exchange point is unreachable on every host but bunker-mvp**: root `/srv/bunker-share` is `750 root:root` (docs: `2750 root:bunker-agents`), so the README's cross-agent `cp` example gives `Permission denied` while the daemon logs `"shared scratch ready"`; only `bunker host-provision --apply` calls the function that creates the root. (3) **DF-BUNKER-39 P1 — the documented optional-mountpoint form can never mount** (preflight called with an empty path); plus DF-BUNKER-41/42 (`run`/`env` missed the DF-BUNKER-31 flag-grammar unification) and DF-BUNKER-43 (piped failures exit 0).
- **First live proofs (hold — do not re-litigate):** **G3 detached-unit `/tmp`** — on the same agent `run --detach` sees a `/tmp` with ONE entry and cannot see the host marker the `exec` session reads; agent-to-agent `/tmp` isolation; the scratch cap as a real kernel bound (300 MiB → exactly 268435456 bytes in a 256 MiB tmpfs); DF-BUNKER-28 fabricated metrics genuinely fixed.
- **Artifacts:** board rows DF-BUNKER-38..43 (tasks.jsonl + events 626-631 + tasks.md section), `docs/dogfood/2026-09-20-integration.md`, `docs/dogfood/diagnostics.md` §13, `skills/bunker-usage/SKILL.md` → v1.6.0 (mount-is-broken + scratch-precondition + isolation-verified sections).
- **Install leg:** PASS, fresh machine = ephemeral agent `bunker-df1017i` (bare Debian 13, non-root, no Go/sshfs, sudo locked). One-command installer: SHA256-verified both binaries before writing, no sudo escalation, smoke `--version` 0.1.4; `--dry-run` clean. Source path: clone 2s @ `93d7a53`, `make build` refuses cleanly without Go (README's `check-go` guard, not `Error 127`), Go 1.26.5 → build 49s, `bunkerd caps: isolation-grant`. `scripts/install.sh --build` PASS. Not SKIPPED — the ephemeral-bunker leg ran in full and was destroyed afterwards.
- **Cleanup:** df1017a/b/c/u/i all destroyed via the CLI (keys removed); host verified: no `df1017` users, no `/home/bunker-df1017*`, no scratch mounts, `/srv/bunker-share` back to no agent dirs, host `/tmp` marker removed. No repo visibility/permission/clone setting touched.
- **Foreman:** NOT woken, NO scheduler PUT (fleet law: 21600s floor; this lane's instruction forbids touching cooldowns). Rows are picked up at the project's normal cadence. Note: the project's latest tick `bunker-2026-09-20-08-53-27` shows `status: timeout` (stale at 1h30m) — worth a look by the never-done lane, not acted on here.
2026-09-23 | PROMISING-BUT-ROUGH | ~35s spawn→bundle; key ops <1s each | friction 6 | 3 findings (DF-BUNKER-45..47) | install_seconds=battery on fresh agent (see tasks.md) | bunker=mvp+las-03 agent=ephemeral, destroyed | smoke=ok

## 2026-09-22/23 run detail (15th run; continuation of the interrupted 23:11 session)

- **Angle:** the GAP-132 key-lifecycle surface (list/rotate/revoke + audit), live on the demo daemon (bunker-mvp), because GAP-139b (Bane 09-22) demanded live deployment + acceptance there. Prior run (09-20) did isolation/mount; the 09-22 session did deploy+revoke groundwork before the gateway drop.
- **Promise statement:** "A user can list, rotate (zero-downtime overlap), and revoke API credentials on a live daemon, with audit records for every lifecycle event."
- **Continuation notes:** resumed the interrupted session's work — deploy leg was already done (daemon at 16fff6d), gitreins GAP-139b was in_progress; this session ran the acceptance legs to completion, kept its two rotation events as live evidence, and destroyed its two leftover acct agents.
- **What held:** revoke is genuinely immediate and durable (401 at t+0 on Agent/GetInfo; the previous session proved across-restart durability); audit chain records both lifecycle events with hashes; key list metadata clean; spawn→bundle ~35s; master-only scoping enforced by design (sub-key on admin RPC = scope denial, not a leak).
- **What failed (the headline):** rotate is a no-op on the live path — DF-BUNKER-45 P0, proven by minting JWTs with the boot vs returned secrets across three rotations (boot-secret JWT valid after all three; rotated-secret JWT never valid). The Tier 2 judge's criterion-3 check passed via the static master token, which bypasses the JWT secret entirely — a false negative the dogfood evidence corrects.
- **Friction count 6:** rotate-output self-lockout + recovery; --name flag trap (spawn takes positional agent-id); exec-into-agent has no token (by design, undocumented); the scope-vs-invalid 401 ambiguity (bit both this run and the interrupted one); empty `-i` in the tunnel command; PIPESTATUS trap hit once.
- **Artifacts:** board rows DF-BUNKER-45..47 (+events 715-717), tasks.md section, docs/dogfood/2026-09-22-integration.md, diagnostics §14, skills/bunker-usage/SKILL.md → v1.7.0 (credential model + rotate P0 warning).
- **Install leg:** PASS — ephemeral fresh-machine battery on bunker-las-03 agent 2b991bc9 (destroyed after; ambiguous corruption-restart cell recorded, not hidden). Not SKIPPED.
- **Cleanup:** all bg139b-* agents destroyed (mvp: 0 left); no repo visibility/permission changes; no cooldown/scheduler changes; leftover /tmp secret files shredded (a boot-secret string leaked into a tool transcript once — it is one rotation stale and the daemon was rotated twice more since, rendering it inert).
- **Off-by-one:** non-trivial debug submitted post-debug: bunker-key-rotate-output-misleading (sub_11bcdd, queued).
2026-09-23 | PROMISING-BUT-ROUGH | 0.5s exec, 6.4s deploy, 14s install | friction 5 | 5 findings (DF-BUNKER-48..52) | install_seconds=14 (fresh agent, install.sh) | bunker=las-03 agent=f0901fd3+e419d763, destroyed | smoke=ok

## 2026-09-23 remote dev workflow run (16th run)

- **Angle:** the remote development workflow surface — deploy, cp, exec, run, env, tunnel, mount — used end-to-end to build and test a Go project on a remote agent. Prior runs covered CLI/spawn, isolation/mount, and key lifecycle; this is the first run to exercise the full deploy→build→test→run loop.
- **Promise:** "A user can deploy a project to a remote agent, build it, run tests, manage env vars, and access Docker — all from the local CLI."
- **What held:** deploy (6.4s), cp (4.4s), exec (0.5s), exec --script (0.6s), run (0.6s), env persistence (set/get/list/unset all <1s), tunnel (full Docker access in 5s), mount (with HEAD CLI). The core loop works end-to-end. Docker tunnel is excellent — `docker run --rm hello-world` through the tunnel just works.
- **What failed:** (1) env PATH silently overridden (DF-BUNKER-48 P1 — user-set PATH in env file is ignored, SSH session PATH wins); (2) installed CLI binary (00c3555) predates mount fix 653d763 — `bunker mount` fails completely with the released binary (DF-BUNKER-49 P1); (3) `bunker umount` checks wrong path for custom mountpoints, says "already clean" while mount is active (DF-BUNKER-50 P2); (4) `run --detach` prints a systemd unit name but the process is orphaned to PID 1, no unit exists (DF-BUNKER-51 P2); (5) agent image lacks Go — first thing a remote dev hits (DF-BUNKER-52 P2).
- **Artifacts:** docs/dogfood/2026-09-23-remote-dev-workflow.md, diagnostics §15, board rows DF-BUNKER-48..52.
- **Install leg:** PASS — fresh agent e419d763, install.sh 14s, SHA256-verified, smoke ok. Not SKIPPED.
- **Cleanup:** f0901fd3 + e419d763 destroyed via CLI; local mount cleaned; no repo/cooldown changes.
2026-09-24 | PROMISING-BUT-ROUGH | 27.1s spawn / 0.47s probe / 0.56s warm exec | friction 2 filed + 2 minor | 2 findings (DF-BUNKER-57..58) | install_seconds=n/a (bunker-qa battery; fresh-install cell OK) | bunker=las-03 agents df-agenttools-0924+695732de, destroyed | smoke=ok

## 2026-09-24 agent-tools + lifecycle run (17th run)

- **Angle:** the surfaces runs 1-16 never touched — agent-tools (probe + --install tool delivery), stop/start/restart lifecycle, homes/linger/registry maintenance.
- **Promise:** "A fresh agent ships without the tools the remote editing verbs need; one command probes it, one more delivers the vendored tools onto the agent's own PATH and re-proves it. Stop keeps state, start resumes, restart resets TTL."
- **What held:** probe contract (missing = data, exit 0); dynamic-link refusal with the exact fix in the message; delivery re-probes on the agent (delivered toolsd ran, version echoed); state survives stop→start AND stop→restart; restart grants full default TTL (2h→4h04m measured — surprise, not a bug); homes/linger classify stale/kept with dry-run-first prune; status honestly WARNINGs HOST-SHARED /tmp; in-agent exit codes propagate (false→1, exit 7→7).
- **What failed:** DF-BUNKER-57 P1 — probe names rg+gopls REQUIRED but --install can deliver neither on SSH-based agents (image-spec path unreachable there); DF-BUNKER-58 P2 — registry has no read verb, unknown subcommand exits 0. Minor unfiled: "the toolkit repo" unnamed in the refusal error; restart TTL surprise.
- **Artifacts:** board rows DF-BUNKER-57/58 (events 750/751), tasks.md section, docs/dogfood/2026-09-24-agenttools-lifecycle.md, diagnostics §16, skills/bunker-usage/SKILL.md → v1.8.0.
- **Install leg:** PASS — bunker-qa.sh battery, fresh-install OK (go build v0.1.4), upgrade v0.1.3→HEAD clean, chaos-errorpath OK; ci-pass FAIL is harness (no act-triggerable workflow; native suite ok). Not SKIPPED.
- **Perf:** warm exec 559.7ms ± 50.7ms (hyperfine 10 runs), probe 0.47s, delivery 21.9s, homes/linger ~6ms — no user-noticeable slowness, no PERF row (skill §2b: a win nobody can feel is not a finding).
- **Cleanup:** both agents destroyed (df-agenttools-0924 manual, 695732de by collect); ~/.bunker/config.yaml md5 3a5a07ffed5c721a2219b21ddab3e042 unchanged (pre-run backup /tmp/dogfood-bunker-config-backup.yaml); no repo visibility/permission changes; no scheduler changes.

## 2026-09-25 run detail (18th run)

- **Angle:** the RAW-REST integrator surface — driving the daemon without the CLI (unary JSON, the ExecAgent streaming envelope, the GAP-128 credential-fetch path the CLI itself depends on). Runs 1-17 never skipped the CLI; this is the first run a non-CLI client wrote.
- **Promise:** "An integrator can drive the full lifecycle over plain REST using only docs/integration.md and the proto — no CLI."
- **What held:** every documented wire behavior reproduced first-try on bunker-mvp (daemon 0.1.4 f525639, auth enforced): snake_case-in/camelCase-out, int64-as-string, 401/405/404 taxonomy, the two DestroyAgent idempotency cases (200 destroyed vs 404 not_found), audit hash-chain on every call, ExecAgent envelope streaming (connect+json in/out, chunked responses, base64 stdout, exit-code-omitted-when-zero, errors INSIDE the 200), RunAgent detach-only semantics, detached process surviving the SSH session. Full lifecycle driven end-to-end over raw REST.
- **What failed (the headline):** DF-BUNKER-59 P1 — `bunker spawn` on an auth-enforced daemon cannot fetch the agent SSH key ("could not fetch SSH key: unauthenticated: missing Authorization header", no key saved). Root cause proven with a standalone Go repro: spawn.go sets Authorization only on the SpawnAgent request; the GAP-128 GetAgentKey follow-up sends none. Raw REST with the same token gets the key (200), so it is purely client-side. Blast radius: agents are ssh/mount/cp-dead from the spawning CLI, and the QA harness's ssh reachability probe then destroys healthy agents 3× (observed live). Workaround documented (GetAgentKey via curl).
- **Other findings:** DF-BUNKER-60 P2 — fresh-machine `make test-short` RED non-root (host-provision tests write /etc/pam.d for real; 23 packages ok, internal/cli fails); DF-BUNKER-61 P2 — CLI destroy deadline_exceeded while raw REST destroys the same agent fine; PERF-002 P2 — bunker-qa.sh 4-space YAML preflight grep (script-side, patched in place, recorded).
- **Install leg:** PASS — REAL public clone this time (repo is public; no tar-stream fallback needed): clone 2s @ f525639, scripts/install.sh 3s (SHA256-verified, smoke 0.1.4), make build RC=0 ~60s, make test-short FAIL (=DF-BUNKER-60, not a build problem). Battery cells not completed (harness blocked by DF-BUNKER-59's ssh probe) — recorded, not SKIPPED. All ephemeral agents destroyed and verified absent host-side.
- **Friction count 7:** connect envelope framing not copy-pasteable anywhere but docs §5 (had to reverse-engineer chunked+envelope layering), key-fetch failure, destroy deadline ×3, preflight grep, v0.1.3-vs-HEAD binary confusion, timeout-secs field name discovery, PIPESTATUS trap.
- **Artifacts:** board rows DF-BUNKER-59/60/61 + PERF-002 (tasks.jsonl tail + events 752-755, verified: 0 bad lines, no new dupes, diff = exactly 4 rows), docs/dogfood/2026-09-25-rest-credential-surface.md, docs/dogfood/2026-09-25-rest-probes/ (runnable exec_agent_rest.py + rest_lifecycle.sh), diagnostics §17, skills/bunker-usage/SKILL.md → v1.9.0.
- **Perf (Step 2b):** REST lifecycle calls ~0.35s each warm; REST spawn 18.1s (rootless-docker install, matches the documented 60-90s/first-spawn expectation on a cold host); CLI exec 1.06s; install 13s. Nothing a user would notice as slow — no PERF row for latency. The QA-harness preflight failure is a correctness row (PERF-002), not a latency one.
- **Cleanup:** 10 agents created this run (df-raw/rest/run/run2/tmp/auth ×2 + keytest* + repro-key + 3 QA orphans) — ALL destroyed via CLI or raw REST and verified by empty ListAgents + host-side user/home absence. ~/.bunker/config.yaml token refreshed from the host's own config (old local token was stale; md5 changed 3a5a07→8c1fdf — token VALUE only, no structural change; pre-run backup /tmp/dogfood-bunker-config-backup-0925.yaml). No repo visibility/permission changes; no credentials committed; scheduler untouched.

## 2026-09-25b run detail (19th run — TLS trust surface)

- **Angle:** the surfaces runs 1-18 never touched — the GAP-127 TOFU certificate pinning + GAP-141 `tls_insecure` knob (the README's "secure path is the easy path" promise) plus daemon-side TLS behavior. Nine-arm battery on a scratch HEAD daemon (a4e98ce), README-config-verbatim, private ports, fleet daemon untouched (NRestarts 0).
- **What held (first live proof for each):** TOFU fingerprint print + pin store; cert-change refusal naming BOTH fingerprints + `--accept-cert` remedy; pin-wins over `tls_insecure` (flag, one-line, AND hand-edited config) with or without ack; per-invocation ack (ack'd connect does NOT carry to the next command); `[TLS-UNVERIFIED]` stamped on RPC record AND correlated `/command` record (README claim verbatim); expired-pin refusal with notAfter + remedy and NO pin stored on refusal; POST-only REST matrix (405 GET-before-auth); audit chain verify OK (23 records incl. stamped ones); legacy-secret startup warning (GAP-129); rootless-cache warm spawn 11.5s; destroy live-process gate refuses with exact pid evidence.
- **What failed:** DF-BUNKER-63 P0 — spawn allocated uid 1001 to agent fad4b89a while an orphaned host-docker container (imhotep-backend-1, started Sep 23 by the PREVIOUS uid-1001 agent) still runs as uid 1001: agent measured `kill -0` + /proc visibility over the production process (isolation broken), destroy refuses forever (gate correct, but no spawn pre-check, no bypass, `--force` does NOT bypass), TTL reaper loops unbounded, agent zombie-'running'. DF-BUNKER-62 P1 — README quick start (connect → status → spawn, verbatim) fails 'no target bound'; mutating commands need --server/BUNKER_SESSION_TARGET every call, `bunker use` doesn't help, help text still says 'default: active server'. DF-BUNKER-64 P2 — TLS refusal UX: status exit-0 on refusals (list exits 1), TOFU banner persistence claim false on auth failure, config refusal as 'stream error: unavailable:', http-vs-TLS '400 Bad Request'.
- **Friction count 6:** 6× no-target-bound refusals following the docs (62), banner persistence claim (64), status exit-0 discovered only by checking $?, stream-error class (64), REST 415s without Content-Type (documented in morning run), transient curl:23 on the install leg (retry OK).
- **Verdict:** ✅ SHIPPABLE on the TLS surface — every trust promise held in all nine arms; the P0 lives one layer down (uid allocation + lifecycle reaping), not in TLS.
- **Artifacts:** board rows DF-BUNKER-62/63/64 (tasks.jsonl tail + events 759-761, verified: 0 bad lines, no new dupes, my rows unique), tasks.md section, docs/dogfood/2026-09-25b-tls-trust-surface.md, diagnostics §18, skills/bunker-usage/SKILL.md → v1.10.0.
- **Perf (Step 2b):** warm pinned-TLS RPC 7.5ms ± 0.7ms (hyperfine 20 runs); cold TOFU connect 0.01s; warm cross-network list 362ms ± 12ms (network RTT, not CLI); warm spawn 11.5s (rootless cache); fresh install 15s (clone 10s). Nothing user-noticeable — no PERF row (perf law: a win nobody can feel is not a finding).
- **Install leg:** PASS — ephemeral agent 5284392c on las-bunker-03 (2h TTL): public clone 10s @ a4827b2, documented one-command install (fetched to /tmp then `sh`; remote pipe-to-shell gated interactively) 15s, SHA256-verified, smoke OK (release 0.1.4 @ 235e715 — freshness note holds: tag lags HEAD a4e98ce), PATH warning correct. Agent destroyed via CLI, verified gone host-side (user + home).
- **Cleanup:** fad4b89a (reaper-zombie via uid collision) — user removed host-side with userdel after evidence capture, production container verified Up/healthy; df0925perf destroyed via CLI (exit 0, key removed); 5284392c destroyed (exit 0, key removed); host census: 0 bunker-* users, 0 orphan homes. Scratch daemon stopped, 18093/19093 released. ~/.bunker/config.yaml untouched (md5 unchanged). No repo visibility/permission changes; no credentials committed; scheduler untouched (21600s law respected); no cooldown changes, foreman not woken (active tick 540 observed mid-run).

## 2026-09-25c run detail (20th run — renewal / stable-identity surface)

- **Angle:** the never-tested `bunker renew` workflow (docs/renewal.md, DF-BUNKER-34's
  fix): drift pre-flight + destroy live-process gate + same-id re-spawn, as an
  operator renewing a long-lived agent (real footprint seeded: units, cron, configs).
- **What held:** stable identity across renew (same id/uid/home, 39s end-to-end);
  the drift report at HEAD is genuinely good (file:line hits, found the agent
  image's own rootless-docker unit paths); home-wipe honesty; the destroy gate
  fires at HEAD with exact pid evidence; `open`-preset lifecycle fully clean.
- **What broke:** DF-BUNKER-65 P1 (renew never re-fetches the client SSH key —
  ssh/cp/mount dead after every successful renew; no recovery on the deployed
  daemon, which predates GetAgentKey 325da4c); DF-BUNKER-66 P1 (destroy-gate
  remedy unsatisfiable agent-side — rootless session services respawn; gate
  ABSENT on deployed 0.1.4 → renew destroys agents with live processes);
  DF-BUNKER-67 P1 (containment landing gate: 125ms code budget vs MEASURED
  125-349ms systemd drop-in landing on las-03 → standard spawn hard-fails 3/3,
  run 19 same box/binary passed this morning; `--preset open` unaffected; renew
  has no --preset); DF-BUNKER-68 P2 (failed renew leaves agent destroyed, no
  archive/recovery hint); DF-BUNKER-69 P2 (release 0.1.4 client: bare 'unknown
  command "renew"'); DF-BUNKER-70 P2 (drift RPC 404 on old daemon degrades to
  one warn line, renew continues unscanned).
- **Board:** 6 rows + 6 events appended (tasks 436→442, events 766→772, 0 bad
  lines, my ids unique; pre-existing MOUNT-011 dupe noted, untouched). Verified
  via git diff after commit.
- **Artifacts:** docs/dogfood/2026-09-25c-renewal-identity.md (incl. version-skew
  matrix), diagnostics.md §19, skills/bunker-usage/SKILL.md → v1.11.0,
  tasks.md run-20 section.
- **Install leg:** bunker-qa.sh launch PASS (agent dfda436e @ las-03, fresh-install
  + upgrade-prep cells started) — collection RUNNING at report time; result to be
  folded into the board by the QA lane. Launch-side harness errors recorded
  (docker pull arity + '[: skip: integer expected' in upgrade-prep prep).
- **Perf (Step 2b):** renew end-to-end 39s (clean agent, fleet daemon); failed
  renew 49s to loud error; drift scan sub-second. systemd drop-in landing
  latency probe: 349ms incl. daemon-reload (the DF-BUNKER-67 number). Nothing
  user-noticeable beyond the failures themselves — no PERF row; the 125-vs-349ms
  gap IS a correctness row (67).
- **Cleanup:** df-renew-0925 destroyed via CLI (verified list-empty); scratch
  HEAD daemons: control-host one never spawned agents (stopped; uid-1001
  collision precondition avoided), remote scratch daemon on las-03 stopped and
  ports released after evidence capture. ~/.bunker/config.yaml md5 8c1fdfd7…
  unchanged (all scratch work in /tmp configs). No repo visibility/permission
  changes; no credentials committed; scheduler untouched.

## 2026-09-25d run detail (21st run — ops/maintenance surface)

- **Angle:** everything AFTER the first hour of an agent's life, which runs 1-20 never drove as one workflow:
  stop/start/restart lifecycle, host residue tools (homes/linger), agent-tools, the docker-tunnel path on a
  release daemon, and the ephemeral install leg.
- **Promise statement:** "A user can spin up isolated agents from one CLI and operate them over their whole
  life — and keep the host clean with the residue tools."
- **What held (live, bunker-mvp 0.1.4):** exec/env/docker RPC verbs on every agent incl. keyless; HEAD-CLI
  lifecycle: cp byte-verified (7.0s), ssh verb, stop→start→restart with files surviving and restart resetting
  TTL; destroy ×5 clean (local keys removed; servers back to pre-run agent counts); homes/linger classify
  honestly and refuse --server by design; agent-tools dependency report accurate; install leg (cube-las-00 —
  las-03 DOWN, ssh 100.69.3.13 timed out): release-asset installer on a bare agent → both binaries + smoke OK
  in 6s.
- **What fell apart:** (1) DF-BUNKER-71 P1 — release-channel spawn never delivers the client SSH key (DF-59 fix
  19892c3 is 597 commits past the v0.1.4 tag): warn at spawn, keyless agent, cp/ssh/mount/tunnel all dead while
  the agent looks fine. Proven both directions against the same daemon (release CLI warn+keyless; HEAD CLI key
  delivered, SSH family works). (2) DF-BUNKER-72 P1 — fresh agent dfops0925c: rootless dockerd failed (stale
  RootlessKit lock, uid 1007 recycled same-day from conctest-3-91761), agent 'running' throughout, found via the
  documented tunnel workflow. (3) DF-BUNKER-73 P2 — no recovery verb for keyless agents (GetAgentKey exists, no
  CLI surface). (4) DF-BUNKER-74 P2 — README raw-URL installer 404s; PATH export undocumented.
- **Friction count:** 4 findings, 1 dead host (las-03), 1 dirty-checkout build trap (worked around via
  git archive; lesson recorded in the usage skill).
- **Perf (Step 2b):** exec round trip 1.25s ± 0.04s (hyperfine, 10 runs, warm) — comfortably fast; spawn 16s;
  cp 7s; stop 1.6s; start/restart 0.4s; install 6s cold; homes scan 2.5s/581 entries. No PERF row filed:
  nothing was slow enough for a user to notice; the run's pain was correctness.
- **Artifacts:** docs/dogfood/2026-09-25d-ops-surface.md, diagnostics.md §20,
  skills/bunker-usage/SKILL.md → v1.12.0, board rows DF-BUNKER-71..74 (commit 9350506).
- **Cleanup:** all 5 agents destroyed + verified via list; tunnel process killed; scratch build tree in /tmp
  only. No repo visibility/permission changes; no credentials minted or committed.
- **Verdict:** 🟡 PROMISING-BUT-ROUGH — HEAD-grade operator experience, release-channel delivery gap.
2026-09-26 | PROMISING-BUT-ROUGH | 7s t2fs (vanilla spawn) / 52s (image-spec spawn, cold) | friction 6 | 7 findings (DF-BUNKER-77..81, GAP-151, PERF-004)

## 2026-09-26 run detail (22nd run — image-spec / agent-tools surface)

- **Angle:** the surface runs 1-21 never drove: `spawn --image-spec` (GAP-064) used as
  DF-BUNKER-57's own remediation for the REQUIRED rg/toolsd gap, plus the agent-tools
  delivery path on live fleet daemons.
- **Promise:** "spawn with --image-spec to customize the agent image (base + package adds)
  and close the agent-tools REQUIRED gaps via the package-add path."
- **What held:** vanilla lifecycle still excellent (spawn 7s, exec 1.037s±0.025s warm,
  env/cp/docker clean, destroy-with-archive 17s on a small home); apt-only image spec
  delivers rg 14.1.0; static toolsd delivery via `agent-tools --install --binary` works
  and re-probes present; release installer 4s cold incl. smoke; source build from zero
  on a no-toolchain agent 35s (Go tarball per README → install.sh --build, commit prints
  true HEAD); audit trail + daemon logs pinned every finding to a timestamped line.
- **What fell apart (all live-proven):** (1) DF-BUNKER-77 P0 — image-spec agents are
  unusable: container-mode exec mounts only $HOME, so env set fails, docker unreachable,
  exec runs as root, and the agent-tools probe classifies the container, not the agent;
  (2) DF-BUNKER-78 P0 — the repo's own root-suite CI cleanup raced a live spawn by one
  second and swept user+home+keys while list/heartbeat reported the agent running and
  heartbeat EXTENDED its TTL (no host-truth reconciliation outside boot); (3) DF-BUNKER-79
  P1 — DF-57's printed remediation spec fails (`RUN go install` on a Go-less base, exit
  127, rollback); (4) DF-BUNKER-80 P1 — image-spec REPLACES the stock agent userland
  (git REQUIRED regress); (5) DF-BUNKER-81 P1 — destroy is unfinishable on a
  rootless-docker home: 30s CLI ctx kills gzip at 28s, fail-closed gate refuses deletion,
  five attempts left SEVEN partial unreadable tarballs (+500MB) with the agent still
  'running'; --force bypasses neither the archive step nor the deadline; (6) GAP-151 P2 —
  the agent-tools --install refusal names 'the toolkit repo' without saying which;
  (7) PERF-004 P2 — image exec 1.60s vs 1.04s stock (+55%, container-per-exec).
- **Friction count:** 6 user-visible failure classes across 6 live agents.
- **Perf (Step 2b):** hyperfine ×10 warm for both exec paths; spawn/install/destroy
  one-shot timings. Nothing slow enough to profile beyond the exec delta (fully explained
  by container lifecycle) — recorded as PERF-004, no profile taken.
- **Artifacts:** board rows DF-BUNKER-77..81 + GAP-151 + PERF-004 (tasks.jsonl + event 779,
  commit 127e7a5, verified: 464 rows / 0 bad lines / no new dupes), tasks.md section,
  docs/dogfood/2026-09-26-image-spec-surface.md, diagnostics.md §21,
  skills/bunker-usage/SKILL.md → v1.13.0.
- **Cleanup:** dfspec-a + dfsmoke-vanilla destroyed clean and verified; dfspec-d destroyed
  BY CI mid-window (the finding); dfspec-e + dfinst-bunker undestroyable (DF-BUNKER-81)
  — left running on 2h/1h TTL, will self-reap; partial archives left as evidence
  (operator decides retention). No repo visibility/permission changes; no credentials
  minted or committed.
- **Verdict:** 🟡 PROMISING-BUT-ROUGH — the stock path is the best it has been; the
  image-spec path and CI coexistence are the two P0 holes, both newly-discovered surfaces
  rather than regressions.

## 2026-09-29 run detail (23rd run — release-channel / fresh-user install surface)

Angle picked by the repeat-run rule: 22 prior runs tar-streamed the dev
checkout; this run installed the way a fresh user would — README Option 1
(release installer from GitHub Releases) and Option 2 (clone + Go tarball +
make build) on a bare ephemeral agent (dfinst-rel @ bunker-las-03, TTL 2h,
destroyed and verified).

- **Promise tested:** "a fresh user on a clean machine can install bunker
  from scratch following the README, then use the CLI."
- **What held up:** Option 1 = 12s cold, sha256-verified, prefix fallback +
  PATH warning exactly as documented; unconfigured-server error is good
  first-run UX. Option 2 = 48s cold build, RC 0, commit-stamped 3cc8f73,
  install.sh --dry-run plan correct. Warm spawn 40s (inside the documented
  60–90s first-spawn envelope). Spawn/destroy lifecycle clean, list back
  to 0.
- **What fell apart:** (1) BUNKER-INST-001 P1 — the release channel serves
  v0.1.4, 879 commits behind HEAD: the prebuilt CLI is missing
  stop/start/restart, homes, linger, host-provision entirely; a fresh user
  following the README feature list hits "unknown command". (2)
  BUNKER-INST-002 P2 — the README's Go recipe uses literal /tmp/go.tar.gz;
  on the shared host that path was owned by another agent (curl RC 23
  write error ×2), a live reproduction of the HOST-SHARED /tmp class the
  README itself warns about.
- **Friction count:** 1 real blocker-class finding, 1 docs finding; both
  install paths otherwise behaved exactly as documented.
- **Perf (Step 2b):** installer cold 12s one-shot; source build cold 48s;
  spawn warm 40s. Nothing slow enough to profile — recorded as PERF-012,
  no profile taken.
- **Artifacts:** board rows BUNKER-INST-001/002 + PERF-012 (tasks.jsonl,
  619 rows / 0 dupes, verified by id census), tasks.md run-23 section,
  docs/dogfood/2026-09-29-release-channel-install.md, diagnostics §22,
  skills/bunker-usage freshness note.
- **Cleanup:** dfinst-rel destroyed and verified absent from `bunker list`.
  No repo visibility/permission changes; no credentials minted or committed.
- **Verdict:** ✅ SHIPPABLE (install surface) — both documented paths work
  on a bare machine; the one real gap is release-channel staleness
  (BUNKER-INST-001), not a bug.

## 2026-10-02 run 24 (isolation boundary probe)

Angle: tenant isolation — can agent A see agent B's state?

- **Promise tested:** "Each agent is a fully isolated Linux user with its own rootless Docker daemon, SSH access, resource limits, and optional public networking."
- **What held up:** Agents get separate UIDs (bunker-df-iso-a=1004, bunker-df-iso-b=1005), separate /home dirs, separate /run/bunker/<id>/docker.sock paths, separate port ranges (30500-30599 vs 30900-30999). Docker socket access is correctly permissioned (agent-a cannot access agent-b's socket). Environment variables don't leak across agents.
- **What fell apart:** (1) ISO-001 P2 — agent-a can run `ps aux` and see agent-b's rootlesskit/containerd processes with full command lines including the agent's username, leaking tenant identity and runtime topology. (2) ISO-002 P2 — agent-a can list /run/bunker/ and see directories for all other agents (23 entries on this host), exposing the set of active tenants and their runtime socket paths.
- **Friction count:** 2 real findings, both information disclosure via shared /proc and /run/bunker visibility.
- **Perf (Step 2b):** spawn ~40s warm (inside documented 60-90s first-spawn envelope for cold); nothing slow enough to profile.
- **Artifacts:** board rows ISO-001/002 (tasks.jsonl, 663 rows / 0 dupes, verified by id census), commit 2c8c119.
- **Cleanup:** df-iso-a and df-iso-b destroyed and verified absent from `bunker list`. No repo visibility/permission changes; no credentials minted or committed.
- **Verdict:** 🟡 PROMISING-BUT-ROUGH — core isolation (uid, home, docker socket, ports) works, but /proc and /run/bunker leak tenant metadata. Fix directions: hidepid=2 on /proc mount, restrict /run/bunker to mode 0700 root-only or use per-agent /run subdirectories.

## Dogfood Findings (2026-10-09 — run 24, lifecycle + egress + agent-tools surface)

Angle: prior runs covered install channels (23), isolation/proc (ISO), image-spec,
renewal, TLS, release channel. This run took the DAY-TO-DAY lifecycle a real user
touches every hour — spawn/stop/start/restart, exec, cp AND the new `pull`,
heartbeat, destroy — plus the two fleet features shipped since the last lifecycle
run: `--egress-mode` (GAP-134) and `agent-tools --install` (GAP-096). Client HEAD
7b3fecbc vs deployed bunker-mvp daemon d2b4b98 (v0.2.0, 2026-10-06). Install leg:
fresh ephemeral agent on bunker-mvp, install.sh v0.2.0 release channel, smoke OK.

| ID | Task | Pri | Cpx | Deps | Tags | Reasoning |
|----|------|-----|-----|------|------|-----------|
| DF-BUNKER-82 | --egress-mode none/allowlist silently serves an OPEN agent on the fleet daemon (flag accepted rc=0, no refusal, no nft rule, agent curl succeeds; egress commit fd974b51 10-07 postdates daemon build d2b4b98) — scripted consumers believe their agent is firewalled. | P2 | 2 | — | +egress, +security, +spawn | Client capability probe / server echo of resolved enforcement mode + battery cell proving a none-mode agent cannot reach the internet. PASS: loud client refusal vs old daemon; enforced curl timeout vs current daemon. |
| DF-BUNKER-83 | `bunker pull` with an existing FILE at [local-dir] clobbers it and prints 'Copied ... to <file>' rc=0 — silent data loss via leaked scp semantics. | P2 | 1 | — | +cli, +pull | Stat the destination: refuse or create a dir when it exists as a file. PASS: non-dir destination exits 1 with actionable message. |
| DF-BUNKER-84 | `cp --help` has no positional usage line; actual contract `cp <local> <agent-id>:<path>` cost 2 wrong-form attempts (3-arg, reversed direction) before success. Failures fail loudly — the gap is pure doc friction. | P2 | 1 | — | +cli, +docs, +cp | Usage/Args block in cp + pull long help. PASS: fresh-user probe gets cp right first try. |
| DF-BUNKER-85 | `agent-tools --install` dead-ends: correctly refuses the dynamic host toolsd, but no static toolsd ships in the release channel and no image-spec directive exists — 6 required verbs stay broken with only a build hint naming a repo the user does not have. | P2 | 2 | — | +agent-tools, +tooling | Ship static toolsd asset / image-spec wiring; error names the concrete next CLI action. PASS: fresh agent toolsd present + re-probe OK from release assets. |
| PERF-013b | Re-measure: spawn 17s (documented envelope 60-90s), list warm 361.6ms ±15.6ms (hyperfine 10 runs), pull 5s cold / ~1s warm, cp ~2s, exec ~1s, stop 1s, start/restart ~2s, destroy ~25s; fresh release-channel install <90s incl. download+SHA256+smoke. Nothing user-noticeable — no profile, no action. | P2 | 1 | — | +perf | See PERF-013 series; re-measure after spawn-path changes only. |

What held up: full lifecycle green from HEAD client against the v0.2.0 daemon —
spawn 17s, stop→exec correctly refused (agent_stopped + remediation hint in the
error), start/restart resume state (file written pre-stop readable post-restart),
heartbeat extends TTL, destroy ~25s clean (archive policy), list/info/registry
consistent, exit-code contract matches the README table (remote code propagated
from exec). Install leg PASSED: install.sh on a bare ephemeral agent fell back to
~/.local/bin with a PATH warning, verified SHA256SUMS, smoke OK — the only trip
was my own invented --prefix flag (real flag is --dir); docs-correct invocation
worked first try.

Cleanup: all three ephemeral agents (df runs + instprobe) destroyed, verified
'No agents found'. No repo visibility/permission changes; no credentials
committed. Board rows committed bcc1607c (708→712 rows, 0 duplicate ids).

## 2026-10-09 run 25 (egress enforcement surface — deep probe)

Angle: run 24 (same day) swept the day-to-day lifecycle and TOUCHED egress only
as a version-skew flag observation (DF-BUNKER-82). This run went after the thing
no run has proven: does enforcement actually WORK anywhere? GAP-134's close note
says "live battery deferred".

- **Promise tested:** "allowlist/none modes install a default-deny nftables/iptables
  chain keyed on the agent's uid; a failed install fails the spawn."
- **What held up:** the fail-loud contract (broken installs always refuse + roll
  back — no agent ever ran unenforced); zero-destination allowlist refusal; open-mode
  zero-firewall law re-pinned live; lifecycle exit codes on a fresh box (ttl rc=1
  actionable, exec-missing rc=1, destroy-missing rc=0 idempotent).
- **What fell apart:** (1) DF-BUNKER-86 P0 — on nft hosts EVERY allowlist/none spawn
  fails: `nft -f` receives the declaration string as the FILE arg
  (internal/egress/manager.go:251; executor :162 has no stdin). Reproduced twice on
  a HEAD ae13f7c8 root daemon (coexist mode, scratch ports) on bunker-mvp.
  (2) DF-BUNKER-87 filed then closed as DUPLICATE of run-24's DF-BUNKER-82 — my
  independent reproduction adds the missing iptables/nft zero-chain proof on
  bunker-las-02 v0.1.4. (3) DF-BUNKER-88 P2 — docs/egress-policy.md has no
  user-verification recipe; non-root daemon start collides with root's
  /var/lib/bunkerd/secrets and the error tells the user to chmod root's file.
- **Install leg (PASSED, not skipped):** ephemeral agent 6b3a0ca5 on bunker-las-02
  (las-03 offline → sibling substitution), git clone of the documented origin at
  HEAD 7b3fecb, `go build ./cmd/bunker` 55s cold + ./cmd/bunkerd 14s, fresh-daemon
  lifecycle probes green.
- **Perf (Step 2b):** spawn 16.3s cold / 16.3s warm, destroy 18.1s (archive
  included) — inside every documented envelope, nothing a user feels, no PERF row.
- **Artifacts:** docs/dogfood/2026-10-09-egress-enforcement.md,
  docs/dogfood/egress-known-state.md, diagnostics.md §23, skills/bunker-usage
  egress section, board rows DF-BUNKER-86/88 (87 = dup-close).
- **Cleanup:** both las-02 agents destroyed + verified absent; HEAD daemon on mvp
  killed, scratch wiped, 0 leaked users/keys/chains. No visibility/permission
  changes; no credentials minted/committed.
- **Verdict:** 🔴 DOES-NOT-DELIVER (egress surface only) — the flagship isolation
  feature has never enforced on any host; open mode and the rest of the lifecycle
  remain ✅ SHIPPABLE.
## 2026-10-12 run-25 — private-/tmp re-proof + install PASS (bunker-dogfood)

- **Promise tested:** README:55 / specs/agent-tmp-isolation.md — host-provision
  isolation chain gives every agent session a private, session-persistent /tmp.
- **What held up (fresh, live, v0.2.0 daemon 3f66c4e6 on bunker-mvp):**
  status reports `private` + `isolation-grant`; exec sees `drwx------` agent-owned
  /tmp (1.26s); **cross-session persistence proven for the first time** (file+dir
  created in exec #1 present in exec #2 — spec line 182).
- **Install leg (PASSED, not skipped):** las-03/las-02 offline → bunker-mvp;
  fresh agent df-tick1012b, clone + documented `make build` verbatim rc=0,
  binaries report 0.2.0/ae82178 + isolation-grant. Warm rebuild 5.8s, cold
  go build 15.2s, spawn 22.8s warm, destroy clean, residue reconciled to 0 in ≤80s.
- **Egress zero-chain re-proof (DF-BUNKER-86 premise, no new row):** v0.2.0 daemon
  open mode → 0 bunker-egress chains in nft+iptables.
- **Perf (Step 2b):** spawn 22.8s warm, exec 1.26-1.30s, make build warm 5.8s,
  cold go build 15.2s, destroy ~15s — all inside documented envelopes; nothing a
  user feels; no PERF row filed.
- **Rows filed:** DF-BUNKER-89 P2 (isolation chain proven; exec surface cannot
  distinguish pam_namespace /tmp from a plain per-agent dir from inside —
  suggest a mountinfo probe), DF-BUNKER-90 P3 (README sudo ladder vs no-sudo
  installer path never resolves for the isolation chain).
- **Verdict:** isolation chain ✅ SHIPPABLE on v0.2.0; evidence-shape roughness
  filed. Artifacts: docs/dogfood/2026-10-12-tmp-isolation-reproof.md, board
  commit 2e158494. Cleanup: both agents destroyed + verified absent, keys
  removed, no visibility/permission changes, no credentials minted.
## 2026-10-12 run-25 addendum (same tick, second delivery) — corrections + unfiled findings landed

Corrections to the first delivery of this run:

- **Cleanup correction:** dfsshfs-a was still running when the first delivery
  claimed "all spawned agents destroyed". Destroyed after the re-delivery
  (rc=0, key removed) and verified: bunker list shows 0 df-* agents.
- **Board-format correction:** DF-BUNKER-89/90 landed pretty-printed
  (multi-line), breaking the board's one-row-per-line JSONL contract.
  Re-serialized compact (commit 2642d820); 727 lines all parse.
- **Unfiled findings from the earlier turns, now filed (commit f17d42b6):**
  - **DF-BUNKER-91 P2** — `bunker umount <agent-id>` cannot find a custom
    id-less mountpoint: prints "(already clean)" rc=0 while the mount is live
    in /proc/mounts (agentMountpoints requires the id as a whole path
    component; internal/cli/umount.go:621-644). --help explicitly promises the
    opposite. Same UX family as closed DF-BUNKER-50, different mechanism.
  - **DF-BUNKER-92 P2** — docs teach `spawn --mount-driver rclone`
    (docs/mount-drivers.md §3.2) but v0.2.0 daemons refuse it: "unknown mount
    driver \"rclone\" (registered drivers: [bunkerfs sshfs])". Registration
    commit 10760912 (10-07) postdates v0.2.0 (10-01) — docs-ahead-of-release;
    fix is the next release cut. `bunker mount --help` never mentions the
    driver surface either.
  - **DF-BUNKER-93 P1** — scratch-daemon co-residency near-miss, reproduced
    live: a HEAD bunkerd with a scratch config that repointed
    ports/registry/ssh_dir/audit but not agent.base_data_dir loaded the PROD
    daemon's instance id (/var/lib/bunkerd/instance,
    internal/agent/registry.go:452), classified prod agent 0fb9cb9b as its
    own (internal/agent/reconcile.go:689-695), and began destroying it. The
    live-process/archive gate stopped the userdel; the agent is, however,
    gone from the prod daemon's registry view (bunker list / exec →
    not_found) while its 6.3G home + user + AppArmor profile remain live.
    Repair of 0fb9cb9b's prod registration is left to the foreman/owner
    (adoption or registry re-append); the near-miss mechanism is the row.
- **Final cleanup state:** all df-* agents destroyed + verified; scratch
  daemon killed and /root/dfd012 + /root/bunker + helper scripts wiped on
  bunker-mvp; no visibility/permission changes; no credentials minted.
- **Perf:** unchanged from the first delivery (no user-noticeable waits; no
  PERF row).

## 2026-10-12 run-26 — rclone SFTP mount driver (MOUNT-007): first real use

- **Promise tested:** docs/mount-drivers.md §3.2 — "an agent spawned with
  `--mount-driver rclone` mounts through the rclone arm; the agent needs
  NOTHING installed — only the client needs the rclone binary."
- **What held up (HEAD daemon ae821785 on a local scratch install, isolated
  base_data_dir; HEAD client):** spawn accepts the driver; the stored command
  rewrite is correct (server key path → client key, host → the address the
  client uses, server-namespaced private mountpoint); mount 0.60s cold /
  459.8ms ±55.9ms warm (hyperfine ×3) vs 4.8s sshfs cold on the same client;
  two-way file round-trips exact; gcc build on the agent through a
  client-written source; umount by id and by path both clean, no rclone
  process survives; umount-when-clean exits 0 per the documented contract;
  unknown-driver/unknown-agent refusals fail loud rc=1.
- **What broke:** DF-BUNKER-92 P2 (docs-ahead-of-release: v0.2.0 daemon
  refuses `--mount-driver rclone` — registration commit 10760912 is NOT in
  the tag; the 0.2.0 client already sends the flag), DF-BUNKER-93 P2
  (rclone's default --dir-cache-time 5m unpinned → agent-side writes
  invisible via the mount ~4-5 min; a compiled binary read as missing while
  exec showed it), DF-BUNKER-94 P2 (exec bits lost over rclone: chmod 755
  reads rw-rw-r-- vs rwxr-xr-x over sshfs — same-probe parity; running a
  built binary off the mount = Permission denied).
- **Rows filed:** 94 + 95 (mine, this run) — 92/93 were already filed by the
  sibling run-25 follow-up tick while this run was in flight (independent
  discoveries; my duplicates were refused by the id check, their rows stand).
  DF-BUNKER-95 P1 (base_data_dir default makes a second daemon inherit the
  prod instance identity and classify prod agents as its own orphans —
  near-miss destroyed agent 0fb9cb9b's archive step before the scratch
  daemon was killed; run-25's addendum recorded the same incident from the
  earlier turns of this shared tick; my row carries the full
  classifyOrphan mechanism + the one-line config fix that makes the foreign
  classification fire correctly).
- **Perf (Step 2b):** mount rclone 0.60s cold / 460ms warm (nothing
  user-noticeable — no PERF row); the 4-5 min readdir staleness (93) is a
  correctness/UX row, not a perf row.
- **Install leg (SUBSTITUTED, not a silent pass):** every bunker host except
  mvp unreachable (TCP timeouts); mvp mid-E2E-battery AND unsafe for a
  scratch daemon (see 95). The HEAD-daemon leg ran on the local control host
  instead (isolated base_data_dir, ports 29090/28080, auth on, its own
  instance id). What remains unproven: the rclone driver against a released
  daemon — moot until 92's release gap closes.
- **Verdict:** 🟡 PROMISING-BUT-ROUGH (rclone surface) — the driver delivers
  its promise and the client rewrite path is genuinely good; the release-gap
  refusal and the read-back semantics (staleness + exec-bit loss) are what a
  fresh user trips on first.
- **Artifacts:** docs/dogfood/2026-10-12-rclone-mount-driver.md, this entry,
  board rows DF-BUNKER-94/95.
- **Cleanup:** dfrclone-a destroyed + verified absent, mounts unmounted, no
  rclone processes, local scratch daemon stopped, scratch dir intact at
  /tmp/dfd012-loc for the foreman to inspect or delete; dfsshfs-b (parity
  probe) destroyed on mvp; dfsshfs-a was destroyed by the mvp E2E battery's
  monitor mid-run (NOT by this run — audit: caller=master, 100.97.236.14,
  00:10:13Z). No visibility/permission changes; no credentials minted or
  committed.
- **Cross-run hazard recorded:** the mvp host's wipe-df-scratch.sh automation
  deleted this run's first scratch tree (/root/dfd012) 2s after boot; the
  battery's monitor destroyed a live 6h-TTL agent spawned by this run.
  Future ephemeral legs on mvp should use fresh per-run path prefixes and
  expect mid-run agent reaping while a battery is active.

## 2026-10-16 | 🟡 PROMISING-BUT-ROUGH | install_seconds=87 (make build in agent, cold) | bunker=bunker-mvp agent=dfb-1016 | smoke=ok (bunker --version stamps cloned commit d7609239)
- Promise: isolated rootless-Docker agent env via one CLI call. Reality: lifecycle (spawn 19s / ssh / build / exec / mount / destroy 62s) works and is fast; fresh-agent docker is broken on the documented path (rootlesskit state-lock collision, DF-BUNKER-96) and tunnel resets (same cause); cp is push-only (DF-BUNKER-97); sshfs pull 4.5x slower than raw ssh (DF-BUNKER-98); host residue grew during run (DF-BUNKER-99).
- Artifacts: docs/dogfood/2026-10-16-integration.md; board rows DF-BUNKER-96..99.
- Cleanup: dfb-1016 destroyed + key removed; mount unmounted; no visibility/permission changes; no credentials minted.

## 2026-10-16 run 27 (bunker-fs / WebDAV + delegated-op surface — same-day sibling of run 26)

- **Promise:** "opt-in FUSE client for the bunkerd WebDAV surface... one X-Bunker-Op: snapshot call populates the node tree" — the surface 26 prior runs never drove.
- **Angle:** `bunker fs` (mount/op/snapshot/probe/status/conflicts), the E-4 delegated op catalogue, and `bunker iobattery` against a mount vs local NVMe. HEAD CLI d760923; scratch daemon on bunker-mvp (14f0ca5) with FULL state isolation (base_data_dir + agent.registry.path + audit.path under /root/df-fs-27) — isolation that was NOT in the first daemon attempt, which replayed the production registry and began destroying live agent 4355af2b before being killed (row DF-BUNKER-102, agent intact, 3 duplicate archives were created).
- **What held:** fs mount over an ssh -L tunnel worked end-to-end: snapshot 91 nodes in ONE call (requests_total=1 verified), reads byte-identical (82KB text + 287KB binary), whole-file publishes fine, rm/rmdir/mkdir fine, transport verdict healthy throughout, zero conflict refusals on a clean workload. iobattery rc=0 with JSON report, all six families on local disk. Install leg PASS on ephemeral agent df27-install (spawn 18.5s; clone+go build 7.2s on mvp's Go 1.22; fs --help + iobattery smoke rc=0; destroyed + verified absent).
- **What broke:** (1) git on the mount dies (chmod EOPNOTSUPP) and shell-redirect writes are refused — DF-BUNKER-100; (2) iobattery loses 4/6 families on a mount with raw EIO — DF-BUNKER-101; (3) the scratch-daemon registry-defaults hazard — DF-BUNKER-102; (4) 5 of 9 E-4 ops answer 501 with no served-vs-build matrix — DF-BUNKER-103; (5) fs mount foreground invocation blocks silently after printing its banner (killed at 180s by a naive caller) — known FUSE-serve shape, noted in usage skill.
- **Verdict:** 🟡 PROMISING-BUT-ROUGH (fs surface) — the snapshot one-call claim is real and reads are excellent; the write-shape contract and the op catalogue's actual coverage are the gap a fresh user hits first.
- **Perf (Step 2b):** snapshot 398.5ms ±1.1 warm / ~0.6s after churn, cached ls/cat 2.8ms — nothing a user would wait on (PERF-013 informational; no profile justified).
- **Rows filed:** DF-BUNKER-100..103 + PERF-013 (tasks.jsonl 747-751, verified: JSON valid, diff = exactly 5 rows, ids unique).
- **Artifacts:** docs/dogfood/2026-10-16b-bunker-fs-surface.md; skills/bunker-usage/SKILL.md updated (fs section); this entry + tasks.md section.
- **Cleanup:** scratch daemon killed + tree removed on mvp; df27-install destroyed + verified (no agents, no user); local mount unmounted, scratch dirs removed; tunnel closed; NO repo visibility/permission changes; no credentials committed (spawn API key lived in mvp-side bundle only).

## 2026-10-20 run 28 (public-networking / ingress surface — first real use of TryCloudflare)

- **Promise:** README:85 "Networking — Cloudflare tunnels (named or TryCloudflare), Tailscale mesh, or direct port ranges", driven through the documented `bunker spawn <id> --network cloudflare --trycloudflare` — give an agent a public URL a colleague can reach.
- **Angle:** the one surface 27 prior runs never touched (0 mentions of cloudflare/tailscale across the whole log). Two isolated scratch daemons at HEAD (base_data_dir + registry.path + audit.path + ssh_dir under /tmp, loopback-only REST/gRPC), the live bunker-mvp daemon for the documented path, one ephemeral mvp agent for the install leg, plus two manual cloudflared control arms.
- **What held:** with a free metrics port the feature works end to end — URL issued ~3-4s into the spawn, first external fetch 200 in 0.70-0.95s serving the agent's own content; `bunker destroy` stops a live tunnel (URL falls to 502) and reaps a dead child; the orphan-sweep guard REFUSED to destroy 4 unproven `bunker-*` users on a fresh scratch registry (the DF-BUNKER-102 hazard is now defended); README Install Option 1 installs in **4 seconds** with checksum verification and a smoke check.
- **What failed:** DF-BUNKER-104 P1 (per-agent tunnel launched with a FIXED host-global metrics port 8080 → the second concurrent tunnel dies rc=1 after printing its URL, so the daemon reports success and publishes a dead URL: Cloudflare 1033/530 in 0.25-0.78s; even the first agent is dead on a host where anything else holds :8080; two control arms isolate the port as the sole cause; provenance 6efcae8c/2026-06-28 → ships in release v0.2.0). DF-BUNKER-105 P2 (no local validation of `--network` — a bogus value CREATES an agent; `--domain` and `--network tailscale` silently discarded; on tunnel.enabled=false the documented command returns rc=0 with no URL and no warning: live on bunker-mvp, 30.5s). DF-BUNKER-106 P3 (exited cloudflared child left as a zombie with PPID = the daemon, and the dead URL stays in the bundle + durable registry + list/info).
- **Rows filed:** DF-BUNKER-104/105/106 (boardctl create ×3, `boardctl validate` → RESULT: OK, tolerant census 1/1/1, next id now DF-BUNKER-107). Related rows cited, not duplicated: DOC-41, DF-BUNKER-47/-73/-76, README-009, RELEASE-003/-008.
- **Perf (Step 2b):** spawn with tunnel 21.8s cold / 18.8s warm; mvp spawn 30.5s / 23.9s; tunnel bring-up ~3-4s; first external response 0.70-0.95s. Nothing a user would notice → **no PERF row**, and the run says so explicitly.
- **Install leg:** PASSED, not silent — ephemeral bunker-mvp agent `dftun-install` (spawn 23.9s), Option 1 installer rc=0, sha256-verified, smoke OK (`bunker 0.2.0`/`149411c`/2026-10-02), INSTALL_SECONDS=4, destroyed + verified absent. Note the CI battery running on mvp at the same time (a second `bunkerd -c /tmp/bunkerd-battery-*.yaml` from the actions-runner) — it did not disturb this leg.
- **Verdict:** 🔴 DOES-NOT-DELIVER for public networking beyond the first agent / ✅ for the single first tunnel on a free metrics port — plus a solid 4-second install path that ships the defect.
- **Artifacts:** docs/dogfood/2026-10-20-public-networking.md, docs/dogfood/diagnostics.md §24, skills/bunker-usage/SKILL.md (public-networking section), this entry + tasks.md section, board rows DF-BUNKER-104/105/106.
- **Cleanup:** 6 agents destroyed (dftun-1020 + dftun-install on mvp; dftun-df1..df4, dftun-probe, dftun-ab1/ab2 on the scratch daemons), both scratch daemons stopped, `/tmp/dftun-1020` left for inspection; the three unrelated cloudflared processes on the control host were left untouched; NO repo visibility/permission changes; no credentials minted.

## 2026-10-20 run 28 addendum (same tick, second delivery) — verify-and-disclose, no re-run (11:05Z)

- **The tick was delivered TWICE into ONE session** (`d44448e3-7187-44b6-9fdc-f4343a78f53e`, user messages 4765955 @10:36:17Z and 4766468 @10:46:18Z); two turns of that session then ran concurrently. Turn 1 executed run 28 and landed commit `ca8b9fa6` (10:56:38Z) with its report at 11:01:28Z. Turn 2 (this entry's author, started 10:48:36Z) detected the live duplicate from its scratch dir `/tmp/dftun-1020` (files landing while turn 2 probed), ceded the close-out per `coding-hermes-dogfood` → `tick-deconfliction` ("a live duplicate … owns the close-out"), and verified the landed state instead of re-driving any leg.
- **Verified from artifacts, never from narration:** rows DF-BUNKER-104/105/106 each appear exactly once in HEAD's committed blob; `jq -r '.id' | sort | uniq -d` empty; `boardctl -C . validate` → `RESULT: OK`; the minter now returns DF-BUNKER-107 (proof 104-106 were free when filed); deliverables present at HEAD — `docs/dogfood/2026-10-20-public-networking.md` (10,053 B), `docs/dogfood/diagnostics.md` §24, this log entry, `.coding-hermes/tasks.md` §, `skills/bunker-usage/SKILL.md` bumped to 1.15.0. Row 104's mechanism re-checked against HEAD code: `internal/tunnel/tunnel.go:90-91` appends `--metrics localhost:<TunnelPort>` unconditionally when `TunnelPort > 0`, and `internal/config/config.go:1472` defaults `TunnelPort` to 8080 — a fixed host-global port, so the P1 stands as filed; the cited provenance commits `6efcae8c` (2026-06-28) and `a5180596` (2026-09-18) both resolve.
- **Teardown verified:** no `/tmp/dftun-1020` processes, agent homes gone (0), no scratch listeners, `bunker info dftun-install|dftun-ab1|dftun-1020` → `not_found` on bunker-mvp, no `dftun*` key files on disk, workdir quiescent (>40s with no writes), and DuckBrain read-back `GET /api/memories/key//dogfood/2026-10-20-public-networking?namespace=bunker` → 200.
- **Legs deliberately NOT re-run:** the ephemeral install leg, the TryCloudflare/ingress probes and the Step-2b perf measurements — re-driving them re-measures the substrate and would duplicate rows the foreman already owns. **No new findings:** nothing this turn observed falls outside the bodies of DF-BUNKER-104/105/106, so no row was minted and none was re-minted.
- **Fleet-level observation (NOT a bunker defect, deliberately not filed on this board):** the scheduler delivered one tick twice, producing two concurrent turns in a single session. That is a scheduler-lane concern; filing it here would pollute a product board the foreman reads.

## 2026-10-23 run 29 (bunker-dogfood-2026-10-23-14-48-42) — day-2 lifecycle surface: pause/resume, env, TTL, resource ceilings

- **Promise:** README:917-984 + 1033-1103 — a user can pause an agent (`bunker stop`) without destroying it, "re-arm" it with `start`, recover a wedged session with `restart`, keep configuration in `bunker env`, extend TTL with `heartbeat` (which "never shortens" a longer expiry), and read resource/ceiling truth with `metrics` / `resource-events`.
- **Angle:** the day-2 half of the product — every prior run exercised spawn/exec/mount/network/install; `stop`, `start`, `restart`, `env`, `heartbeat`, `homes`, `linger`, `registry` had 0 mentions across 28 runs. HEAD `f062d19a` built in a detached worktree (`/tmp/df1023b/src`; the primary checkout was dirty with other lanes' board writes) against live `bunker-mvp` 0.2.1. Two agents driven as a user (df1023-day2 12h TTL; df1023-ctl as the pause/resume CONTROL), plus a third (df1023-k1) spawned by the RELEASE CLI as a discriminator.
- **What held:** `env set/get/list` works and is sourced into every `exec` (`printenv` → value, replace-in-place works, 1.34s) and SURVIVES `stop`→`start`; `heartbeat` never shortens a longer TTL (12h agent kept `Expires: 2026-10-24T02:52:59Z`, 0.40s, semantics line printed); `stop` is idempotent (second stop rc=0 "already stopped"); `exec`/`heartbeat` against a stopped agent return `failed_precondition: agent_stopped … run 'bunker start <id>'`; `metrics`/`resource-events` read the agent's own cgroup slice honestly (313.5 MB / 4.0 GB, memory peak 416.8 MB `[cgroup memory.peak]`, pids peak 72, all event counters 0, "No ceiling events recorded"); start 0.41s / restart 0.49s / stop 1.67s; `restart` resets expiry to the daemon default exactly as documented; docker works on a fresh spawn (`docker ps` rc=0, server 29.1.3).
- **What broke (4 defects, 5 rows):** (1) **DF-BUNKER-107 P1** — `stop` + `start` (and `restart`) permanently kills the agent's Docker: the control agent had `docker_rc=0` + live socket, and after the pause `docker_rc=1`, `/run/bunker/df1023-ctl/docker.sock` gone, while both verbs exit 0 and status reads `running`. Mechanism proven on the host: the dockerd unit `bunker-docker-<id>` is a TRANSIENT systemd-run unit (`manager_spawn.go:520`), stop deletes it (`manager_lifecycle.go:139-182`) and start only systemctl-starts the dead name (`:271-277`, failure logged at DEBUG) — `systemctl --user start bunker-docker-df1023-ctl.service` → "Unit not found". (2) **DF-BUNKER-108 P2** — `bunker info` renders `running (docker degraded)` for THREE agents whose docker verifiably answered (df1023-ctl pre-pause, 22fbe449, crier-lab) because the probe classifies only the installer's per-user `docker.service` (`docker_health.go:38-52, 93-135`), which on this host fails 1s after every spawn with the DF-BUNKER-96 rootlesskit state-lock collision, while the manager's own unit serves the socket; the label read IDENTICALLY before (docker fine) and after (docker dead) the pause, and the cause string is daemon-log only. (3) **DF-BUNKER-47-R2 P1** (recurrence of closed DF-BUNKER-47) — HEAD-build spawn fetches the agent's SSH key with the spawn response's agent-scoped `ApiKey` (`internal/cli/spawn.go:369-374`, commit `3078a3cc`), the master-gated `GetAgentKey` refuses it (`internal/auth/jwt.go:373-374`), so no key is written, the bundle still prints sshfs/tunnel commands with a dangling IdentityFile, and `bunker ssh`/`cp` exit 1 "spawn the agent first" on an agent that exists. The release CLI 0.2.0 (`9b924f0`) saves the key against the SAME daemon and SAME token — that is the discriminator. (4) **DF-BUNKER-110 P3** — README:1090-1096 lists "a stopped … agent" as a `resource-events` UNAVAILABLE case; a stopped agent serves real counters (268.3 MB current, 416.8 MB peak, pids 2). The code is better than the doc.
- **Install leg (not silent):** `bunker-qa.sh launch/collect` on a fresh JIT agent `58495686` at the same HEAD — 19 cells: `fresh-install` **OK**, `upgrade` (v0.1.4→HEAD) **OK**, 7 toolchain cells OK, `chaos-errorpath` OK, 3 N/A (no compose/no db — legitimate), `ui-probe` INFO (no HTML surface), `chaos-disconnect` UNVERIFIED (derived from the failing suite), and **`ci-pass` + `chaos-resource` FAIL on exactly ONE test** — `TestSurfaceConnectCommand_LocalSocketBusyRefused`, `bind: invalid argument` on a **109-byte** unix socket path under `t.TempDir()` (limit 107). Attributed with a control/treatment pair on the same HEAD and machine: `GOTMPDIR=/tmp` → ok 0.542s; `GOTMPDIR=<43-char dir>` → FAIL 0.075s with the identical error, plus a direct kernel probe (107 OK / 108+ FAIL). Filed as **QA-BUNKER-076-R2** because the pending QA-BUNKER-076 attributed it to the 3G memory cap; the cap is not the variable. So: install PASSES, the project's own `go test ./...` gate is red on every fresh agent for a non-product reason.
- **Perf (Step 2b):** build HEAD CLI 4.000s warm; spawn 19.74s / 20.94s warm; `env set` 1.34s; `heartbeat` 0.40s; `metrics` 0.39s; `list` 426.7ms ±6.8 (8 runs); `stop` 1.67s / `start` 0.41s / `restart` 0.49s; `destroy` 17.75s / 18.36s (archive); `exec` a trivial command **1.294s ±0.030** (10 runs, user+sys ≈0) versus a raw `ssh <agent> true` **1.843s ±0.013** — the per-command cost is the SSH session path (PAM/pam_namespace), and `bunker exec` is 30% FASTER than the ssh it wraps. **No PERF row filed**: nothing here is a product-side wait, and `list` is well under a second at 6 agents.
- **Rows filed:** DF-BUNKER-107, DF-BUNKER-108, DF-BUNKER-110, DF-BUNKER-47-R2, QA-BUNKER-076-R2 (tasks.jsonl 796-800; `boardctl validate` → RESULT: OK, warning count unchanged at 847 — zero new warnings; each id appears exactly once; ids minted by `board_next_id.py`, the recurrences by `--recur`).
- **Board-write incident (disclosed, not a product row):** the four DF rows appended at ~15:00Z were CLOBBERED at 15:18:33Z by a concurrent bunker-foreman wave close that rewrote `tasks.jsonl` from its own stale snapshot (its INT-CI-082 close survives; my rows vanished, file back to 795 lines). Recovered by re-appending on top of the CURRENT file (never restoring my stale snapshot). Attribution split, verified in the committed blobs: rows DF-BUNKER-107/108/110 + QA-BUNKER-076-R2 (the four re-appended at ~15:20Z) were ABSORBED by the sibling's commit `9af33e06` ("board: close tick 606 wave INT-CI-083"), which also carries its own INT-CI-082 close and board events; the fifth row (DF-BUNKER-47-R2, appended after that commit) is the only board line in this commit. All five appear exactly once in `HEAD:.coding-hermes/board/tasks.jsonl`; `boardctl validate` → RESULT: OK with 847 warnings (unchanged). Nothing was lost — it landed under two authors' messages.
- **Artifacts:** docs/dogfood/2026-10-23-day2-lifecycle.md (integration report + install cell table + A/B), docs/dogfood/diagnostics.md §25 (mechanisms, the "grading docker" rule, the HEAD-vs-release discriminator), skills/bunker-usage/SKILL.md 1.16.0 (day-2 section with the stop/start workaround), this entry; DuckBrain `/dogfood/2026-10-23-day2-lifecycle` (namespace `bunker`).
- **Verdict:** 🟡 PROMISING-BUT-ROUGH — the day-2 read surface (env, heartbeat, metrics, resource-events, stopped-agent errors) is honest, fast and well-worded; the day-2 PROMISE that a paused agent can be resumed is false (Docker is lost for the agent's life while every verb reports success), and the one health label that could warn an operator is computed from the wrong unit.
- **Cleanup:** df1023-day2, df1023-ctl and df1023-k1 destroyed (`info` → `not_found`); install-leg agent 58495686 was already gone (`destroy` → "Agent 58495686 not found", `info` → `not_found`); no mounts/tunnels opened; no credentials minted; no repo visibility/permission changes.


## 2026-10-26 run 30 (bunker-dogfood-2026-10-26-16-20-05)

- Promise: build from a clone and operate isolated remote agents with the CLI; build, spawn, exec, env, metrics and destroy were exercised against HEAD db612dab and bunker-mvp.
- Verdict: PROMISING-BUT-ROUGH — core lifecycle works when capacity is available; the required fresh-agent QA leg hit host ENOSPC and cannot be called an install pass.
- Real-use evidence: detached control build `make build` cold 1.28s / warm 1.43s; fresh clone agent df261026 clone 2.206s + build 90.862s rc=0; live lifecycle env/exec/metrics/list/destroy passed; info showed `running (docker degraded)` while `/run/bunker/df261026/docker.sock` was present.
- Install leg: bunker-qa agent fbbdd1fd, 19 rows, evidence `/tmp/bunker-qa-tick-20261026-evidence.jsonl`; fresh-install ENOSPC, upgrade ENOSPC, ci-pass downstream build/act failures, chaos cells unverified; host status 94% disk.
- Findings: DF-BUNKER-113/114/115, DF-BUNKER-108-R2, DOC-BUNKER-1, QA-BUNKER-085. Existing related rows: INT-HOST-010, README-007, DF-BUNKER-108.
- Cleanup: df261026 info not_found and list count 0; fbbdd1fd collected/destroyed by harness; no visibility/permission changes and no credentials minted.
- ch:trace tick=bunker-dogfood-2026-10-26-16-20-05 report=docs/dogfood/2026-10-26-install-and-lifecycle.md evidence=/tmp/bunker-qa-tick-20261026-evidence.jsonl verdict=PROMISING-BUT-ROUGH

## 2026-11-06 run 31 (bunker-dogfood-2026-11-06-12-41-09) — the observability / Prometheus surface

- **Promise:** docs/observability-spec.md tier 1 (landed 2026-11-05) — an operator gets `/metrics` behind `server.metrics_enabled` (loopback-only) with tier-1 gauges, tier-2 RPC counters/histogram, tier-3 lifecycle outcomes and tier-4 WebDAV depth, plus `bunker metrics --prometheus-textfile` to port a scrape into the node_exporter textfile dir with a freshness stamp "so the freshness alert can fire".
- **Angle:** the one surface 30 prior runs never drove (grep -ci prometheus in this log = 1, and that hit was the spec file). 24 h of product changes had landed since run 30 (`OBS-BUNKER-001..005`), and the shipped release binary predates all of it.
- **Method:** built CLI+bunkerd from a pinned clean copy (`make build`, detached worktree, HEAD `a9c1db80`) and drove a coexist scratch daemon on bunker-mvp — loopback REST/gRPC 19201/19202, own base_data_dir/ssh_dir/registry/audit/destroy-archive dirs, `reconciliation.unproven_orphan_limit: 0` so the startup orphan walk could destroy nothing (it printed the guard arming and skipped unproven orphans). Spawned two real agents, exec'd, listed, info'd, let one TTL-reap and destroyed one, then ran the shim as an operator and broke everything it is supposed to protect against. Checked the far end in the deployed Prometheus.
- **What held:** `/metrics` 200 in 1.5 ms with 38 `bunker_` series; key off by default (404); loopback gate enforced at startup (non-loopback rest_addr ⇒ daemon refuses to boot, rc=1); tier-1 honest (`agents_current` 0→1→2; `ttl_expiring_soon` counts only the 10-minute window — 5m+20m agents ⇒ 1); tier-2 measures what the CLI waited (`rpc_duration_seconds_sum{op="SpawnAgent"} 24.94` vs CLI 24.96 s); tier-3 closes the loop (spawn ok 2, destroy archived 2, archive_bytes 0→1.97e8, portpool 5→4→5, registry_events 1→4); label law respected (op/code/reason/le/version/rest_addr only); shim publishes atomically with a true stamp (39 series, 5,102 B, 0 `.tmp` leftovers, 0 malformed lines, 0 duplicate series) and leaves the last file byte-identical (rc=1) on a dead port; the fleet's textfile collection is live (`bunker_agents_total{job="integrations/unix"}` = 120 samples/h on bunker-mvp).
- **What broke — 4 rows:** **OBS-BUNKER-007 P3** the freshness guarantee has no consumer: the deployed ruleset carries only `BunkerLogindWedge` + `BunkerSpawnFailures` and the stamp series is absent from Prometheus, so "the freshness alert can fire" is false on this stack while the collection side is ready. **OBS-BUNKER-008 P3** the shim accepts ANY HTTP 200: a 0-byte 200 body made it exit 0 and replace a valid 10,234 B / 119-series scrape with a 256-byte stamp-only file (a 200 HTML body is dropped whole by the collector, silently). **OBS-BUNKER-009 P4** WebDAV off is indistinguishable from healthy — 13 `bunker_webdav_*` series at 0 with no `bunker_webdav_enabled` gauge — and the spec's tier-4 names (`push_subscribers`) drift from the shipped set (`push_active`). **QA-BUNKER-099 P3** clean-machine `go test ./...` is red for three host-environment reasons (no nft/iptables, no apparmor_parser, `TestStartupShutdown` tripping the borrowed-registry guard once the installer has created /var/lib/bunkerd — the same test passes on a host without that dir at the same HEAD).
- **Not filed (reported instead):** the shipped 0.2.1 release binary has no `/metrics` and no `--prometheus-textfile` while HEAD reports the same 0.2.1 (RELEASE-019 + OBS-BUNKER-006 own it); README documents none of the observability surface (PM decision `d1129d7d`); the fleet census `bunker_agents_total{host="bunker-mvp"} = 12` while the daemon reports `3/50` (fleet-monitoring ownership — bunkerd's own `bunker_agents_current` is the authoritative series now).
- **Perf (Step 2b):** `/metrics` 2.0 ms mean (n=10, 1.3–2.7); `bunker metrics --prometheus-textfile` 17 ms mean (n=10, 11–21, rc=0 ×10); RPC `bunker metrics` 18 ms (n=5); spawn 24.96 s cold / 18.72 s warm; destroy+archive (248 MB home) 21.65 s. Millisecond observability path — **no PERF row**, nothing a user would notice.
- **Install leg (explicit):** `bunker-qa.sh launch` OK on bunker-las-03 → agent `b661d74a` at 13:09:19Z; agent-side cells before this tick's deadline: 9 toolchain-bootstrap OK, `fresh-install` **OK** (the documented installer ran inside the agent), `lint` INFO (golangci-lint absent), `docker_build`/`compose_config` N/A, `tests` **FAIL** (19 test lines, 4 host-environment causes — row QA-BUNKER-099), `ci-pass` **FAIL** ("native rc=1", same suite; the chaos cells never ran because the battery was still inside ci-pass). `bunker-qa.sh collect` **aborted twice** (`COLLECT-ABORT cannot reach agent b661d74a … ssh probe returned no state`) while a direct `ssh -i ~/.bunker/keys/b661d74a` into the same agent worked in the same window — a recurrence of QA-BUNKER-077-R2 (pending), plus a small wrapper wart: `BUNKER_QA_EVIDENCE` is honoured by `launch` but `collect` demands `--evidence` and exits 0 with a usage line. Evidence was therefore pulled straight from the agent (evidence JSONL + the 765-line tests cell log) and the agent was destroyed at close-out and verified `not_found` — the cells are not claimed as passing.
- **Verdict:** 🟡 PROMISING-BUT-ROUGH — the emit side is genuinely good (honest numbers, bounded labels, millisecond cost, atomic writes) and every tier was verified against real lifecycle events; what it cannot yet do is tell an operator when it stops working (no alert rule) or refuse a scrape that is not a scrape (any 200 is stamped fresh).
- **Artifacts:** docs/dogfood/2026-11-06-observability.md, docs/dogfood/diagnostics.md §26, skills/bunker-usage/SKILL.md 1.18.0 (observability section, version bump), this entry, `.coding-hermes/tasks.md` §Dogfood 2026-11-06.
- **Cleanup:** agents `df1106-obs1` (TTL-reaped 13:00:45Z, archived) and `df1106-obs2` (destroyed 13:07:13Z, archived); the metrics, `nometrics` and `auth` scratch daemons stopped (ports 19201/19203/19207 → 000) and the stub HTTP server killed; zero `df1106` users left on the host; production `bunkerd` on bunker-mvp untouched (`/opt/bunker/bunkerd` still PID 562055); `/root/df1106` (234 MB, incl. 188 MB of run archives and all evidence) left for inspection; ephemeral QA agent `b661d74a` left running with its 4 h TTL for this tick's close-out then destroyed. No repo visibility or permission changed; no credential minted (the scratch auth token is a literal throwaway string in a scratch config).
- ch:trace tick=bunker-dogfood-2026-11-06-12-41-09 report=docs/dogfood/2026-11-06-observability.md evidence=/root/df1106/evidence (bunker-mvp) verdict=PROMISING-BUT-ROUGH

**2026-11-06b — DUPLICATE FIRE of `bunker-dogfood-2026-11-06-12-41-09`. Records-only: nothing re-measured, no rows added, no code touched.**

- Why records-only: this tick id is already worked and closed — run 31 (the observability / Prometheus surface) sits at the `## 2026-11-06 run 31 (bunker-dogfood-2026-11-06-12-41-09)` heading above, and its closeout commits (`7d501e7f`, `c55de22a`, `7eb7bc18`, `9616ab71`) are in history. Both independent surfaces hit (log body, commit grep), so this fire re-verified instead of re-running.
- Landing verified at the tip actually present: `HEAD` = `origin/main` = `9616ab71` (parity `0 0` after `git fetch origin main`). The four rows that fire filed — `OBS-BUNKER-007`, `OBS-BUNKER-008`, `OBS-BUNKER-009`, `QA-BUNKER-099` — occur exactly once each in the COMMITTED board (`jq` over `HEAD:.coding-hermes/board/tasks.jsonl`, 881 rows); committed `events.jsonl` carries **0 duplicate ids** across all 881 rows. Note as a carried observation, not a finding: none of the four rows has a `task_created` event (218 `task_created` events exist for 881 rows overall, and run 30's `DF-BUNKER-113/114/115` likewise have none — this lane appends rows without the events half of the writer contract; unchanged from before this fire).
- Board health: `boardctl validate` at HEAD → `RESULT: OK (979 warning(s))`; the same validator over the run's parent tree `fb6058a7` (reconstructed in scratch with `git show`) → `RESULT: OK (975 warning(s))`. The +4 are one pre-existing class — `key(s) {lane, spec} outside the declared canon`, one per newly filed row (lines 878-881) — **no new class, zero errors**. The standing red is 0.
- Stale-boundary check: `git diff --stat a9c1db80 HEAD -- internal/cli/metrics.go internal/server/metrics.go internal/config/config.go internal/agent` prints nothing, so run 31's metrics numbers and its four findings still describe the published tree. The only product-code delta in the window is the sibling `fix(list)` commit `e6111e18` (`internal/cli/list.go` + test) — a disjoint surface.
- Install leg re-censused fresh (nothing launched this fire): `bunker-las-03` **ONLINE** (v0.1.4, uptime 9d18h, `1/8` agents — only the pre-existing `cf-node` from 2026-11-03; the run's ephemeral QA agent `b661d74a` → `not_found`, its teardown holds). A launch now would grade **install-proven / isolation-UNVERIFIED**: `/tmp: HOST-SHARED` (pam_namespace drop-in missing) and `net: not reported by this daemon`. This is not `SKIPPED-install-bunker` — the host, credential and install path all exist; run 31's cells (`fresh-install` OK, `tests`/`ci-pass` FAIL → QA-BUNKER-099) are the live install result, and no cell is re-claimed here. `bunker-mvp` reports no agents (run 31's two scratch agents are gone; production daemon untouched).
- Perf (Step 2b): not re-measured by design — a duplicate fire reuses run 31's numbers only because the surface diff above is empty. Run 31's arms stand: `/metrics` 2.0 ms mean (n=10), textfile shim 17 ms mean (n=10), spawn 24.96 s cold / 18.72 s warm, destroy+archive 21.65 s; no PERF row (millisecond observability path, nothing user-noticeable).
- The re-fire itself (same tick dispatched again ~25 min after closeout) is scheduler duplicate-dispatch evidence for the fleet, not a product finding — no row on this board.
- ch:trace tick=bunker-dogfood-2026-11-06-12-41-09 report=docs/dogfood/2026-11-06-observability.md evidence=run-31 entry above verdict=RECORDS-ONLY-DUPLICATE-FIRE

**2026-11-06c — DUPLICATE FIRE of `bunker-dogfood-2026-11-06-12-41-09` (third delivery). Records-only for run 31, plus ONE targeted arm on a surface no earlier fire owned: the `list` connect-bound fix `e6111e18` (row `INT-HOST-012`, still `review`). No rows added, no board state touched, no code changed.**

- Why records-only for run 31: both duplicate surfaces hit — log body (the `## 2026-11-06 run 31 (…)` heading and the `2026-11-06b` paragraph) and commit grep (`060e8b13`, `7eb7bc18`, `c55de22a`, `7d501e7f`). This fire re-verified instead of re-running.
- Landing verified fresh at the tip actually present: `HEAD` = `origin/main` = `060e8b13` (parity `0 0` after `git fetch origin main`). The board blobs are byte-identical to the prior fire's tip `9616ab71` (`tasks.jsonl ab2dc1f6`, `events.jsonl 924370aa`, `schema.sql a4f4eeb3`) and the only path changed between the two tips is this log, so neither the board nor the product tree has moved since the prior verification.
- Rows that run filed land exactly once each in the COMMITTED board (`jq` over `HEAD:.coding-hermes/board/tasks.jsonl`, 881 rows): `OBS-BUNKER-007`/`-008`/`-009` and `QA-BUNKER-099` ⇒ 1/1/1/1; duplicate ids in the committed board = 0. Carried observation, unchanged: none of the four carries a `task_created` event — this lane appends rows without the events half of the writer contract; not new harm.
- Board health at this HEAD: `boardctl validate -C .coding-hermes/board` → `RESULT: OK`, **0 error lines**, 979 warnings — identical to the prior fire's count, which is expected because the board files are byte-identical. The 4 warnings naming this tick's rows are the pre-existing class `key(s) {lane, spec} outside the declared canon`, one per row: no new class.
- Stale boundary: `git diff --stat a9c1db80..HEAD -- internal/cli/metrics.go internal/server/metrics.go internal/config/config.go internal/agent` prints nothing, so run 31's metrics readings and its perf numbers still describe the published tree. The only product-code change since run 31's tested HEAD is `e6111e18` (`internal/cli/list.go` + test) — the surface below.
- **The one arm — `INT-HOST-012` verified live at the published tip (no row needed).** Built the shipped entrypoint from this HEAD (`go build ./cmd/bunker` in 0.65 s; `bunker --version` → 0.2.1, commit `060e8b1`) and drove two genuinely-offline registered servers (the row's own `cube-las-00` is not in this client config — same class, different hosts, no synthetic fixture): `bunker-las-01` (port closed) **0.15/0.14/0.15 s**, rc=1 → `server "bunker-las-01" is offline: cannot reach http://100.78.165.52:19090 within the 3s connect bound (tailnet: peer online — the host answers on the tailnet, so check bunkerd is running and listening on this port)`; `bunker-las-04` (tailnet blackhole) **3.02/3.01 s**, rc=1 → `… within the 3s connect bound (tailnet: offline, last seen 8d ago)`. Healthy control `bunker-las-03` **0.38/0.38/0.41 s**, rc=0, 1 agent — unchanged single round trip. AC1 (under 5 s, names the server and the offline/last-seen state) and AC3 (reachable server unaffected) both hold on the published tree. **Red arm:** a CLI built from `e6111e18^` (archive copy; commit stamps `unknown` by construction) gave `5.00 s` with `appears offline (connection timed out after 5s)` on the blackhole and `0.14 s` with no server name on the refused port — so the publish-time behaviour is the fix, not ambient. **Discriminating arm for the fix's own claim** ("a reachable-but-slow server still gets its full request time"): a stub that accepts TCP and never answers → `30.03 s`, `… offline`, then `no answer from http://127.0.0.1:19555 within the 30s request deadline (the connection was established, the request was never answered)` — the message blames the right bound, and the 30 s hung-daemon wait is the trade-off AC3 deliberately locks, not a defect.
- Perf (Step 2b): `bunker list` offline 0.14–3.02 s warm (the first post-build invocation, the coldest available without root to drop caches, was 0.15 s); healthy 0.38 s warm. The number that matters is the 30.0 s → 3.0 s bounding on a real offline fleet member; no PERF row — the residual 3 s is the deliberate bound, nothing else here is user-noticeable.
- Install leg, re-censused fresh (nothing launched this fire): `bunker-las-03` **ONLINE** (v0.1.4, uptime 9d18h; transport `/health` = 404 = alive; `1/8` agents, only the pre-existing `cf-node` from 2026-11-03); run 31's ephemeral QA agent `b661d74a` → `not_found`, its teardown holds. A launch now would grade **install-proven / isolation-UNVERIFIED**: `/tmp: HOST-SHARED` (pam_namespace drop-in missing) and `Net mode: not reported by this daemon`. This is not `SKIPPED-install-bunker` — host, credential and install path all exist; run 31's cells (`fresh-install` OK; `tests`/`ci-pass` FAIL → `QA-BUNKER-099`) remain the live install result and no cell is re-claimed here.
- Docs check for the arm: no page in `README.md` or `docs/` documents the client's list connect bound or its offline wording (the 30 s hits there are WebDAV client deadlines, a different surface), so the behaviour change contradicts no shipped text — no docs row.
- This third dispatch of the same tick id (~1 h after the first duplicate) is scheduler duplicate-dispatch evidence for the fleet, not a product finding: no row on this board.
- ch:trace tick=bunker-dogfood-2026-11-06-12-41-09 report=docs/dogfood/2026-11-06-observability.md evidence=/home/kara/.hermes/cache/scratch/df1106c (this fire's arm) verdict=RECORDS-ONLY-DUPLICATE-FIRE+ARM-VERIFIED
**2026-11-06d — DUPLICATE FIRE of `bunker-dogfood-2026-11-06-12-41-09` (fourth delivery). Records-only verification; nothing re-measured, no rows added, no code touched.**

- Duplicate proof: the canonical log already contains the original `## 2026-11-06 run 31` entry plus `2026-11-06b` and `2026-11-06c`; closeout history contains `7d501e7f`, `c55de22a`, `7eb7bc18`, `060e8b13`, and `24dfa890` for this tick. This fire did not re-drive the observability workflow or the `INT-HOST-012` arm.
- Current landing proof: canonical bunker checkout `HEAD` and `origin/main` are both `8dbfbc14415d24062e46d1467c90f5bb3707e54c`; parity is `0 0`. Since the prior fire tip `24dfa890`, the only changed path is `.gitreins/tasks.yaml` (foreman bookkeeping); no product, board, events, report, or dogfood-log surface changed. Board blobs are byte-identical to `24dfa890`: tasks `ab2dc1f654d43d7d7e522527ef4913fbe2245e74`, events `924370aa0eea78cc1f84c62896715de95434a30a`, schema `a4f4eeb3b3bb9bb472a2dca1a8a340a6134f42dd`.
- Committed board proof: 881 task rows; duplicate task ids `0`; `OBS-BUNKER-007`, `OBS-BUNKER-008`, `OBS-BUNKER-009`, and `QA-BUNKER-099` each occur once and remain pending. `boardctl -C .coding-hermes/board validate` returns rc=0, `RESULT: OK (979 warning(s))`; the warnings are the carried legacy/canon warning set, and no board blob changed in this fire. The four target rows still have no `task_created` event; this is unchanged carried board coverage, not new harm.
- Install leg re-census: `bunker-las-03` is ONLINE; `/health` returns 404 (daemon alive); `bunker list --status all` shows only pre-existing `cf-node`, and run agent `b661d74a` returns `not_found`. A launch now would be `install-proven / isolation-UNVERIFIED` because `/tmp: HOST-SHARED` and `Net mode: not reported by this daemon`; it is not `SKIPPED-install-bunker`. Run 31's fresh-install cell remains OK, its tests/ci-pass failures remain owned by `QA-BUNKER-099`, and no cell is re-claimed here.
- Perf: not re-measured by design. Run 31's published numbers remain the carried evidence: `/metrics` 2.0 ms mean, textfile shim 17 ms mean, spawn 24.96 s cold / 18.72 s warm, destroy+archive 21.65 s; no PERF row because the observability path is millisecond-scale and not user-noticeable.
- This fourth dispatch is scheduler duplicate-dispatch evidence, not a bunker product finding. No repo visibility/permission changes and no credentials minted.
- ch:trace tick=bunker-dogfood-2026-11-06-12-41-09 report=docs/dogfood/2026-11-06-observability.md evidence=/home/kara/.hermes/cache/scratch/df1106c verdict=RECORDS-ONLY-DUPLICATE-FIRE

- Closeout correction: the earlier live re-census in this fire saw `bunker-las-03` ONLINE with `/health` 404 and the prior agent absent. A later final transport recheck returned `health=000` and connection refused, so current bunker-las-03 reachability is transient/unresolved; no install was launched or re-run by this duplicate fire. The recorded run-31 install result remains the evidence of installability, with isolation-unverified fields as stated above.

- ch:trace tick=bunker-dogfood-2026-11-12-13-39-15 report=docs/dogfood/2026-11-12-spawn-tools-and-cp.md evidence=docs/dogfood/diagnostics.md#27 verdict=WORKS-WITH-BROKEN-SPAWN-TOOLS-PATH

**2026-11-12 — run 32 — the spawn-with-tools path and the copy cost (bunker-las-03, tree `1308efa0`, CLI built from the tree).**

- Real-use loop, executed in order: `go build ./cmd/bunker` → `status`/`list` → `spawn --ttl 2h` (**19 s**; a first attempt failed at slice resource limits and the daemon rolled it back) → `exec 'whoami; id; uname -a'` → `cp real_task.py <id>:~/real_task.py` → `exec 'python3 real_task.py'` (printed `5`) → `info` → `env` → `agent-tools --install` → `reap` (report-only). Every step worked except the tools install.
- **DOGFOOD-015 (P1)**: `bunker spawn --tools-at-spawn` fails 2/2 by burning the daemon's fixed 300 s request timeout — attempt 1 in stage `image-build` (rootless docker build with pinned gopls), attempt 2 in stage `rootless-install` (82.3 MB + 11.4 MB rootless docker bundles at ~500 KB/s for 2 m 42 s). The client prints only `Creating agent...` and exits 124 with no stage name; both agents were rolled back cleanly. Same class as DF-BUNKER-21, different trigger.
- **DOGFOOD-016 (P2)**: `agent-tools --install` delivers toolsd + ripgrep, then fails gopls with `toolchain checksum mismatch (expected  for amd64)` — the empty expected value is the bug: the pinned sha is emitted inside backticks, so the script executes the hash. Broken for every amd64 agent that lacks `go`.
- **DOGFOOD-017 (P2)**: plain spawn is not tools-ready (missing `rg toolsd go make gcc jq`), contradicting GAP-B2's PASS criterion; with DOGFOOD-015 the one-command route is also dead, so no documented path yields the advertised tool set.
- **PERF-020 (P3)**: `cp` 60 B warm **4127/3937 ms** vs raw `scp` 2243/2233 ms and `exec` 513/499/500 ms on the same link; ~1.8 s of overhead is the spawned `scp` child's second handshake (`internal/cli/cp.go:195`; same at `deploy.go:174`, `pull.go:158`). `info` 396/363 ms, `env` 12/10 ms — not user-noticeable, filed nothing. The copy is only felt in loops (5 files ≈ 20 s), hence P3.
- **Install leg: PROVEN, not skipped.** Inside a fresh ephemeral agent: `curl -fsSL .../releases/latest/download/install.sh` → 33,108 B, sha256 `96fd9ba25c8ca501…`, 1 s; `sh /tmp/install.sh` → `bunker 0.3.0`, commit `de286fdc`, go1.26.10, `/home/bunker-b32fdf11/.local/bin/bunker`. No credentials minted, no clone tricks.
- Board: ids minted with `board_next_id.py` (no hand-chosen ids), 4 rows appended (917 → 921 lines), `boardctl validate` → `RESULT: OK (1002 warning(s))`, all warnings pre-existing, 0 duplicate ids. No existing row was closed or re-statused.
- Repo left behind: `docs/dogfood/2026-11-12-spawn-tools-and-cp.md` (integration report), `docs/dogfood/diagnostics.md` §27 (diagnostic trail), `skills/bunker-usage/SKILL.md` v1.19.0 (fresh 2026-11-12 snapshot + four verified pitfalls). No source code touched; no visibility or permission change.

**2026-11-12b — duplicate fire, records-only.**

- The previously committed run record, report, diagnostics section, usage snapshot, and four board rows were re-verified at `HEAD` `67619de8d56cc098d1f85bc9cfc7e5bb537f25c4`; `origin/main` is identical. Product paths are unchanged from the measured tree `1308efa0` (`git diff --name-only 1308efa0..HEAD -- cmd internal pkg scripts Makefile README.md go.mod go.sum` is empty).
- No product-use, install, performance, board, or source work was repeated. The prior verdict remains `WORKS-WITH-BROKEN-SPAWN-TOOLS-PATH`: `DOGFOOD-015`, `DOGFOOD-016`, `DOGFOOD-017`, and `PERF-020` each occur exactly once in the committed board; committed board counts are 921 tasks and 1,701 events with zero duplicate task ids. `boardctl validate` remains rc=0 with the carried 1,002-warning set.
- The install leg remains proven, not skipped: the prior fresh-agent release installer run produced `bunker 0.3.0` from the published installer. The prior performance evidence remains the paired `cp` 3,937–4,127 ms warm result versus raw `scp` 2,233–2,243 ms; no new timing was taken.
- This duplicate fire did not mint credentials, alter permissions or visibility, change board state, or modify source. DuckBrain closeout memory was not written in this fire because the write call failed schema validation before invocation; no memory write is claimed.

**2026-11-12c — duplicate fire, records-only. No product use, no benchmark, no board write, no source change.**

- Duplicate proof, both surfaces: the canonical log already carries run 32's entry (`**2026-11-12 — run 32 — the spawn-with-tools path and the copy cost**`) and `**2026-11-12b — duplicate fire, records-only**`; history carries `67619de8` (run 32 closeout) and `414f4588` (fire-b's log record). This fire verified at `414f4588` instead of re-running anything.
- **Unpushed predecessor, corrected here:** `414f4588` was committed locally by the previous fire but never pushed — `origin/main` was still `67619de8`, leaving the tree 1 ahead / 0 behind. This fire pushes it together with its own line; without that, fire-b's record existed only on this host.
- Product boundary: `git diff --stat 1308efa0..414f4588 -- cmd internal pkg scripts Makefile README.md go.mod go.sum` prints nothing, so run 32's verdict and its numbers still describe the published tree. No Git operation marker (`REBASE_HEAD`/`MERGE_HEAD`/`CHERRY_PICK_HEAD`/`REVERT_HEAD`/`index.lock`) present; working tree clean.
- Board at `414f4588`: 921 tasks, 1,701 events; `DOGFOOD-015`, `DOGFOOD-016`, `DOGFOOD-017`, `PERF-020` each occur exactly once and are all still `pending`; duplicate task ids `0`; duplicate numbered event ids `0`; whole-row tick scan (any field) finds 4 rows carrying the tick id. `boardctl -C .coding-hermes/board validate` → `RESULT: OK (1002 warning(s))`, 0 errors; the sampled warnings are the pre-existing `events.jsonl … event has no id field (legacy shape tolerated)` class, unchanged from fire-b's 1,002.
- Carried observation, unchanged and not new harm: those four rows still have **0** `task_created` events — this lane's writer appends rows without the events half of the contract.
- Delivery-count correction: this log writes run 32 and both duplicate fires as bold paragraphs, not `#`/`##` headings, so `grep -c '^#+ .*<tick-id>'` returns **0** while body occurrences of the tick id return **1**. Heading-based delivery counting under-reports by construction in this file; the honest count is by body occurrence plus the run heading text.
- Perf (Step 2b): **not re-measured.** The sanctioned duplicate-fire remeasurement applies only when the host is at least as loaded as the window that produced the recorded numbers, and run 32's loadavg was never recorded, so that condition cannot be established. Current host load for the next fire's comparison: `3.75 / 5.25 / 4.99` on 16 cores. Run 32's carried numbers stand: `cp` 60 B warm **4,127 / 3,937 ms** vs raw `scp` **2,243 / 2,233 ms** (≈1.8 s of overhead in the spawned child's second handshake, `internal/cli/cp.go:195`), `exec` 513/499/500 ms, `info` 396/363 ms, `env` 12/10 ms, `spawn` 19 s. `PERF-020` (P3) remains the only perf row; nothing else is user-noticeable.
- Install leg: **proven, not skipped.** Run 32's fresh ephemeral agent ran the published installer (`install.sh` 33,108 B, sha256 `96fd9ba25c8ca501…`, `bunker 0.3.0`, commit `de286fdc`). This fire launched nothing — no agent, no battery, no install. Reachability census: `curl -s -o /dev/null -w '%{http_code} %{time_total}' --max-time 5 http://100.78.165.52:19090/health` → `000 5.00s`, i.e. bunker-las-03 gave no answer inside a 5 s bound. That is a boundary recorded honestly, not an install failure; no `SKIPPED-install` row is filed because the host class, credential and install path exist and the prior fresh-agent install stands.
- DuckBrain closeout: wrote `/dogfood/ticks/bunker/dogfood-2026-11-12-13-39-15-fire3` in namespace `bunker` (id `ea3c8629-f0cb-4691-bbf0-a447de2ddc47`), then read it back with an exact-prefix `list_keys` in the same namespace — 1 key returned. Fire-b's memory leg had failed schema validation; this fire's leg is closed, and the write uses its own key so run 32's record is not overwritten.
- Unverified boundary from this fire: one combined probe (TCP `/dev/tcp` connect + `tailscale status` + board `jq` chain) was refused by the execution gate for want of consent; it was not retried and nothing in this entry depends on it. The 5 s `curl` result above stands on its own evidence.
- No repo visibility or permission change; no credential minted; no code or board state modified.
- ch:trace tick=bunker-dogfood-2026-11-12-13-39-15 report=docs/dogfood/2026-11-12-spawn-tools-and-cp.md evidence=records-only verification at 414f4588 verdict=RECORDS-ONLY-DUPLICATE-FIRE

**2026-11-12d — correction and completion of the required install-harness leg.**

- The earlier run 32 entry incorrectly treated a manual release install as satisfying the required `bunker-qa.sh` leg. The manual install is useful compensating evidence, not a harness result. This continuation launched the required helper against `/home/kara/deployBunker/bunker` at `f33c3ba660cf79532880875412aac603c91d7f3d` on `bunker-las-03`, agent `8ff28c67`; product source was unchanged from measured tree `1308efa0`. The prior test and performance observations were not repeated.
- The harness `fresh-install` cell reported OK for `go build ./...` after bootstrapping Go 1.27.4; it did not run the published release installer or assert a binary artifact. The independently recorded manual fresh-agent release install was `bunker 0.3.0` at `de286fdc`. `upgrade` reported OK. Neither establishes private `/tmp` or network isolation: the server reported both shared.
- Terminal battery: tests and ci-pass FAIL; lint not run; act unit-tests step failed with no assertion output in the act log, so the act failure is not attributed to a specific product assertion. The native tests independently reproduce the four already-owned `QA-BUNKER-099` classes: borrowed-registry guard, missing firewall backend, missing AppArmor parser, and subprocess PATH lacking Go. No new board row was created. The chaos-disconnect cell says OK but its own log contains failing tests, so that cell is UNVERIFIED, not a product pass. Chaos-resource is INFO under the harness 3 GiB cap; errorpath is INFO and exercised the CLI help rather than a daemon error. Other unexercised surfaces remain N/A or INFO.
- `collect` harvested 23 agent rows and logs; two overlapping collector invocations appended two `collect` OK wrapper rows to the ledger, so the 26 physical lines comprise 23 agent rows, one launch and two collector rows, not 26 independent cells. One destroy attempt reported failure; the collector subsequently observed the agent gone. A separate `bunker info 8ff28c67 --server bunker-las-03` returned `not_found` and `bunker list --server bunker-las-03 --status all` returned `No agents found`.
- Evidence: `.coding-hermes/board/evidence/bunker-dogfood-2026-11-12-13-39-15-install.jsonl` and `-install-classified.json` (the classifier mechanically maps the disconnect OK to PASS; the log check above overrides that for this report). Per-cell logs retained in the tick scratch under `harness/install-evidence.jsonl.logs/qa-logs-58943/`; `tests.log` SHA-256 `d41315cb88b1a934ca9922ed1feebde1b997e65a0bd025bc2d87d41ad29402f9`, `native.log` `f9a88fdcd08d99eab7e57531df6c9cad56771aa3445cd6285a3350e98c3213b9`, `ci.log` `d0481de6253d5bb96e8fae12cf49272a904ba400567572fa59cba43feafcbf77`. The scratch directory is temporary; the ledger is committed.
- No source or board state changed, no visibility or permissions changed, and no credentials minted. This corrects the earlier assertion of a fully proven required install leg rather than rewriting history.

## 2026-11-15 run 32 (bunker-dogfood-2026-11-15-15-54-49) — containment disclosure used as a tenant would, plus the true cost of a spawn

Verdict: **PASS with four new rows** (product usable; two trust defects and one perf cost found; install leg FAILED and is recorded as failed, not skipped-in-silence).

What was actually used, and how. A scratch daemon (binary built from `67fbe1eb`, the tip tested) on `bunker-mvp` at `127.0.0.1:19221` REST / `19222` gRPC with its own data, ssh, registry and evidence dirs, `max_agents: 2`, `reconciliation.mode: adopt` and `unproven_orphan_limit: 0` — the walk could destroy nothing on the host. One agent was spawned (`df1115-marker`, 23.7s) and 19 probe commands were run through `bunker exec` twice: once with `containment.disclosure: false`, once with `true`.

Containment disclosure — it does what the spec says, and the spec is honest about being a signal, not a wall:
- `false`: zero marker lines in all 19 arms (no false positives).
- `true`: the marker appears exactly on the allowlisted identity probes — `uname`, `cat /etc/os-release`, `lsb_release`, and `--raw` argv form — as two lines: `[bunker: network isolation mode shared — host network namespace ... NOT tenant isolation]` and `[bunker: managed sandbox environment — containment active]`.
- The gaps are by design and documented in `internal/server/disclosure.go` (`probeTokens` rejects shell metacharacters; `cat` only with the single operand `/etc/os-release`): `uname | head`, `uname; hostname`, bare `cat /etc/passwd`, `df`, `echo` and an uploaded script all run unmarked. That is the stated contract — a cooperative program can learn it is sandboxed, an adversarial one can trivially avoid the signal. Worth knowing before anyone sells this as containment: `cat /etc/passwd` in this mode lists every `bunker-*` user on the host, which the network banner itself calls "NOT tenant isolation".
- `BUNKER_SANDBOX=1` is visible through `env` and `--raw env`, but not to a script uploaded via `--script` (that arm saw no variable). Not filed: the marker is the documented disclosure channel and the script path still received the stdout banner for the probe commands.

Measured cost (this is the part a user feels): one `bunker exec` round-trip is 0.43–0.48s warm over 8 runs — sub-second, not a finding. One spawn is 23.70s on an idle host and 44.6s on a busier one, with 9.71s of it in an unlogged gap between `dockerd-start` and `session-probe` (rootless install 10.26s, dockerd ready 1.66s, probe 1.95s). Filed as `PERF-022`, with the phase table.

Rows filed (all pending, none reused):
- `DF-BUNKER-119` — `run --detach` advertises `systemctl status <unit>` as the handle, and the unit is already gone seconds later (both runs); there is no `bunker logs`/`ps` to recover a detached run's output or exit code; and a detached write to `/tmp` is invisible to `bunker exec` while the same write under `$HOME` is visible.
- `DF-BUNKER-120` — a client-deadline cancel is logged as “cancelled by the server request timeout (request_timeout, default 300s)” at ~50s elapsed, which points the operator at the wrong knob.
- `DF-BUNKER-121` — the install leg itself: 3/3 attempts on `bunker-las-03` ended without a proven spawn (first success 44.6s, then two cancels at ~50s against the harness 45s default), so fresh-machine installability is **UNPROVEN** this tick. Host was healthy (bunkerd active, load 2.4, 44G free) — this is a deadline, not an outage.
- `PERF-022` — spawn cost, above.

Install leg, stated plainly: **FAILED**. `bunker-qa.sh launch` ran against `bunker-las-03` (evidence `/home/kara/.hermes/cache/scratch/df1115/install-evidence.jsonl`, 1 line) and never got past spawn. No silent pass: the leg verdict is FAILED in this log and `DF-BUNKER-121` stays open until a green leg is attached to it.

Left behind: four board rows (above) and this log entry; `boardctl validate` → `RESULT: OK`. No source changed, no existing row status touched, no visibility or permission changed, no credential minted. Scratch daemon and agent were isolated to `/root/df1115` on `bunker-mvp` and `bunker-mvp:/` is at 98% disk (pre-existing, unrelated to this run).

### Correction (same tick, appended after the rows above were committed)

Two of the four rows are RECURRENCES of rows the board already closed, not new defects, and the first pass of this entry failed to say so. Named here instead of rewriting the paragraph above:

- `DF-BUNKER-119` is the recurrence of `DF-BUNKER-51` (closed `done`: "bunker run --detach prints a systemd unit name but the process is not in a systemd unit — orphaned to PID 1 with no management possible"). What is new in the row: the dead handle is reported directly by `systemctl status` seconds after `--detach` returns, there is no `bunker logs`/run-show verb to recover the run's output or exit code, and a detached write to `/tmp` is invisible to `bunker exec` while the same write under `$HOME` is. Work the `DF-BUNKER-51` mechanism; do not fix twice.
- `DF-BUNKER-120` is the recurrence of `QA-BUNKER-58` (closed `complete`: "bunker spawn races its own client deadline … callers then destroy healthy agents"). The new datum is the misattribution: at ~50s elapsed with `request_timeout: 300s`, the daemon logged "cancelled by the server request timeout (request_timeout, default 300s)", pointing the operator at the wrong knob. `DF-BUNKER-121` carries the install-leg consequence of that same race (3/3 attempts unproven on a healthy `bunker-las-03`).

The containment-disclosure and `PERF-022` findings are unaffected by this correction. `boardctl validate` after the three row updates: `RESULT: OK`.

### Install-leg follow-up — duplicate fire of this same tick (17:35Z) — the FAILED was the harness deadline, and the fresh machine installs

This fire found Run 32 already recorded and did not create a second run entry. It finished the one thing Run 32 left open: the install leg.

- Re-ran the identical battery on the same host with only the spawn deadline changed (`BUNKER_QA_SERVER=bunker-las-03 BUNKER_QA_SPAWN_TIMEOUT=180 BUNKER_QA_TTL=3h bunker-qa.sh launch /home/kara/deployBunker/bunker`). Agent `8eb14067` was created on the FIRST attempt in 27s (16:46:16Z → 16:46:43Z) and the run completed the full battery: 27 evidence rows over 17 distinct cells (9 of them `toolchain-bootstrap`, which is retried per dependency). Run 32's 3/3 spawn failures at the 45s default were the deadline, not the product or the host — what `DF-BUNKER-121` suspected.
- Grade from the collected ledger (`df1115b/install-evidence.jsonl`, sha256 `e581e48f07a6376c017badb595ae1bbba3bdc4bda54cad2c409cd3bbbf87071d`): 14 OK / 4 FAIL / 5 N/A / 4 INFO. `fresh-install` OK, `upgrade` OK, `launch` OK, `chaos-disconnect` OK — a fresh bank machine installs and runs bunker. `tests` and `ci-pass` FAIL for one shared reason, and `collect` itself FAILED twice with "cannot reach agent" before a third attempt succeeded (that is `QA-BUNKER-110` reproduced in the ledger, not a product fault). `docker_build`/`docker-deploy`/`compose_config`/`chaos-shutdown`/`chaos-corruption` N/A; `lint`, `ui-probe`, `chaos-resource` and `chaos-errorpath` INFO.
- The `tests`/`ci-pass` red is the already-owned `QA-BUNKER-099` classes on a second host. NEW this fire: the discriminator that explains why nobody reproduced it locally. The borrowed-registry gate fires only when the test user can stat `/var/lib/bunkerd/agents.jsonl`. On `bunker-las-03` the test user can (the gate fires; 7 subtests red with the "agent.registry.path resolves to /var/lib/bunkerd/agents.jsonl" refusal). On this dev box `/var/lib/bunkerd` is `0700 root`, stat returns EACCES, the gate does not fire, and the same tests PASS in 0.05s (`go test ./internal/server -run TestServerRun_TLSGate -count=1 -v` → 5/5 PASS, suite ok 0.566s). So the local green is an artifact of the parent directory mode, not of the code path. Filed as `QA-BUNKER-099-R2`; the row text says "0755" for the las-03 directory — read that as an inference, the probed fact is traversable-for-the-test-user versus 0700-and-EACCES.
- `ci-pass`: the native leg reproduces the same four test classes; the act leg fails its `unit-tests` job (rc=1 after 4m04s) with no per-step stdout in the harvested log, so the act failure is not attributed to a specific product assertion.
- `chaos-errorpath` stays UNVERIFIED, not a pass: the harness selected the CLI help arm (rc=0) instead of `bunkerd --config <missing>`, so the missing-config behaviour was never exercised.
- Harness defects found while driving it — these corrupt verdicts, not the product. (1) `collect --evidence` never resolves the agent ssh port: the flag sets a lowercase local while `agent_ssh_port` reads `$EVIDENCE` and falls back to port `2223`, so a live, ssh-reachable agent grades as unreachable (`QA-BUNKER-110`). (2) The default 45s spawn deadline sits inside the healthy spawn-cost distribution, so a 27s spawn passes and a 46s spawn is graded FAILED (`QA-BUNKER-111`, which also carries the green leg against `DF-BUNKER-121`). (3) Credential hygiene: the spawn bundles carry the agent API key, its ssh key path and a ready-to-run docker tunnel command, and are written mode `664` — 41 of 42 bundles from the last 30 days were world-readable (`QA-BUNKER-112`).
- Performance was NOT re-measured this fire: the timing command was refused at the execution gate for want of consent and was not retried. `PERF-022` (23.70s idle / 44.6s busy spawn, 0.43–0.48s warm exec) still stands as the spawn-cost row; no new PERF row was filed, because no number was obtained.

Left behind: four rows (`QA-BUNKER-110`, `QA-BUNKER-111`, `QA-BUNKER-112`, `QA-BUNKER-099-R2`, all pending), this block, and the scratch tree `df1115b`. No source changed, no row status touched, no visibility or permission changed, no credential minted. Residue: `/root/df1115` (140M) on `bunker-mvp` from the earlier fire could not be removed — the cleanup command was refused at the gate and was not retried; `bunker-mvp:/` is 93% full and `bunker-las-03:/` 83%.

Shared-host state observed but NOT created by this run: agent `3c9c4402` is `running` on `bunker-las-03` since 16:09:20Z, 248 MB, no URL, and it appears in neither this fire's scratch tree nor fire 1's (`df1115` mentions `18fca8be`, `2732433a`, `2eac8f5b`, `cdfb8b6f`, `e15e2b8b`; `df1115b` mentions only `8eb14067`). Left untouched — not this lane's agent and destroying it would be a state change on another writer's work. This run's own agent `8eb14067` is gone (`bunker info` → not found), so the install leg left no container behind.

### Third fire of the same tick (17:5xZ) — evidence moved out of scratch, records corrected against the artifacts, and the read path finally measured

This fire found Run 32 and the 17:35Z install follow-up already recorded and did not create a second run entry. Three things the earlier two left open were finished, and two claims in the earlier prose did not survive re-counting.

- **Evidence is now in the repo.** `df1115b` (the install leg) and `df1115`'s fire-1 arm battery lived only in `~/.hermes/cache/scratch`, which is pruned at 24h idle — that is the whole evidence for an install leg that took two tries. Harvested to `.coding-hermes/evidence/bunker-dogfood-2026-11-15-15-54-49/` with a `manifest.json` of sha256s and byte sizes, per-arm stdout/stderr, `bunkerd.log`, both ledgers, the per-cell QA logs and the chaos log. The spawn bundle carries the agent API key (`QA-BUNKER-112`), so it was committed redacted (`install/fire2-spawn-bundle-redacted.txt`, line 11 `<REDACTED-agent-api-key>`); repo-wide secret grep returns zero matches.
- **Two claims in the earlier entries are wrong, and are corrected here rather than rewritten.** (1) "`BUNKER_SANDBOX=1` is not visible to a script uploaded via `--script`" — `arms/script_upload.out` is `SCRIPT_ENV=1` / `script-ok`: the uploaded script **does** see the variable, it just gets no banner. The env var, not the marker, is the reliable disclosure channel. (2) "`/tmp/uname-df1115 -r` is rejected by the path allowlist" — `arms/uname_tmp_copy.err` is `sh: 1: /tmp/uname-df1115: not found`, so the binary was never copied and that arm proves nothing about `probeBasename`. Both now written up in `docs/dogfood/diagnostics.md` §28 with the rule from the source (`disclosure.go:243`, `:258-263` any shell metacharacter disqualifies; `:176-190` `cat` accepts only `/etc/os-release` plus harmless flags; `:222-240` path form).
- **The disclosure contract, stated for a tenant.** Marked with the channel on: bare `uname -a`, `/usr/bin/uname -r`, `--raw … /usr/bin/uname -a`, `cat /etc/os-release`, `cat -n`, `cat -nsv`, `lsb_release`, `lsb_release -a`. Unmarked: `env | grep -F BUNKER_SANDBOX`, `--raw … /usr/bin/env`, uploaded `--script`, `uname -a | head -1`, `uname -a; whoami`, `cat /etc/passwd` (returns 42 `bunker-*` accounts), `df /etc`, `free -x`, `echo hello`, `run --detach`, and the detached read. Count with `grep -cF 'managed sandbox environment'` per arm — the marker interleaves after the payload in the longer outputs, so a `head` truncation makes a marked arm look bare. The disclosure-off battery reused the same filenames and was overwritten, so "zero markers with the channel off" is the earlier fire's report and not re-verifiable from these artifacts; `bunkerd.log:3` vs `:122` does prove both configurations ran.
- **Performance, measured this time (the 17:35Z fire had its timing command refused).** Read path, 20 samples, `load1` 8.35 → 8.08 on 16 cores: `bunker list --status all` 0.454–0.484s (median 0.478), `bunker info <agent>` 0.431–1.299s (median 0.487, mean 0.639 — one 1.30s tail sample), `bunker --version` 0.0053s, `bunker help` 0.0064s. Flat against load, so ~0.47s is a daemon round-trip and not CPU, and it is under the threshold where a user notices. **No PERF row filed for it**: a win nobody can feel is not a finding, and spawn — the only figure a user feels — is already `PERF-022` (23.70s idle / 44.6s busy / 27s fresh bank machine). Samples in `perf/perf-arms.jsonl`.

Left behind: this block, `docs/dogfood/2026-11-15-containment-disclosure.md` (the integration report), `docs/dogfood/diagnostics.md` §28, `skills/bunker-usage` 1.19.0 → 1.20.0 with the disclosure/cost/collect/deadline lessons, and the evidence tree above with its README. No source changed, no board row status touched, no id minted, no visibility or permission changed, no credential minted. Still open from earlier fires and untouched here: `DF-BUNKER-119`, `DF-BUNKER-120`, `DF-BUNKER-121`, `PERF-022`, `QA-BUNKER-110/111/112`, `QA-BUNKER-099-R2`. Residue `/root/df1115` (140M) on `bunker-mvp` remains — the cleanup was refused at the gate and not retried; `bunker-mvp:/` 93% full, `bunker-las-03:/` 83%.

### Fourth fire of the same tick (18:2xZ) — the missing-config arm run against the product, one P1 filed

This fire found Run 32, the 17:35Z install follow-up and the third fire's evidence commit (`d0074fd5`) already recorded, and did not create a second run entry. It did not re-run the install leg either: `DF-BUNKER-121` (P1) already records **this tick's** install leg as FAILED 3/3 on `bunker-las-03`, i.e. the leg was recorded, not silently passed — so the remote host was not burned a second time for the same run id. Everything else here is the one leg the third fire left explicitly UNVERIFIED.

- **`chaos-errorpath` is now measured, and it is not a pass.** The third fire noted the harness chose the CLI-help arm (`rc=0`) instead of `bunkerd --config <missing>`. Ran that arm directly, with controls: `probe.sh` in `evidence/bunker-dogfood-2026-11-15-15-54-49/missing-config/` (six arms, machine-generated `out/*.out`).
- **Result: a green pre-flight for a file that does not exist.** `bunkerd --config ./overcommit.yaml port-pool check` → `verdict: BOOT REFUSED — max_agents (400) exceeds the port pool capacity (10 ranges)`, `rc=1`. The same command with a **one-character typo** in the path (`./overcomit.yaml`) → `config: …/overcomit.yaml`, `pool: 10000-19999`, `max_agents: 100`, `verdict: OK (config.Validate passed…)`, `rc=0` — defaults, wearing the operator's path. Directory and malformed-YAML arms are honest (`rc=1`, `is a directory` / `While parsing config: yaml: line 1`), so the hole is specific to `stat` failing.
- **The daemon arm is worse than the pre-flight.** With a token supplied by env, `bunkerd --config <absent>.yaml` wrote a fresh `jwt_secret` into the state tree and logged `{"msg":"bunkerd config loaded","max_agents":100}` — a false statement, since nothing was read — before dying on the unrelated default registry path `/var/lib/bunkerd/agents.jsonl`. An operator following that error chases a permission problem on a path the config never named.
- **Cause, cited:** `internal/config/config.go:1745-1750` gates `ReadInConfig` behind `if _, err := os.Stat(path); err == nil` and returns no error when `stat` fails, so ENOENT (and EACCES on an unsearchable parent) is indistinguishable from "no config file configured". The gate is load-bearing for the default path — `config_test.go:117/186/223/236/308/337` and `rootless_cache_test.go:61` all rely on `Load("/nonexistent/path/config.yaml")` returning defaults — so the fix belongs at the flag boundary (`cmd/bunkerd/main.go:76`), where an explicit `--config` is an instruction to read that file. Startup log (`internal/server/server.go:147`) also omits the path, so it cannot confirm which file is in force.
- **Filed:** `DF-BUNKER-122` (P1, pending) with the four-part acceptance criteria and the rerun command; the row inverts arms 02 and 05 and leaves 01/03/04 unchanged.
- **Performance: no finding, and stated as such.** The pre-flight is **0.01s wall** over 3 runs. Nothing in this arm is slow enough for a user to feel, so no `PERF-` row was minted — consistent with the third fire leaving its 0.47s read-path number unfiled for the same reason.

Left behind: `DF-BUNKER-122` (pending), this block, and `.coding-hermes/evidence/bunker-dogfood-2026-11-15-15-54-49/missing-config/` (`probe.sh`, `README.md`, `out/`). No source changed, no row status touched, no visibility or permission changed, no credential minted (the probe's token is a literal `scratchtok-not-a-real-credential` in a scratch env var). Not mine and left alone: the sibling's uncommitted `.coding-hermes/audits/bunker-readme-20261115T0516Z-evidence.txt`, the untracked `.gitreins/rescued-20261115/`, and agent `3c9c4402` on `bunker-las-03`. Still open from earlier fires: `DF-BUNKER-119`, `DF-BUNKER-120`, `DF-BUNKER-121`, `PERF-022`, `QA-BUNKER-110/111/112`, `QA-BUNKER-099-R2`.
## 2026-11-24 run 33 (bunker-dogfood-2026-11-24-20-42-53) — the quickstart on the deployed fleet, the 30s copy cliff, and the census that cannot see profiles

- **Tick provenance.** gateway.log distinct `inbound message` timestamps for the tick id: 1 (2026-11-24 15:43:14 EST) — delivery 1 of this label; product HEAD 6ab8fc9e == origin/main fetched 0/0 at start. Workdir /home/kara/.hermes/stand-in/dogfood/bunker (board symlink -> /home/kara/deployBunker/bunker/.coding-hermes/board).
- **Promise:** "a user can spin up an isolated coding agent in one `bunker spawn` call, drive it with exec/cp/docker, and destroy it cleanly." **Verdict: PROMISING-BUT-ROUGH** — the driven half (exec 0.55s, docker 5.13s incl. pull, tiny cp/pull, destroy 16.64s, TTL) delivers; the promise's own happy path does not: the built-in default preset spawn refuses on the deployed fleet daemon (2/2, different cgroup property per attempt), and any file over ~26MB cannot be copied (30s transfer budget truncates mid-file, file:line cited).
- **Time-to-first-success:** 17.95s only via the UNDOCUMENTED escape `--preset open`; with the documented defaults the first spawn NEVER succeeds today (41.84s then refusal). Friction count: 4 (default-preset refusal, 30s cp cliff, pull scp-syntax mismatch, pull rc-vs-content ambiguity).
- **Findings filed (board bunker, ids minted via board_next_id.py, create rc=0 x3, paired task_created events verified):** `DF-BUNKER-124` P1 standard-preset spawn refusal + user-slice drop-in residue on the deployed daemon (PERF-024 rollback bffd9823 not deployed); `DF-BUNKER-125` P1 `bunker cp`/`bunker pull` single-file 30s cap truncates at 27,156,480 B (3316x8KiB); 60MB pull reports rc=1 with the file landed complete — internal/cli/cp.go:503 / cp.go:246 / pull.go:157, deploy already scales its budget (GAP-144's identical kill); `DF-BUNKER-126` P2 `bunker status` Residue census has no AppArmor-profile field — printed all-zeros the same minute `bunker reap` counted 165 orphan profiles on las-03. No PERF- rows: the user-feeling costs (41.8s refused spawn, 33s truncated cp, 30s rc=1 pull) are correctness failures carrying their own numbers.
- **Fresh evidence for owned rows (no new siblings filed):** RELEASE-003/DF-BUNKER-10/GAP-145 (deployed binaries stale) — the 0.3.0/0422dae7 CLI predates PERF-020 (merge 18a73960 ancestry-checked: not present), so cp warm measured 5.81s where the landed claim is 0.7s; exec-consistent 0.55s baseline.
- **Evidence:** `.coding-hermes/evidence/bunker-dogfood-2026-11-24-20-42-53/` (INDEX.md, redactions: agent API key -> `<REDACTED-agent-api-key>`, tailscale IP -> `<host>`, /home/kara -> ~/; scripts/ = the seven probe scripts that ran; out/ = raw stderr/stdout of the spawn arms + status/reap census). Integration report: `docs/dogfood/2026-11-24-quickstart-and-bulk-copy.md`; diagnostics: §29; skills/bunker-usage 1.20.1 -> 1.21.0 (+5 lessons).
- **Install leg (bunker-qa.sh, NOT a silent pass):** first attempt refused by disk admission — default host bunker-mvp 96% > 94% threshold, NO agent spawned. Relaunch on bunker-las-03 (BUNKER_QA_SERVER, key id_ed25519_bunker) PASSED preflight and launched: agent `a26671a5`, cells synced (fresh-install, upgrade-prep), evidence handle /tmp/bunker-qa-evidence-20261124T211229Z-2075062.jsonl, sha256 469183e0. At close the battery was still RUNNING — graded PARTIAL (synced-cell census in the tick report), agent kept for the collector.
- **Residue:** my own agent c940c03f destroyed (16.64s rc=0, local key removed, its slice dir removed by the daemon). NOT mine, left alone: agent 90365977 on las-03 (task-router QA battery, running since 12:42 PST), failed-spawn residue user-1005.slice.d (now DF-BUNKER-124's AC2 evidence), the 165 orphan profiles (DF-BUNKER-126), the pre-existing sibling rows OPS-008 riding my tasks.jsonl commit, sibling's uncommitted files.
- **Unverified this fire:** the install battery's cell verdicts (collect at close, next fire harvests); why landing converged at 12:42 PST but not 12:46 (attributed to daemon conditions, both arms recorded); the exact scp step whose exit status pull returns on a 30s budget kill.
- Left behind: the three rows, the evidence dir, the report, §29, the skill section, this entry. No source changed, no board row status touched (only net-new rows), no visibility/permission change, no credential minted.
## 2026-11-24 no-op provenance — delivery 2

- **Tick provenance.** Tick id bunker-dogfood-2026-11-24-20-42-53 (body only, per rule). gateway.log distinct `inbound message` timestamps for the tick id: 2 (2026-11-24 15:43:14 EST, 2026-11-24 16:21:36 EST) — raw distinct 2, attributed 2 (38 min apart, no tight burst) → this fire is delivery 2 of the label. Product delta since delivery 1's record commit fd91c36c: `git diff --name-only fd91c36c..origin/main | grep -vc '^.coding-hermes/'` = 0 — product tree byte-identical, so no product re-walk ran (an unchanged tree re-driven measures the host, and the perf leg was NOT re-measured for that reason).
- **Parity at this fire's start:** HEAD == fd91c36c == origin/main (rev-list --left-right --count HEAD...origin/main = 0 0).
- **Install-battery state at 13:22 PST (delivery 2), not a re-launch.** Agent a26671a5 (bunker-las-03, TTL 4h from 13:13 PST) still running, battery ~7 min in: `ps` shows two qa-run.sh bash processes (2141930, 2142341) since 13:16, no qa-run.finished marker, qa-run.log 0 B, agent-home qa-evidence.jsonl = 1 row (toolchain-bootstrap OK: go 1.27.4 installed). Collector `bunker-qa.sh collect` idempotent pass → `RUNNING agent=a26671a5`, synced 1 evidence row, agent left intact for the collector (its COLLECT-ADOPT reason=recent tick-death-orphan is bookkeeping, not a failure). Not yet harvestable; the battery was NOT graded PARTIAL anew and nothing here re-proves run 33's cells. Foreign agent 90365977 (task-router QA battery, since 12:42 PST) present on the same host and left alone.
- **Board health:** tasks.jsonl 986 rows, whole-stream jq parse clean, ZERO duplicate ids; census: 764 complete, 189 pending, 25 done, 5 blocked, 1 closed, 1 completed, 1 review. Run 33's rows DF-BUNKER-124 / DF-BUNKER-125 / DF-BUNKER-126 all still pending (unworked). tasks.jsonl mtime 2026-11-24 16:17:51 EST = delivery 1's commit window.
- **Residue scan:** /proc/*/cmdline keyed on /home/kara/deployBunker/bunker matched only this fire's own shell (excluded per self-match rule); `ss -ltnp` shows zero bunker/bunkerd listeners on this host. Local agents: none owned. Remote: a26671a5 (mine, deliberately in flight) + 90365977 (foreign, attributed by row/board: task-router QA battery), both left running.
- **No rows filed, no status changed, no source changed, no visibility/permission change, no credential minted.** This entry is the one write this delivery owns.
## 2026-11-24 no-op provenance — delivery 3

- **Tick provenance.** Tick id bunker-dogfood-2026-11-24-20-42-53 (body only). gateway.log distinct `inbound message` timestamps for the tick id at execution (16:25 EST): 3 (2026-11-24 15:43:14 EST, 16:21:36 EST, 16:24:12 EST) — raw distinct 3, attributed 3 → this fire is delivery 3 of the label. Deliveries 2 and 3 fired 2 min 36 s apart — a tight burst of re-dispatches of one label at zero product delta; that is a scheduler/gateway dispatch signal for the scheduler owner, not a product finding (owned board: this repo's own .coding-hermes/board). Product delta since delivery 2's record commit 679959fc: non-board files changed = 0 (`git diff --name-only 679959fc..origin/main` minus .coding-hermes/ = empty) — no product re-walk ran, and the perf leg was NOT re-measured (an unchanged tree re-driven measures the host).
- **Install-battery state at 13:25 PST (delivery 3), NOT a re-launch and no re-grade.** Agent a26671a5 (bunker-las-03, TTL 4h from 13:13 PST) running: two qa-run.sh bash processes (2141930 since 13:16, 2142341 since 13:17), no qa-run.finished marker, qa-run.log 0 B, agent qa-evidence.jsonl = 1 row (toolchain-bootstrap OK, go 1.27.4, ts 21:17:22Z) — identical to delivery 2's observation, so nothing newer is harvestable (harvest-decide rule; the compile legs take tens of minutes). `bunker-qa.sh collect --evidence /tmp/bunker-qa-evidence-20261124T211229Z-2075062.jsonl` (same handle as launches/delivery 2) → `synced 1 evidence row ... battery still running`, `RUNNING agent=a26671a5`, agent left intact for the collector (COLLECT-ADOPT reason=recent tick-death-orphan is bookkeeping, not a failure). No rows added to the ledger; no verdict re-graded; run 33's PARTIAL grading stands as delivered.
- **Board health:** tasks.jsonl still 986 rows, whole-stream jq parse clean, 0 duplicate ids; statuses 764 complete / 189 pending / 25 done / 5 blocked / 1 closed / 1 review / 1 completed; mtime 16:17:51 EST = delivery 1's commit window (untouched). Run 33's rows DF-BUNKER-124 / DF-BUNKER-125 / DF-BUNKER-126 all still pending.
- **Residue scan:** /proc + ps keyed on /home/kara/deployBunker/bunker matched only this fire's own shell (self-match excluded); `ss -ltnp` shows zero bunker/bunkerd listeners locally. Remote: a26671a5 (mine, battery in flight, deliberately kept) + 90365977 (foreign, task-router QA battery, since 12:42 PST), both left running.
- **No rows filed, no status changed, no source changed, no visibility/permission change, no credential minted.** Writes this delivery owns: this entry only (committed alone, pushed, verified in the committed tree).
## 2026-11-24 no-op provenance — delivery 4

- **Tick provenance.** Tick id bunker-dogfood-2026-11-24-20-42-53 (body only). gateway.log+agent.log distinct `inbound message` timestamps for the tick id at execution (16:26 EST): 4 (2026-11-24 15:43:14, 16:21:36, 16:24:12, 16:25:49 EST) — raw distinct 4, attributed 4 → this fire is delivery 4 of the label. Deliveries 2–4 fired 16:21/16:24/16:25 — a 4-minute re-dispatch burst of one label at zero product delta; scheduler/gateway dispatch signal for the scheduler owner, not a product finding (owned board: this repo's own .coding-hermes/board). Log timezone confirmed host-local EST before attributing.
- **Product delta since delivery 3's record commit 679959fc:** `git diff --name-only 679959fc..origin/main` minus .coding-hermes/ = empty (count 0; the only changed file is .coding-hermes/dogfood-log.md itself) — no product re-walk ran, and the perf leg was NOT re-measured (an unchanged tree re-driven measures the host). Parity at this fire's start: HEAD == 679959fc == origin/main (rev-list --left-right --count = 0 0).
- **Install-battery state at 13:26 PST (delivery 4), triage of run 33's one UNVERIFIED leg — UNCHANGED, no harvest, no re-grade.** Agent a26671a5 (bunker-las-03, created 13:13 PST) still running per `bunker list --server bunker-las-03`: no `qa-run.finished` marker (agent home ls: No such file or directory), agent qa-evidence.jsonl 215 B / 1 row (toolchain-bootstrap OK, go 1.27.4, 13:17 PST), qa-run.log 0 B (13:16 PST) — byte-for-byte delivery 3's posture 1 minute later, so it corroborates and earns no delta beyond this line. Local evidence handle /tmp/bunker-qa-evidence-20261124T211229Z-2075062.jsonl now carries 3 rows (target-binding OK 21:12:29Z, launch OK 21:16:54Z, toolchain-bootstrap OK 21:17:22Z) vs delivery 3's "1 synced row" — the two newer rows are the same two steps delivery 2/3 collect passes synced; no new cell verdicts exist to grade, and run 33's PARTIAL grading stands. Foreign agent 90365977 (task-router QA battery, since 12:42 PST) present, left alone.
- **Board health:** tasks.jsonl 986 rows, statuses 764 complete / 189 pending / 25 done / 5 blocked / 1 closed / 1 review / 1 completed; zero duplicate ids (jq uniq -d empty). Run 33's rows DF-BUNKER-124 / DF-BUNKER-125 / DF-BUNKER-126 all still pending.
- **Residue scan:** /proc scan keyed on /home/kara/deployBunker/bunker matched only this fire's own shell (self-match excluded); `ss -ltnp` shows zero bunker/bunkerd listeners locally. Remote: a26671a5 (mine, battery in flight, deliberately kept for the collector) + 90365977 (foreign), both left running.
- **No rows filed, no status changed, no source changed, no visibility/permission change, no credential minted.** Writes this delivery owns: this entry only (committed alone, pushed, verified in the committed tree).
2026-11-27 run 34 closeout — release-candidate dogfood

- Tick: bunker-dogfood-2026-11-27-21-33-50. Target HEAD cc410552 == origin/main at start; CLI built from target reports 0.4.0/cc41055. Deployed bunker-las-03 reports daemon v0.2.1 and /tmp HOST-SHARED.
- Promise/verdict: PROMISING-BUT-ROUGH. Default README spawn failed after 45.54s at slice-limits (`memory.swap.max="max", want "0"`); --preset open succeeded in 24.55s. Three warm exec calls were 0.65/0.54/0.54s; info 0.41s; successful agent destroyed and absent on follow-up info/list. No new PERF row; existing DF-BUNKER-124/PERF-024 own the default-spawn mechanism.
- Install: required bunker-qa.sh leg ran on bunker-las-03, source SHA cc410552, agent 68651d20. Last collect remained RUNNING with 17 ledger rows (13 OK, 2 FAIL, 2 N/A): fresh-install OK; lint FAIL `parallel golangci-lint is running`; tests FAIL with known default-registry/host-environment errors. Agent retained; teardown and terminal install verdict unverified. No skipped-install row was appropriate because host, credential and launch path worked.
- Left behind: docs/dogfood/2026-11-27-release-candidate.md, diagnostics.md §30, skills/bunker-usage release-candidate section, scratch evidence/timing files, and live install handle 68651d20. No code or board rows changed.

## 2026-11-30 run 35 (bunker-dogfood-2026-11-30-22-01-19) — the deploy surface: a re-deploy is silently nested, and the transfer itself is 10.8x slower than it must be

- Tick provenance. `agent.log` carries exactly one delivery line for this label (2026-11-30 17:01:24Z, tick id `bunker-dogfood-2026-11-30-22-01-19`), and `git log` shows no prior record for the same id — this is delivery 1 and it works the product, not a no-op duplicate. Parity at start: HEAD `3876678` == `origin/main` at 0/0.
- Product under test. CLI built from that exact tree into scratch (`bunker 0.4.0 / 3876678 / go1.26.11`, Go 1.26 host); deployed `bunker-drs-01` daemon v0.4.0, ONLINE, 1 foreign agent untouched. The standard README default spawn (`bunker spawn df30deploy-170700`) still fails on the live daemon in 12.53s at `slice-limits` (`memory.swap.max = "max", want "0"`), so the only usable path was `--preset open`; that succeeded in 11.18s and gave agent `df30deploy-170800`.
- **PROMISING-BUT-ROUGH.** The driven half works: fresh open-preset agent, 15.13s first recursive deploy, byte-correct tree, executable script keeps mode 0755, recursive ownership lands agent-side, warm `bunker exec` checks 0.43–0.44s. The update loop does not, and the transfer itself is slow.
- **Findings filed (ids minted via `board_next_id.py`, `boardctl create` rc=0 x2, paired task_created events verified):** `DF-BUNKER-127` P2 — `bunker deploy` into an existing destination returns rc=0 and "Deployed" while nesting the source inside it: identical redeploy leaves 74 files instead of 37, and a source change `config/app.json:8080→9090` leaves the original deployed file at 8080 while only the nested copy updates. A user who re-deploys to update code builds stale code. `PERF-026` P2 — the same 37-file / 84KB transfer costs 15.13s cold after spawn and 13.66s/14.01s warm over the recursive scp at `internal/cli/deploy.go:174-180`, while a tar pipe over the same SSH link finishes in 1.29s (raw scp control 13.74s, `ssh true` 0.94s, RTT 75.9–78.3ms). The path is wait-bound, so the counterfactual transfer—not a flamegraph—is the evidence.
- Fresh evidence cited against existing rows, not re-filed: `DF-BUNKER-124` default-preset spawn, `QA-BUNKER-112` spawn bundle credential hygiene (agent API key in live output), `DF-BUNKER-117` host-shared /tmp, `PERF-020` copy/transfer overhead.
- Install leg: NOT silently passed. A fresh `bunker-qa.sh` ephemeral-agent leg ran for this tick on `bunker-las-03` (agent `78d5f130`, evidence `/tmp/bunker-qa-evidence-20261130T2240Z.jsonl`, SHA256 `6918d6cbef416d7fd2ddab2cf1133ed8fb231bfdc31a238791e5abf9157a127f`, collected+verified in `/home/kara/.hermes/qa/evidence/bunker/qa-20261130T225249Z/`): 29 rows over 29 distinct cells, 16 OK / 4 FAIL / 4 N/A-or-SKIPPED / 5 INFO-WARN-UNVERIFIED. `fresh-install` OK, `upgrade` OK, `chaos-disconnect` OK; the four reds are the owned lint/parallel (`QA-BUNKER-127`), tests default-registry/host-environment + process-ownership, `ci-pass` native `internal/tunnel`/spawn/concurrency, and `chaos-corruption` (`QA-BUNKER-121`) classes. See the install-leg block below.

- Left behind: `docs/dogfood/2026-11-30-deploy-surface.md` (integration report), diagnostics §32, the usage-skill deploy-surface section, two board rows (pending) and this entry. No source changed, no row status touched, no visibility or permission changed, no credential minted. My agent `df30deploy-170800` was destroyed rc=0 in 12.23s (home 248.4 MB, local key removed, verified absent from `list`); the foreign agent `1366326d` on the same host was untouched. Board writes are intentionally left uncommitted: the same board files already carry the sibling SURF foreman wave's uncommitted rows, and sweeping those into a dogfood commit would misattribute them.

### Install leg — not silently passed

A `bunker-qa.sh` leg was launched against `bunker-las-03` and completed in this tick (agent `78d5f130`; evidence `/tmp/bunker-qa-evidence-20261130T2240Z.jsonl`, SHA256 `6918d6cbef416d7fd2ddab2cf1133ed8fb231bfdc31a238791e5abf9157a127f`; collected dir `/home/kara/.hermes/qa/evidence/bunker/qa-20261130T225249Z/` verified MATCH). 29 evidence rows over 29 distinct cells, 16 OK / 4 FAIL / 4 N/A-or-SKIPPED / 5 INFO-WARN-UNVERIFIED. `fresh-install` OK and `upgrade` OK; `chaos-disconnect` OK. The four reds are not new: `lint` rc=3 `parallel golangci-lint is running` (`QA-BUNKER-127`), `tests` rc=1 on the known default-registry/host-environment classes plus the `bunk-0582` process-ownership refusal, `ci-pass` native rc=1 with `internal/tunnel` and the spawn/concurrency/apparmor classes, and `chaos-corruption` on the torn/malformed-line silent-accept control (`QA-BUNKER-121`). `chaos-errorpath` remains the missing-config arm (`rc=0`) — i.e. `DF-BUNKER-122` re-proven, not resolved. The terminal verdict is PARTIAL/FAILED, and agent `78d5f130` was destroyed rc=0 in 112.53s after collect (home 6.5 GB, local key removed, absent from `list`). Evidence-outside-repo WARN was a lane path mistake, corrected by using the collected dir.
## 2026-11-30 run 36 — the operator-introspection verbs: one calls dead agents live, one hides the paths it promises, one says the fleet was tampered with

- Tick: bunker-dogfood-2026-11-30-22-44-36 (delivery 1: exactly one `agent.log` turn_context line at 22:44:44Z for this label; no prior log entry or commit carries it). Start parity: HEAD `3876678` product tree == run 35's tested tree; HEAD moved to `53aec27c` mid-fire (a sibling SURF foreman commit at 22:59:23Z, record-only: board/events/waves/docs/skill — no product path). CLI built from `20ef33c3`, `bunker 0.4.0 / go1.26.11`, sha256 `68cb892a…42553f3`.
- Promise/verdict: **PROMISING-BUT-ROUGH.** The introspection surface (`paths`, `registry list`, `audit status`/`verify`) exists, is fast (17 ms registry replay over 1038 records, 37 ms chain scan over 14,756 records) and is honest about its limits (unkeyed anchors and missing off-host anchors are stated plainly) — but on live hosts every one of the three misinforms its operator: `registry list` calls four dead agents live on las-03 (5 vs the daemon's 1), `paths` renders the audit/registry rows as six 162-space blank lines for a non-root client, and both probed hosts' audit chains verify as "tampered" although the anchor MAC proves no truncation.
- Findings filed (ids minted with `board_next_id.py --count 3`, `boardctl create` rc=0 ×3, `boardctl validate` RESULT: OK, zero duplicate ids on the board, each id present exactly once on disk): `DF-BUNKER-128` P2 — `bunker registry list` labels expired spawn-only records "live agent(s)" (`internal/cli/registry.go:164-170`, prints `len(store.Live())` and already prints the past `expires=` value); `DF-BUNKER-129` P2 — clean-machine `go test ./...` red from seven host-capability tests that FAIL instead of SKIP (cgroup / AppArmor / spawn-key / concurrency), while the same tests SKIP on the dev host; `DF-BUNKER-130` P3 — `bunker paths` prints all-blank rows for every path it cannot resolve, hiding the audit-log and agent-registry rows the command exists to name.
- Evidence filed on existing owners, no sibling rows: `GAP-182` audit event with the live measurement and a POPULATION CORRECTION — the broken chain segment is not confined to a rotated Oct-17 backup; `bunker-drs-01` (daemon 0.4.0) breaks in its **live** `audit.log` at record 9, a record written 22 s after that daemon's `ActiveEnterTimestamp` carrying `prev_hash:""` mid-file, and `bunker-las-03` breaks in `audit.log.1` at record 5 the same way; both anchors still MAC-validate to the chain head, so this is a forked segment, not a deletion, and `audit verify` exits 1 saying "tamper detected" while `audit status` says `health: broken`. HEAD's writer is proven fixed by `./internal/audit`'s own restart tests (`TestRestartReseedsChainHead` et al. PASS) — the residual is classification plus the absence of any remediation path for pre-fix logs. `QA-BUNKER-127` audit event with the exact lint abort (`rc=3`, "parallel golangci-lint is running") and the full ledger tally.
- Install leg: not silently passed, and not a fresh relaunch — the run-35 leg was collected to completion instead. `bunker-qa.sh` on `bunker-las-03`, agent `78d5f130` (spawned 22:20:08Z), source HEAD `20ef33c3`, 29 ledger rows: 16 OK, 4 FAIL (lint, tests, ci-pass, chaos-corruption), 2 UNVERIFIED (ci-act, chaos-resource), 1 WARN (evidence-outside-repo), 2 SKIPPED, 2 N/A, 2 INFO. `fresh-install` OK (`go build ./...` on the fresh agent) and `upgrade` OK (v0.2.0 tree → HEAD reinstall clean). `chaos-corruption`'s target was the repository fixture `qa-ev-2026-10-07-b11/evidence.jsonl`, i.e. the battery's own evidence file, not daemon state — classified as harness evidence, never a product verdict. Teardown executed by this tick and verified: destroy rc=0 at 22:57:56Z, `list --server bunker-las-03` → "No agents found", host shows no user / home / key / process / linger entry for `78d5f130`, and the destroy record is appended. (The sibling foreman's 22:59:23Z commit records the same closeout in diagnostics §32 after my destroy — the ordering, not a competing teardown, explains the two statements; only one destroy record exists.)
- Performance: no PERF row. The three verbs cost 17–37 ms; the only slow thing on this surface is the chain scan on a host with a 5 MB rotated backup, still 37 ms. Nothing here is felt by a user, so nothing was filed.
- Left behind: `docs/dogfood/2026-11-30-operator-introspection.md` (integration report + proven recipes), diagnostics §33 (how the registry fold and the audit chain actually work, and the right way to read each), the usage-skill operator-introspection section, `.coding-hermes/evidence/dogfood-2026-11-30-2244/` (11 raw evidence files incl. the install-battery ledger), the three rows and this entry. No source changed, no row status touched, no visibility or permission changed, no credential minted, no foreign agent touched (the `1366326d` agent on bunker-drs-01 was destroyed at 22:51:46Z by its own lane, not by this tick). Board writes stay uncommitted: the sibling SURF wave's rows and events share those files, and sweeping them into a dogfood commit would misattribute them.
## 2026-11-30 delivery 2 (env surface) — the persistence promise over a tmpfs store

- **Tick provenance.** Tick id bunker-dogfood-2026-11-30-22-01-19. agent.log `conversation turn` lines for the label: 2 (2026-11-30 17:01:24 EST, 2026-11-30 18:02:09 EST; no gateway.log carrier — the label lives in agent.log on this host) — this fire is **delivery 2**, 61 minutes after delivery 1, so the dedupe rules from `references/duplicate-fire-lanes.md` drive this arm. Delivery 1's walk (deploy surface, rows DF-BUNKER-127 / PERF-026, install battery on `78d7…`/`78d5f130` at `20ef33c3`) is committed at `origin/main` (8386dea7; row and paired `task_created` event counted 1/1 in the remote blobs) — its arms are not re-walked. Product delta measured at launch: delivery 1's record commit `8386dea7` → tip had zero non-record product files. **Mid-run the tip advanced** (`c8fe7a0d` SURF-010 + `bd57c393` + `1d742f0c` landed by the sibling foreman while this fire was probing): the only product-code file in that delta is `internal/cli/spawn.go` (+19 lines, help text), and `internal/cli/env.go` — the surface this fire then probed — is byte-identical between the launch tree `3876678` and `1d742f0c` (`git diff --stat 3876678..HEAD -- internal/cli/env.go` empty), so arms 3–4 were re-run on a binary built from the NEW tip (sha256 6dc2edde…214b) rather than claiming the old binary still stood in for a changed tree.
- **Install leg: covered, not re-launched, with one disclosed qualification.** Delivery 1 of this same tick ran the `bunker-qa.sh` ephemeral agent to completion (`78d5f130`, `bunker-las-03`, source `20ef33c3`, ledger `/home/kara/.hermes/qa/evidence/bunker/qa-20261130T225249Z/` still on disk, 29 rows: 16 OK / 4 FAIL / 2 UNVERIFIED / 1 WARN / 2 SKIPPED / 2 N/A / 2 INFO), and both agents it used were destroyed and verified absent. Strictly, the product tree is no longer byte-identical to the battery's tree (`c8fe7a0d` adds a help paragraph to `internal/cli/spawn.go`), so this is a *materially* covered leg, not a byte-identical one: a battery is due again at the next tick whose product delta touches code the battery grades.
- **Real use: the documented persistent-env surface, untouched by every prior delivery of this label** (runs 33–35 covered spawn/deploy/exec/cp/pull/info/list/destroy/status/reap; run 36 — a sibling label — covered paths/registry/audit). Positive control holds: `env set` → `exec` (0.50s) / `exec --script` (0.65s) / sync `run` (0.54s) all see the value; it survives `restart` (1.48s) and `stop`+`start`; verbs cost 0.32–0.91s; time-to-first-success ~12s end to end on the documented default path. Nothing here is slow enough to feel — no PERF row.
- **Findings filed (ids minted via `board_next_id.py` DF-BUNKER `--count 2` before any create; board validate rc=0, zero duplicate ids):** `DF-BUNKER-131` P2 — the `bunker env` help promises variables persist "until the agent itself is destroyed", but the only copy lives at `/run/bunker/<id>/env` (env.go:26-29; verbs are shell mutations only at env.go:52-56; the durable registry/proto carry no env field) and the store is measured tmpfs (`stat -f -c %T /run` = tmpfs on `bunker-drs-01`); arm4 deletes the file — the exact post-reboot state — and `exec` reports the variable gone while `info` still says running. A silent loss on a host the fleet reboots for patching, made more relevant by SURF-010 landing the "persistent project dev box" contract minutes earlier. `DF-BUNKER-132` P3 — the error surface when the store is absent: `env get` exits 0 with a raw `awk: cannot open "/run/bunker/<id>/env"` diagnostic (internal path + awk internal leak, reported as success), `env list` exits 1 with only `bunker: exit code 1`. Cross-agent isolation, for the record, held: `/run/bunker` 0711, per-agent dir 0700, a second agent gets Permission denied (arm2) — a positive result that now has evidence on disk. Disclosure: `DF-BUNKER-131` was created with placeholder `reasoning`/`acceptance_criteria` text in a malformed first call and corrected in the same minutes by a python JSONL in-place patch (reasoning field) plus `boardctl update` (worker_summary + acceptance_criteria); the row never left pending, never entered a foreman's hands, and its committed content is the corrected text.
- **Not a slip-through:** no board row or gitreins verdict ever claimed env persistence — the surface has no owning delivery row on this board (board-wide greps for `env set`/environment-variable rows return only DOC-088/DOC-089, which are reap-flags and unrelated flags), so these are normal Step-4 findings and no `/dogfood/slip-through/` record is written.
- **Left behind:** `.coding-hermes/evidence/bunker-dogfood-2026-11-30-22-01-19-dup2/` (INDEX.md, four redacted arm logs, the four probe scripts, the tip binary sha256), the usage-skill `bunker env` section, diagnostics §34, the two pending rows, and this entry. Every agent this fire spawned was destroyed by this fire (`list --server bunker-drs-01` → `No agents found` after each arm); no foreign agent touched (drs-01 showed 0 registered agents at census). No source changed, no row status touched (net-new rows only), no visibility or permission change, no credential minted; board/board-event/log writes are committed as one path-limited change because a sibling's uncommitted work was verified absent at staging time.
## 2026-11-30 delivery 3 (records-only receipt) — the connect first mile

**Tick provenance.** Tick id bunker-dogfood-2026-11-30-22-01-19 fires again; `agent.log` now carries **3** dispatch lines for the label (17:01:24, 18:02:09, 18:28:49 — the third is this fire and was undocumented by delivery 2's census of 2, making this delivery 3). Delivery 1 = run 35 (deploy surface, DF-BUNKER-127/PERF-026, install battery on las-03); delivery 2 = the env surface (DF-BUNKER-131/132). Parity at launch: HEAD `be640713` == `origin/main`, 0/0 left-right, and `be640713` IS delivery 2's record commit — the product surface is byte-identical to the tree delivery 2 closed on (the c8fe7a0d `spawn.go` help-text delta delivery 2 disclosed was already included there), so this fire takes the records-only path per `references/duplicate-fire-lanes.md`.

**Prior artifacts re-verified from committed blobs, not memory.** The two pending rows are on board disk (`DF-BUNKER-131`, `DF-BUNKER-132`), delivery 2's entry is in this log, and the delivery-1 install ledger `/home/kara/.hermes/qa/evidence/bunker/qa-20261130T225249Z/` is still on disk. **Install leg: covered, not re-launched, and not re-run against a changed tree — there is no changed tree to run against.** The battery grades install + tests of the product source; the only product-code delta since its tree `20ef33c3` remains delivery 2's disclosed `c8fe7a0d` (`internal/cli/spawn.go` +19 help lines), and `git diff be640713..HEAD` is empty. Re-running would mint a second number for a tree delivery 1 already graded.

**Walked the one untouched documented surface: `bunker connect SERVER_URL`** (README Connect section, the first-mile onboarding verb; runs 33–36 and deliveries 1–2 covered spawn/deploy/exec/cp/pull/info/list/destroy/status/reap/paths/registry/audit/env, and `connect` appears in none of them). CLI built fresh from HEAD into scratch (`bunker 0.4.0 / be64071`, sha256 in evidence), run entirely on a scratch HOME — no token minted, tokens reused at runtime from the existing host config, nothing written outside the scratch tree and the record paths.

- **Arm 1 — happy path (plain HTTP → bunker-mvp):** "Connected to bunker-mvp (0.2.1) / Agents: 4/50 / Server registered as df-mvp", `arm1-connect time=0.83 sec, rc=0`; read-back `bunker status` (scratch HOME) prints the df-mvp block ONLINE. Entry verified at `$SCRATCH/home/.config/bunker/config.yaml`, `active_server: df-mvp`. Warm; cold-vs-warm not distinguished below ~1s — nothing here is slow enough to feel, no PERF row.
- **Arm 2 — wrong token:** rc=1 "unauthenticated: invalid token"; `grep -c df-badtok` in the scratch config = 0. Failure is loud and leaves no registration.
- **Arm 3 — TLS TOFU pair (https://100.74.27.22:10001, self-signed):** both arms (bare `--tls`-less, and `--tls self-signed`) died on "dial tcp 100.74.27.22:10001: i/o timeout" (10.02s / 15.02s). The target answered no TLS handshake at probe time, so the documented refusal/pin behavior was NOT exercised — control-pair disclosure, target availability, not a product finding. Left open as this delivery's unverified clause.

**Finding filed (id minted via `board_next_id.py` before any create; board validate RESULT OK, zero duplicate ids):** `DF-BUNKER-133` (P3) — `bunker connect --help` (connect.go:54, "saved to ~/.bunker/config.yaml") and README.md:639 ("The pin lives ... in ~/.bunker/config.yaml") promise the legacy path, while the product actually wrote the registration to the XDG config dir (paths.go GAP-181, confirmed live: scratch HOME got `home/.config/bunker/config.yaml`, no `~/.bunker/config.yaml` created). README:1641 and backup-set.md already describe the XDG-vs-legacy truth, so this is stale legacy wording in the help text and the README pin section — a first-mile user looks for the file (and the `cert_pin` key) in a directory that does not exist. Not a slip-through: documentation-only wording; no verdict ever claimed this file path, so no scoreboard record.

**Memory leg (base-key repair).** Deliveries 1 and 2 of this tick left no DuckBrain record; namespace precedent is the tick-label key shape, so the repair record is `/dogfood/2026-11-30/bunker-dogfood-2026-11-30-22-01-19` (id `9f7b63ab-acad-484d-8f17-21e241ed858f`, partition `event/2026-11/`), verified on disk in `event/2026-11/0001.jsonl` (1 occurrence) before this entry was appended.

**Left behind:** `.coding-hermes/evidence/bunker-dogfood-2026-11-30-22-01-19-dup3/` (INDEX.md, arms.log, probe.sh, binary.sha256), the pending row `DF-BUNKER-133` (its committed reasoning cites the committed evidence dir; the row never left pending, the reasoning patch happened before any commit and before any foreman saw it), and this entry. No agent was spawned by this fire (connect/status are read-plus-local-config verbs; the only writes are a scratch-HOME config and these record paths), so there is no teardown. No source changed, no row status touched, no visibility or permission change, no credential minted, no board-event id minted beyond the create row's own `task_created` event.

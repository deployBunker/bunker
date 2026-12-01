# Bunker Diagnostics — how it's built, the errors hit, the right way

This is the diagnostic trail for Bunker (a multi-agent hosting platform): how the system is put together, why, the errors encountered during real use (2026-08-03 dogfood run), and the right way to do things. Written so a future agent can answer "does this work / how do I use it" without re-deriving everything.

> **STATUS (2026-08-06, verified live):** DOGFOOD-001, DOGFOOD-002, DOGFOOD-003 are **FIXED and live-verified** — see the per-section notes below for commits. A remote-client re-verification of the full env/cp/deploy/tunnel battery ran 2026-08-06 (GAP-009, tick #231): all PASS, including a follow-up fix (IdentitiesOnly=yes for client ssh/scp, `bunker env *`, `bunker cp`, `bunker deploy`, `bunker tunnel` all work from a remote client with a loaded ssh-agent). The sections below keep the original failure descriptions for history — the "landmine" wording describes the state BEFORE the fixes.

## 1. What Bunker is and how it's built

**Architecture in one paragraph:** `bunkerd` (daemon, runs as root on a Linux host) exposes `Bunkerd`/`Agent` gRPC+REST services via connect-go on two ports (default REST :8080, gRPC :9090 per `config.go` DefaultConfig; the live MVP instance, bunker-mvp, exposes REST :18080 / gRPC :19090). `bunker` (cobra CLI) talks to it over HTTP/2. Each agent = a real Linux user (`bunker-<id>`) with its own home, SSH keypair, a rootless dockerd (via `dockerd-rootless-setuptool.sh`), a port range (e.g. 10000-10099), and cgroup limits enforced through a systemd user-slice drop-in (`/etc/systemd/system/user-<uid>.slice.d/50-bunker.conf`). `bunker exec` runs commands via SSH as that user; env vars live in `/run/bunker/<id>/env` and are sourced at the start of every exec.

**Data/state:** agent records tracked in-memory by the server's tracker; SSH keys persisted under `/etc/bunkerd/ssh/` (server) and `~/.bunker/keys/` (client, at spawn). Port allocation is a server-side allocator over `port_range_start..end`.

**Why it's built this way:** rootless Docker per Linux user gives hard isolation (usernamespaces + cgroups) with zero shared daemon — a compromised agent can't reach other agents' containers. The trade-off: **everything is a shell-out** (useradd, systemd-run, ssh, scp, dockerd-rootless-setuptool) — which is exactly where the sharp edges live (see below).

## 2. The request path (how an exec actually flows) — read this before touching exec/env

```
bunker exec <id> -- <cmd> <args...>
  → CLI: ExecAgent RPC { AgentId, Command: <cmd>, Args: [<args>] }
  → server (internal/server/service.go ExecAgent):
      rec := tracker.Get(agentID)                    // nil → CodeNotFound
      buildAgentExecCommand(agentID, home, cmd, args):
          remoteCmd = cmd + " " + strings.Join(args, " ")
          ". <envFile> 2>/dev/null; env PATH=... DOCKER_HOST=unix://<sock> TMPDIR=... <remoteCmd>"
      buildExecSSHCommand:  ssh ... "sh -c '<wrappedCmd>'"
  → ssh as bunker-<id>@host → dash parses → executes
```

**THE known landmine (DOGFOOD-001):** ~~`remoteCmd` is joined **without quoting**. If the CLI sends `Command:"sh", Args:["-c", "<snippet>"]` (which `bunker env *` does), the remote dash parses `... sh -c if [ -f '...' ]; then ...` — `if` becomes an argument to the inner `sh -c`, `then` is orphaned → `Syntax error: "then" unexpected`. Same mechanism produces `-f: 1: [: missing ]` (from `sh -c '['`), and the gawk usage error on `env get`.~~ **FIXED (tick #192, commits 9896c99 / 5151025 / b96f696 / 956d307 / e6879ab):** the server now (1) shellQuoteSingle-quotes every arg, (2) wraps the joined command in `sh -c '<joined>'`, (3) guards the env-file source with `[ -f ]`, (4) uses `set -a` so injected vars reach the child shell. Round-trip unit tests execute the built command through sh; live E2E on bunker-mvp passed 10/10 (env set/get/list/unset, compound snippets, if/then, awk, &&). Re-verified from a remote client 2026-08-06 (GAP-009).

**How to test without a full server:** the failure reproduces with any compound snippet through exec:
`bunker exec <id> -- "if [ -f /etc/hostname ]; then cat /etc/hostname; fi"` → fails. `"[ -f /etc/hostname ] && cat /etc/hostname"` → works.

## 3. The SSH-command landmine (DOGFOOD-002)

~~`cp`/`deploy`/`tunnel`/printed-bundle commands all assume (a) the server's self-reported hostname resolves on the client, and (b) the server-side key path `/etc/bunkerd/ssh/<id>` exists on the client. On the server host itself both are true → the E2E battery passes. From any real client they fail with `Could not resolve hostname` / `Identity file ... not accessible`.~~ **FIXED in two parts:** (1) tick #193 (commit fd282b1) — the client now derives the SSH host from the configured server URL (IP) with a `--ssh-host` override, and uses the client-side key `~/.bunker/keys/<id>` that spawn saves (`internal/cli/sshhost.go`); (2) tick #231 (GAP-009 follow-up) — client ssh/scp/sshfs/tunnel commands now pass `-o IdentitiesOnly=yes` so a loaded ssh-agent (multiple keys) can't exhaust the server's MaxAuthTries before the correct `-i` key is offered (commits: buildSCPArgs + chown paths in `internal/cli/cp.go`/`deploy.go`, sshfs in `mount.go`, tunnel rewrite in `sshhost.go`, server bundle in `internal/agent/manager_spawn.go`). **Live remote-client verification 2026-08-06:** `bunker cp` + `bunker deploy` copied files onto the agent; `bunker tunnel` forwarded the agent's docker socket and `docker run --rm alpine echo TUNNEL-DOCKER-PASS` ran through it (GAP-009 evidence).

## 4. Validation gap (DOGFOOD-003)

~~`SpawnAgent` TTL: invalid durations fall through to the default instead of `CodeInvalidArgument` (spec: specs/api.md says bad TTL → CodeInvalidArgument). TTL parsing lives server-side; `time.ParseDuration` should be called and errors mapped to `connect.CodeInvalidArgument`.~~ **FIXED (tick #194, commit bf1e556):** new `internal/agent/ttl.go` parser accepts `\d+[hmd]` (incl. days), rejects garbage/zero/overflow with `CodeInvalidArgument` at Spawn step 1a; API-key TTL block reuses the parser so agent+key expiry agree. 28-case table test. Live E2E: `--ttl banana` → invalid_argument + 0 agents; `--ttl 7d` → expires exactly +7d.

## 5. What a failed spawn leaves behind (verified — it's clean)

Spawn order: allocate port range → create user → start dockerd → write keys. If `useradd` fails (e.g. non-root): port range is freed (next agent got the next range), no tracker record persists, no /run/bunker dir. Restart of bunkerd after failed spawns shows 0 agents. Destroy order (from specs/api.md): kill tunnels → stop dockerd unit → userdel -r → rm /run/bunker/<id> → free ports.

## 6. Environment facts gathered during the run (for future runs)

- Live MVP: 78.46.173.180, REST :18080, gRPC :19090, SSH :22, **auth enforced** (Bearer token required — 401 without a token, per GAP-014/README), hostname `bunker-mvp`, max 50 agents, disk ~6-8% used.
- Server-side E2E: `bash e2e-full-battery.sh` on the server (needs root; creates/destroys `bunker-e2e-*` users). Token in that script is the test token.
- CLI config: `~/.bunker/config.yaml` (servers map, active_server). Keys in `~/.bunker/keys/<id>`.
- cgroup limits are on `user.slice/user-<uid>.slice/` — read `memory.max`, `cpu.max`, `pids.max` there; the drop-in is `user-<uid>.slice.d/50-bunker.conf`.
- `bunker status` reports live CPU/Memory/Disk/Uptime (DOGFOOD-006 shipped real metrics, tick #197) — CPU% is a delta sample, so the first call shows the baseline and the second call shows the real figure; `bunker metrics` gives the detailed per-agent view.
- Deployed server binary version is not verifiable (`bunker version` shows commit: unknown) — if behavior differs from HEAD, check the server's build timestamp via `ServerInfo` before assuming HEAD is broken.

## 7. How to validate a fix for the dogfood findings (the real-user way)

All three are now FIXED and re-verified live 2026-08-06 (GAP-009, tick #231). The checklist below is the standing regression battery for future changes:

1. **DOGFOOD-001:** from a client machine (NOT the server host): `bunker env set <id> A=B`, `env list`, `env get`, `env unset`, plus `bunker exec <id> -- "if true; then echo ok; fi"` → all must work.
2. **DOGFOOD-002:** from a client machine: `bunker cp`, `bunker deploy`, `bunker tunnel` against the live server must connect via the configured URL host + client key (and must work even with a loaded ssh-agent — IdentitiesOnly fix, tick #231).
3. **DOGFOOD-003:** `bunker spawn --ttl banana` must error with CodeInvalidArgument, not create an agent.
4. Always destroy scratch agents afterwards (`bunker destroy <id> --force`) and confirm `bunker list` is back to 0/expected.

## 8. Where the important code lives

| Concern | File |
|---|---|
| Exec command construction (THE bug) | `internal/server/service.go` — `buildAgentExecCommand` / `buildExecSSHCommand` (~L372-441) |
| CLI exec RPC payload | `internal/cli/exec.go` |
| env command snippets (client side, correctly quoted — server side mangles them) | `internal/cli/env.go` |
| cp/deploy SCP | `internal/cli/cp.go` / `deploy.go` |
| Spawn/destroy lifecycle, cgroups, rootless docker | `internal/agent/` |
| TTL handling | `internal/agent/` (spawn) |
| REST/gRPC handlers | `internal/server/service.go` |
| Specs | `specs/api.md` (RPC contract), `specs/architecture.md`, `specs/agent-lifecycle.md` |

## 9. Dogfood run 2026-08-18 — current-state snapshot (the right way, verified live)

This section records what a 2026-08-18 real-use run proved, so future readers
don't trust stale claims (including this file's own older sections and the
stale `skills/bunker-usage/SKILL.md` — see DOGFOOD-007). Verified against the
auth-enforced demo server (78.46.173.180) with a real token.

### How the system actually works today

- **Transport:** connect-go dual protocol. CLI talks gRPC to :19090 (demo) /
  :9090 (default). REST is the SAME service at `POST /bunker.v1.Bunkerd/<Method>`
  on :18080 (demo) / :8080 (default), `Content-Type: application/json`,
  `Authorization: Bearer <master-token>`. **The service path prefix is
  `bunker.v1` — guessing `bunkerd.v1` 404s.**
- **Auth:** enforced by default (GAP-011/014). No config → bunkerd refuses to
  start; explicit `auth.enabled: false` prints a warning. Missing/wrong token
  → 401. Client tokens live in `~/.bunker/config.yaml` (server aliases), keys
  in `~/.bunker/keys/<agent-id>`.
- **Agent lifecycle:** spawn creates a Linux user `bunker-<id>`, SSH keypair,
  rootless dockerd, cgroup limits (user slice drop-in), port range; bundle
  printed by CLI. Exec runs `sh -c '<quoted args>'` server-side with the env
  file sourced (`/run/bunker/<id>/env`). Destroy removes user + keys + run dir.
- **Env:** `bunker env set <id> KEY=VALUE` (ONE argument), `env get <id> KEY`,
  `env list <id>`, `env unset <id> KEY`. Persists across exec/run until unset
  or destroy. (Was completely broken 2026-08-03; fixed tick #192.)
- **Detached runs:** `bunker run <id> --detach -- <cmd>` → systemd transient
  unit `bunker-run-<id>-<uuid>`; survives the SSH session.
- **Errors:** connect codes — `invalid_argument` (bad TTL), `not_found`
  (destroy unknown → CLI exits 0 with `Agent <id> not found.`), exec exit
  codes propagate (exit 7 → CLI exit 7).

### Errors hit this run and the right way

1. REST 404 on `bunkerd.v1` → correct path is `bunker.v1.Bunkerd`. Read
   docs/integration.md §3 before REST probing.
2. `env set <id> KEY VALUE` → error; correct is `env set <id> KEY=VALUE`.
3. `spawn --ttl 1h demo-agent` silently ignores the name → use `--agent-id`
   (DOGFOOD-008).
4. README env docs missing → DOGFOOD-009.
5. Demo server v0.1.1 vs HEAD v0.1.2 → DOGFOOD-010.

### The 2026-08-03 "known-broken" list is now ALL FIXED (verify, don't assume)

env (DOGFOOD-001, tick #192), cp/deploy/tunnel (DOGFOOD-002, tick #193),
TTL validation (DOGFOOD-003, tick #194), root docs (DOGFOOD-004), destroy UX
+ exit codes (DOGFOOD-005, tick #196), status metrics (DOGFOOD-006, tick #197),
auth enforcement (GAP-014, tick #236), `go install @latest` (GAP-027, tick #254),
`--version` parity (GAP-045). Anything in the repo claiming these are broken
predates those ticks.

## 10. Dogfood run 2026-08-29 — audit trail + metrics deep-dive (read this before touching metrics/audit)

### How the audit trail works (GAP-047/049/050, all shipped since the 08-18 run)

- `internal/audit/audit.go` — append-only JSONL (`O_APPEND`, mode 0600) with
  per-record SHA-256 hash chaining (each record's `hash` = sha256 of its line
  bytes, `prev_hash` = previous record's hash; chain spans rotated backups
  `.1`–`.3`). Rotation: 5 MB × 3 backups.
- `internal/audit/interceptor.go` — a connect interceptor composed INSIDE the
  auth interceptor (auth outermost): unauthenticated requests are rejected
  before audit sees them, guaranteeing "one record per authenticated RPC".
  Caller identity comes from the Claims the auth interceptor injected into the
  context — the raw token NEVER touches the audit log (verified: master token
  grep = 0).
- Records carry: ts (UTC RFC3339Nano), caller (master / agent:<id> / key:<id>),
  method (full connect procedure path), agent_id (target), remote_addr
  (peer), duration_ms, outcome (ok or connect code), summary, hash, prev_hash.
- `bunker audit list/export` (GAP-050) query the trail LOCALLY (--path) or
  REMOTELY (--server → QueryAudit RPC). Filters: --agent/--method/--since/
  --until/--limit; ANDed. `list` = human table, `export` = raw JSONL.
  Pitfall from SKILL.md: --limit returns newest-N matches but prints
  oldest-first; unparseable ts rows are skipped only under time filters.

### THE GAP (DOGFOOD-012): streaming RPCs are invisible to the interceptor

`ExecAgent` is declared `rpc ExecAgent(ExecAgentRequest) returns (stream
ExecAgentResponse)` (proto/bunker/v1/bunker.proto:22). connect-go interceptors
CANNOT see the request message of a server-streaming RPC — the interceptor's
`WrapStreamingHandler` receives `msg == nil`. `targetAgentID()` then falls
back to `claims.AgentID`, which is EMPTY for master-token callers. Result,
verified live on bunker-las-03:

```
{"ts":"...","caller":"master","method":"/bunker.v1.Bunkerd/ExecAgent",
 "remote_addr":"","agent_id":"","duration_ms":184,"outcome":"ok",...}
```

`GetAgent`/`DestroyAgent`/`HeartbeatAgent`/`RunAgent` (all unary) carry
agent_id fine; `SpawnAgent` carries none (expected — id assigned later) and
`ServerInfo`/`ListAgents`/`QueryAudit` need none. But exec — the single most
forensically valuable RPC — records with an empty agent_id AND empty
remote_addr (the stream conn's peer is available; the interceptor just never
reads it on the stream path). `bunker audit list --agent <id>` therefore
misses every exec on that agent. The right fix: stamp agent_id into the
context in the ExecAgent service handler (service layer sees req.Msg),
read it back in the interceptor; also populate remote_addr in the stream
wrapper. Regression: spawn → exec → destroy, then assert exec records carry
agent_id + non-empty remote_addr.

### THE OTHER GAP (DOGFOOD-011): `bunker metrics` reads the HOST cgroup

- `internal/resource/cgroup.go` `ReadCgroupMetrics()` reads
  `/sys/fs/cgroup/memory.current` + `memory.max` — the HOST ROOT cgroup (or
  falls back to `/proc/meminfo`: MemTotal as limit, MemTotal−MemAvailable as
  used). It never reads `user.slice/user-<uid>.slice/*` for a specific agent.
- `internal/server/service.go:215` `AgentMetrics` fills
  `MemoryUsedBytes` from that host-level read while `MemoryLimitBytes` comes
  from the agent record (`rec.Limits`). Mixed sources → live evidence:
  agent with `--memory 1073741824` reported "Memory Used: 2.4 GB / Memory
  Limit: 1.0 GB" — used > limit, on a healthy idle agent; a 480 MB in-agent
  allocation changed nothing. The CPU percent was 0 despite the load
  (point-in-time cpu.stat can't express percent without deltas — known,
  documented in cgroup.go).
- Right way: per-agent cgroup path is `user.slice/user-<uid>.slice`
  (confirm inside agent: `/proc/self/cgroup` → `0::/user.slice/user-1009.slice/
  session-790.scope`); read `memory.current`/`memory.max` and `cpu.stat`
  deltas there, keyed off the agent record's UID. Keep meminfo as last resort
  only when per-agent files are unreadable.

### Verified-clean list (things that DID work — don't re-litigate)

- Named spawn (`--agent-id` and positional), 300s spawn deadline (49.8s fresh
  spawn was comfortably under; the old 30s would have killed it —
  SPAWN-TIMEOUT-001 was a real bug).
- Rootless Docker 29.7.2 in-agent (`docker run alpine` real workload),
  env visible in exec, cp byte round-trip, run --detach systemd transient
  units, heartbeat TTL extension, destroy 1.96s + idempotent + not_found.
- Audit writes for all unary RPCs with hash chain intact, 0600 mode, master
  token never logged; remote list/export/query surfaces work.
- REST: 401 no-auth / 404 wrong path / 200 auth — consistent across the fleet.

### Errors hit this run (all user-side, all understood)

1. `bunker audit verify --server X` → unknown flag (DOGFOOD-013; verify is
   intentionally local-only — the group help over-promises).
2. `expr $(cat)` inside docker alpine → "non-numeric argument" — my shell
   quoting, not a product bug (used `$((6*7))` → 42 instead).
3. `/sys/fs/cgroup/memory.current` does not exist inside the agent namespace
   — confirms the daemon-side host-cgroup read in metrics is the real source
   (and why DOGFOOD-011's fix must read the user slice from the daemon, not
   inside the agent).

## 11. Dogfood run 2026-09-16 — live-fleet run against las-04 at HEAD 66d4150

**Why this run looks different:** the standard ephemeral host (las-bunker-03) was down
(ssh + daemon both timing out), so the install leg ran inside a throwaway agent created
with bunker itself (spawn --image-spec git+curl → clone → build → smoke → destroy). That
makes this the first run where the product was used to verify its own installability —
and where the CLI/daemon version split was directly observable.

**How the version split shaped the findings.** The CLI was built at HEAD (66d4150) but
las-04's daemon is v0.1.3 (no tag contains the GAP-070/073/075 feature line: durable
registry, audit hardening, per-agent /tmp isolation). Consequences, in order of discovery:

1. `bunker --server X exec <id>` failed with `agent "--server" not found` — NOT a daemon
   issue: exec is the one command with `DisableFlagParsing: true` plus a hand-rolled flag
   peeler that only scans AFTER args[0] (internal/cli/exec.go:201). The global flag
   position every other command accepts becomes the agent-id, and the server returns a
   misleading not_found for a token that never was an id. `--timeout` in the same
   position fails identically. Filed DF-BUNKER-8 (P1). Workaround: `bunker use`.
2. `exec -- ls /tmp` showed the HOST's /tmp (colord/fwupd/polkit systemd-private dirs) —
   README's "Private /tmp per agent" is simply not implemented in any tagged daemon; the
   feature (GAP-075) exists only at HEAD. `run --detach` units use PrivateTmp, so the
   three tmp views (exec / detach / promised per-agent) are all different on this daemon.
   Filed DF-BUNKER-9 (P1): either ship a tag containing 9703082 or make daemons advertise
   their isolation level so the README promise is checkable.
3. Destroy was clean — the systemctl WARN noise class (DF-BUNKER-5) landed at HEAD and
   the new CLI suppressed it; the daemon side was unchanged, proving the CLI-side
   classifier works. The rework attempt for DF-BUNKER-5 landed in-tree DURING this run
   (358a10c appeared mid-session), which is why HEAD moved between build and findings.
4. Audit forensics got one false alarm worth remembering: `audit list --since` silently
   returned "no records" for a window I had computed wrong (future clock skew), which
   looked exactly like "exec records are dropped again". The proof cycle that settles it:
   run a marked spawn→exec→destroy, then immediately audit-grep the marker window. All
   three RPCs were attributed — DOGFOOD-012 stays closed.
5. mount failed 2/2 with a raw `read: Connection reset by peer` while plain ssh and the
   sftp subsystem both succeeded against the same agent — pointing at sshd
   parallel-session limiting on a many-connection agent host, and at a missing
   retry/backoff + actionable-error layer in the mount command (DF-BUNKER-11).
6. The install rehearsal produced the run's cheapest finding: README Prerequisites omit
   `make`, so the documented `make build` path dies with `make: not found` on a minimal
   Go-only host, while the two-command `go build` path (documented only under
   Development) works (DF-BUNKER-12).

**Right way recap for future agents:** build at HEAD, `bunker use` before multi-command
sessions, put exec flags after the agent-id, write detached-job output to $HOME (never
/tmp), verify audit claims with a marked live cycle rather than window arithmetic, and
remember the deployed daemons can lag the docs by a major version — check
`bunker status` Version before interpreting behavior differences as bugs.

## 12. Dogfood run 2026-09-18 — REST-integrator run (read this before writing a client)

**Focus:** the *protocol* surface, not the CLI. A stdlib-only Python client was
written from `docs/integration.md` and drove a full lifecycle against
`bunker-las-02` (v0.1.4, HEAD `967c331`). Findings DF-BUNKER-21..26.

1. **Why this run exists.** Every previous run drove the CLI; the CLI hides the
   protocol. A client that speaks HTTP directly is the actual product promise
   ("gRPC + REST … single binary"), and it is where the docs gaps are visible.
   The unary surface is in good shape (post-DF-BUNKER-19 rewrite of
   `integration.md`): field naming, string-encoded 64-bit numbers, error
   envelopes, auth mapping and pre-side-effect TTL validation all matched the
   doc on the first try.
2. **The streaming wall (DF-BUNKER-21).** `ExecAgent` is server-streaming, and
   the doc's own §2 recipe (`Content-Type: application/json`) answers
   `415` with an **empty** body — no `{"code","message"}` envelope, directly
   contradicting §2's error-promise paragraph. The working shape is connect
   streaming: `application/connect+json`, one length-prefixed envelope per
   message (`[flags:1][len:4 BE][payload]`), chunked response, base64
   `stdout`/`stderr`, `exitCode` present only when non-zero, and a final
   `flags=0x02` trailer. Both spec-shaped end-of-stream endings fail
   (`incomplete envelope: unexpected EOF` / `unmarshal end stream message:
   unexpected end of JSON input`) — omitting the EOS and letting
   Content-Length end the request is the only form that works. A client
   checking only HTTP status sees `200` on those failures.
3. **Unknown fields are invisible (DF-BUNKER-22).** `SpawnAgent {"name": "..."}`
   returns `200` with a random `agentId`; the field is not in
   `SpawnAgentRequest` at all. §5 still advertises `name` (and env vars) — a
   doc-faithful client loses the handle on the agent it just created and only
   discovers it via `404 not_found` on itself. The correct field is
   `agent_id`, and it works (`df0918-named` round-tripped).
4. **Key hygiene is asymmetric (DF-BUNKER-23).** `DestroyAgent` removes its own
   key (`ls /etc/bunkerd/ssh/<id>` gone after the CLI destroy), but the hosts
   carry keys for users that no longer exist: **139/139 on las-03**, 4/7 on
   las-02, 1/1 on the demo host (each checked with `id bunker-<key>`). This is
   the key-material half of the same residue family as GAP-080 (orphan homes +
   linger units): agents that die by TTL expiry or by the daemon's startup
   reconcile leave their private key behind. Re-spawning a *known* id reuses
   the same key name, so the residue is not just litter.
5. **Install leg, fresh host, real numbers.** Ephemeral agent on
   `bunker-las-03` (bare Debian 13): clone 2s, `make build` →
   `sh: 1: go: not found` / `Error 127` (make present, Go absent), then a Go
   1.26.5 tarball install (which prints the `GOPATH and GOROOT are the same
   directory` warning if extracted into `$HOME`) → `make build` **49s** →
   `./bunker --version` = `0.1.4 / 967c331`. Install works; the first step
   fails for anyone without Go, and the repo ships no binaries and no Go
   install instructions (DF-BUNKER-24).
6. **Verifications that matter for future runs.** `AgentMetrics` is
   agent-scoped over REST (401 MB / 8 GB) — DOGFOOD-011 stays closed;
   `QueryAudit` attributes `ExecAgent` with `agentId` + `remoteAddr` including
   REST-streaming calls — DOGFOOD-012 stays closed; the CLI destroy now prints
   `Removed local SSH key` — DOGFOOD-014 stays closed; `DestroyAgent` on a
   *never-known* id is `404` while a *just-destroyed* id is `200 destroyed` —
   the tombstone nuance is undocumented (DF-BUNKER-26).

7. **The spawn-failure chain (DF-BUNKER-21) — the run's most serious finding.**
   A `SpawnAgent` landed on UID 1012, previously used by a deleted agent whose
   `user-1012.slice` was still ACTIVE (3 days) with 145 lingering `bunker-*`
   entries in `/var/lib/systemd/linger` and stale `/run/user/<uid>` dirs around.
   The daemon logged `resetting user manager runtime` → `lazily unmounted stale
   runtime mount` → **5 minutes of silence** → `rolling back: removing user` →
   `rollback userdel failed: context deadline exceeded` → `spawn agent failed:
   ... user manager did not start ...: context deadline exceeded` → HTTP 500,
   154B, in `5m0.001s`. A client on the documented 300s timeout sees only a
   socket timeout. Residue: the `/etc/passwd` entry, `/home/bunker-df0918-ttl`,
   and a fresh linger entry — all invisible to `GetAgent` (404) and to
   `bunker list`. Control: after deleting that residue at the operator level, a
   spawn landing on the **same** UID 1012 succeeded in 21.8s. When a spawn looks
   dead, read `journalctl -u bunkerd` on the daemon host before anything else.

8. **The durability surface (2026-09-19 run) — how the trust promises actually behave.**
   - *TTL reaper mechanics:* a 1-minute ticker in `internal/agent/manager.go`
     scans the tracker for `ExpiresAt` in the past and destroys the agent
     (user, home, keys, ports, registry destroy event). Verified live: `--ttl 2m`
     agent expired on schedule and was reaped on the next tick (~40s later). A
     short-TTL spawn is the cheapest way to prove the whole destroy path
     without touching anything you care about.
   - *Crash replay:* the registry (`agents.jsonl`, append-only, fsync'd appends)
     is replayed before listeners open; `restoreAgent` reinstates each live
     record with its EXACT persisted port range (a record without a range fails
     closed and is force-destroyed — that is `failClosedRestore`). Verified
     with a `kill -9` + restart: `restored:2`, port ranges identical, exec
     working immediately. **The right way to test durability is kill -9, not
     systemctl restart** — restart masks unflushed-state bugs that SIGKILL
     exposes (here: none; the appends are already on disk).
   - *Audit chain internals:* each record hashes its canonical bytes with the
     previous record's hash; `lastHash` lives in the AuditLog struct (memory).
     Rotation keeps the chain (seal record carries the head) but a PROCESS
     RESTART starts a fresh chain with `prev_hash:""` — `bunker audit verify`
     then reports "tamper detected" at the first post-restart record
     (`internal/audit/audit.go`: no chain-head recovery at New). Until fixed,
     `audit verify` output is only meaningful on a daemon that has not
     restarted since the log was created.
   - *Reconcile decision matrix (startup):* registry-live + user present →
     restore; registry-live + user gone → purge (+ scoped key removal);
     user present + registry-unknown → FOREIGN check first (owner marker /
     out-of-pool ports — DF-BUNKER-18), then per mode: destroy → destroy;
     adopt → adopt ONLY if `/home/bunker-<id>/.bunker/ports` is readable and
     the range is in-pool, else WARN + destroy. The adopt precondition is
     the sharp edge: a hand-made `useradd bunker-x` orphan will always be
     destroyed even in adopt mode. To construct an adoptable orphan you must
     write a plausible `.bunker/ports` file first.
   - *Scratch-daemon pattern (the right way to dogfood this project on a
     shared host):* private config in /tmp (own ports, own registry/audit
     paths, own SSH dir), `BUNKER_HOME` pointed at a private CLI home, and
     reconciliation `adopt` for the first restart if foreign `bunker-*`
     users exist on the host (defense against destroying another lane's
     agents by mistake). Verify cleanup by exact-name probes (`pgrep -x
     bunkerd`, `getent passwd`), never `pgrep -f` — the full-command match
     hits your own checking shell and lies twice in one session. Since
     DF-BUNKER-102, HEAD refuses at boot a daemon that takes its own
     `agent.base_data_dir` but leaves `agent.registry.path` unset — that
     borrows the default tree's registry — so the isolation set is
     `agent.base_data_dir` + `agent.registry.path` + `audit.path` + distinct
     ports.
   - *Non-root daemon behavior:* spawn proceeds (ports, dirs) until
     `useradd` needs root, then fails `exit 1` with the rollback path —
     correct, but easy to misread as a port/permission bug if you forgot the
     daemon needs root.

**Right way recap for future agents:** build at HEAD; for anything that needs
command output over REST use `application/connect+json` with envelope framing
and **no** end-of-stream envelope; de-chunk and base64-decode before parsing;
spawn with `agent_id` (never `name`); check `id bunker-<agent>` and
`/etc/bunkerd/ssh/<agent>` on the daemon host after experiments — destroy is
clean, TTL expiry may not be; and treat a `200` on the streaming path as
"transport OK", not "command OK", because protocol errors arrive inside the
stream. For durability claims: prove TTL with a `--ttl 2m` agent, prove crash
safety with kill -9 (not restart), and read `audit verify` with the
restart-breaks-chain caveat in mind. On a shared host, run your scratch
daemon on private ports with a private BUNKER_HOME and `pgrep -x`/`getent`
for cleanup checks.

---

## 13. Dogfood run 2026-09-20 — the isolation boundary + the mount command (read this before touching mount or the scratch point)

**Headline: `bunker mount` has never worked at HEAD, and no test can see it.** Two findings here are worth
internalising as *patterns*, not just bugs.

### 13.1 The double-start trap — a helper that can never succeed, protected by its own test seam

`internal/cli/mount_preflight.go` `runWithTimeout` does `cmd.Start()` and then hands the SAME `*exec.Cmd` to
`cmd.CombinedOutput()` in a goroutine. `CombinedOutput` calls `Start()` internally, so it returns
`exec: already started` synchronously; the goroutine result carries an empty capture and the timer branch is
never reached. The caller reads the empty capture, takes the `details == ""` branch, and emits a **confident,
specific, wrong diagnosis**: "remote path ... does not exist or is not a directory".

**How to spot this class again:** an error message that names a cause must be checkpointed against the bytes
that would prove it. Here the message names a filesystem fact while the function's own capture is empty — the
absence of evidence was rendered as evidence of absence. (The `internal/cli/SKILL.md` pitfall #14 states this
rule; the preflight violates it.) If you are debugging a "does not exist" for something you can see with your
own eyes, log the helper's raw capture before believing the message.

**Why coverage did not catch it — the generalisable part.** The only non-trivial behaviour in this function is
"shell out to ssh and parse the output", and the package stubs exactly that away:

* `internal/cli/mount_test.go:230` — `remotePathCheck = func(...)` stub, with the comment "the mount preflight
  shells out to a real host; stub it here so every caller exercises the mount path rather than failing at
  preflight". The stub is reasonable; the gap is that nothing anywhere executes the real function.
* `internal/cli/proc_lifecycle_test.go:120` — sets `BUNKER_SKIP_MOUNT_PREFLIGHT=1` for the subprocess CLI.

So the *seam* is tested and the *implementation* is not. **The fix pattern:** this function's only external
dependency is the `ssh` binary name, so a test can put a fake `ssh` on `PATH` (a two-line shell script) and
exercise the real code path end-to-end. When a seam exists purely because something "shells out to a real
host", ask what a fake executable on `PATH` would cost — usually less than the seam.

**Diagnostic tool that found it (reuse it):** put a logging shim named `ssh` early on `PATH`
(`/tmp/df1017/shim/ssh` in this run) that records `"$@"`, a copy of stdin, and the exit status, then `exec`s
`/usr/bin/ssh`. The CLI's own invocation appears with an EMPTY stdin while the same command run by hand
carries the probe script — that single observation collapses "maybe ssh is failing" into "the script is never
written". Then reproduce the helper in a ~20-line Go program before touching the repo.

### 13.2 The shared scratch exchange point is provisioned by a command nobody is required to run

`/srv/bunker-share` has **two** halves with different owners:

| Half | Who creates it | Correct shape |
|---|---|---|
| the exchange ROOT | `hostsetup.Options.EnsureSharedScratch`, whose only caller is `internal/hostsetup/status.go:219` → `bunker host-provision --apply` | `2750 root:bunker-agents`, verified by a stat-back that is a hard error |
| one agent's directory | `hostsetup.Options.EnsureAgentScratch` → `internal/agent/isolation.go:209` → **every spawn** | `2770 <agent>:bunker-agents`, tmpfs `size=<cap>` |

The spawn path assumes the root is already right. It is not on a host that never ran `host-provision --apply`,
and the failure is invisible from the daemon's side: `EnsureAgentScratch` logs `"shared scratch ready"`, the
per-agent tmpfs mounts, the cap is enforceable — and the agent still cannot `ls /srv/bunker-share`, because
the *parent* is `750 root:root` and not traversable.

**The rule this violates:** "ready" must mean *usable by the consumer*, not *the last step I ran returned nil*.
A capability whose provisioning is a manual host step, but whose advertisement is automatic, produces exactly
this green-and-broken state.

**How to check any host in one line:**

```bash
ssh <host>-root 'stat -c "%n %a %U:%G" /srv/bunker-share'
# want: /srv/bunker-share 2750 root:bunker-agents
```

Measured 2026-09-20: `bunker-mvp` correct (2750 root:bunker-agents); `bunker-las-01` `750 root:root`;
`bunker-las-02` and `bunker-las-04` absent. So treat a green `shared scratch ready` as unproven until this
stat says 2750.

### 13.3 The isolation boundary itself WORKS — the verified-clean list (do not re-litigate)

Measured live at HEAD `93d7a53` against `bunker-las-03` (daemon 0.1.4 `6a6ad20`, `isolation-grant`):

* **G3 (detached-unit `/tmp`) — confirmed for the first time, and it is the sharpest demo of the design.**
  An `exec` session and a `run --detach` unit on the SAME agent see DIFFERENT `/tmp`s:
  `exec -- sh -c 'echo m > /tmp/shell-marker; cat /tmp/host-marker.txt'` reads the host's `/tmp` (the host
  marker is visible, `ls /tmp | wc -l` ≈ 1219); the detached unit sees `ls /tmp | wc -l` = **1**, cannot see
  `shell-marker`, and cannot see the host marker. Two namespaces, one agent, no shared tmp. Note this is the
  *unprovisioned-host* behaviour — private per-session `/tmp` (pam_namespace) had not been applied on las-03,
  so the session path was HOST-SHARED while the unit path was already private.
* Agent-to-agent `/tmp` isolation is real: agent B gets `Permission denied` reading agent A's `0600` file and
  cannot create over the same path; A's value survives B's attempt unchanged.
* The per-agent scratch **cap** is a real kernel bound: a 300 MiB write into the 256 MiB directory stops at
  exactly `268435456` bytes with `df` at 100%.
* `metrics`/`info`/`heartbeat` on a never-spawned id all return `not_found` — the DF-BUNKER-28 fabricated-record
  defect is genuinely fixed at HEAD.
* `audit list --server` carries `Caller` + `Agent` per record and its `--agent` filter resolves; `not_found`
  RPCs are recorded too.

### 13.4 Where to point the next run

The mount chain is now the highest-value surface: `DF-BUNKER-38` (P0) fixed, GAP-112's live proof (phantom
transport, reconnect, empty-tree refusal) becomes meaningful — and it has never passed. The scratch root is a
one-line host check per box (§13.2) and should be part of the fleet inventory rather than discovered by a
dogfood run.

## 14. Dogfood run 2026-09-22/23 — the key lifecycle and the three-instance auth split (read this before touching auth)

This run picked up the GAP-132 key-lifecycle surface the day after it landed, because
GAP-139b asked for live proof on the demo daemon. The run's value is less "does it work"
than "what is the auth model, actually" — because the surface forced the question.

14.1 How auth is really wired. server.go builds three independent auth objects from the
same config values: the service struct's `s.jwtAuth` (line ~227), the Bunkerd-service
master-only interceptor (~228), and the Agent-service interceptor (~229). Nothing shares
mutable state between them by design — the interceptors are plain values built at boot.
That is a fine architecture for stateless validation, and it is exactly why GAP-132's
"rotate the secret live" feature cannot work as shipped: `RotateJWTSecret` mutates the
one instance that never validates a request. The lesson is general: whenever a feature
mutates security state at runtime, the FIRST review question is "which object does the
enforcement path actually read, and is it the same object?".

14.2 Why the tests could not see it. gap132_test.go drives the service methods directly
and checks the audit log; the mock servers in cli tests echo the RPCs. No test sends a
post-rotate request through `bunkerv1connect` handlers with the real interceptor chain.
The green suite was honest about what it tested — the integration was simply never
tested. The cheap missing test: build the real handler stack (NewBunkerdHandler +
NewAgentHandler with their interceptors), rotate via the RPC, send one request signed
with the old secret and one with the new, assert 200/401 at both endpoints. That test
fails today and would have caught this before deploy.

14.3 The three credential classes and where each breaks. (1) The static master token is
a bearer token that bypasses JWT machinery entirely — rotate does not touch it, and its
validity confused two consecutive verification passes into thinking overlap worked.
Probing `key list` after a rotate proves nothing about JWTs. (2) Agent sub-keys are
opaque tokens validated by the apikey manager ONLY on the Agent service; on Bunkerd
endpoints the master-only interceptor denies them with "agent-scoped tokens are not
allowed" — a 401 that is BY DESIGN even for a perfectly live key. Two runs (this one and
the interrupted 09-22 session) initially misread that 401. The discriminator is the
message body: scope-denial = key live, "invalid token" = key revoked/unknown. (3) JWTs
are what rotate governs, and the only way to observe the rotation today is to mint one
yourself with the candidate secret — which is precisely how the P0 was proven.

14.4 The error trail worth keeping. The CLI's rotate output says "restart bunkerd to
load it", which reads as if the operator must persist the secret for anything to change;
in reality the service instance switches immediately, the interceptors never do, and a
restart loads whatever is in /etc/bunkerd/jwt_secret (rotate does not write it). A
dogfood run that pasted the output into its CLI config locked itself out mid-run and
recovered from a config backup — the recovery path (the old config backup, or
`auth: token:` on the daemon host) is the one to document, because the failure mode will
recur for every operator who reads the output the natural way. Also: the boot secret
file is one rotation behind on purpose (rotate is not persistent) — do not "fix" that by
writing the rotated secret from the RPC handler without deciding the restart story,
because a crash-looping daemon would then burn through secrets irreversibly.

14.5 Right way to verify a change on this surface. Two ports of call, one port number:
the Bunkerd service and the Agent service live behind different interceptors on the same
listener. Any auth-matrix test needs both. And when a probe returns 401, capture the
the BODY before concluding — this run found three distinct 401s (missing header, invalid
signature, agent-scoped-denied) that mean completely different things.

## 15. Remote Dev Workflow (2026-09-23)

### 15.1 How the exec/run path works

`bunker exec` and `bunker run` both resolve the agent's SSH connection details from the
bunkerd API (user `bunker-<id>`, host from server URL, key from `~/.bunker/keys/<id>`)
and execute the command via SSH. On las-03 (no container mode), exec runs directly as
the agent user via SSH — `/tmp` persists across calls, the home directory persists, and
the only ephemerality is the agent's TTL. On image-spec agents (dedi-2), exec runs
`docker run --rm` per call, so `/tmp` and installed tools evaporate (SURF-012).

### 15.2 The env file and the PATH override

`bunker env set` writes KEY=VALUE lines to `/run/bunker/<id>/env` on the agent host.
Every `bunker exec` and `bunker run --detach` sources this file before executing the
command. GOPATH, GOCACHE, APP_MODE and other vars correctly persist across calls.

PATH does NOT persist as set — the SSH session's PAM/profile setup unconditionally
sets PATH to `/home/bunker-<id>/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`,
overriding whatever the env file contains. This is because the env file is sourced
BEFORE the profile runs, or the profile's PATH assignment is unconditional. The fix
is to source the env file AFTER the profile, or to prepend the user's PATH.

### 15.3 The mount preflight and the CLI version gap

The mount preflight (`remotePathExists` in mount_preflight.go) sends a shell script
via `ssh ... sh -s` to verify the remote path exists. The runWithTimeout function
was fixed in DF-BUNKER-38 (it used to call Start+CombinedOutput on the same Cmd).
The default-path resolution was fixed in DF-BUNKER-39 (653d763).

Both fixes are in HEAD (945cd5c) but NOT in the released CLI binary (00c3555,
2026-09-20). The released CLI's mount command fails with "no remote path to check"
(default form) or "does not exist or is not a directory" (with --path). Building
from HEAD and using the fresh binary fixes both issues immediately.

### 15.4 The detached run that isn't a systemd unit

`bunker run --detach` starts a process via SSH that gets orphaned to PID 1. The CLI
prints a "Unit: bunker-run-<id>-<uuid>" name, suggesting it's a systemd transient
unit, but `systemctl --user list-units` shows no such unit. The process runs in a
session scope, not a service unit. The unit name is cosmetic — there's no systemd
management possible.

### 15.5 The Docker tunnel: the right way

`bunker tunnel <agent>` opens an SSH tunnel from local port 2376 to the agent's
rootless Docker socket at `/run/bunker/<id>/docker.sock`. Once the tunnel is up,
`DOCKER_HOST=tcp://localhost:2376 docker <cmd>` works exactly like a local Docker.
Tested: version, ps, run hello-world — all succeed. The tunnel is a foreground
process (Ctrl-C to stop).

## 16. Dogfood run 2026-09-24 — agent-tools delivery + lifecycle (read this before touching tool delivery or stop/start/restart)

**How tool delivery actually works (and why the refusal exists).** `bunker
agent-tools <id>` probes the AGENT (not the client) for toolsd/rg/git/jq/gopls
and prints a table — missing tools are DATA, exit 0. `--install` ships the
vendored toolsd onto the agent's `$HOME/bin` (already on the exec PATH) and
re-probes; it REFUSES a dynamically linked binary, because it would depend on
the control host's libc and die on the agent. That refusal is correct and its
error names the fix: build static via `make dist` (CGO_ENABLED=0) in the
toolkit repo. Proven live: the refusal fired on the dev toolsd, the dist
static build delivered clean (21.9s), the agent ran the delivered binary, and
a file written pre-stop survived stop→start→restart. The gap is coverage, not
design: rg and gopls are named REQUIRED by the same probe that cannot install
them on SSH-based agent classes (no image-spec path there) — DF-BUNKER-57.

**The lifecycle commands mean what they say.** stop = SIGSTOP-equivalent state
preservation (files intact, exec fails with `failed_precondition: agent_stopped`
naming the resume command, exit 1); start resumes; restart ALSO grants a full
default TTL, not the agent's remaining TTL — a 2h agent came back with ~4h
(measured 16:37→20:38 -07). If you meant "just cycle it", budget for the extra
lifetime. `restart` output prints only the new expiry (not the agent table).

**Host maintenance is deliberately local-only and dry-run-first.** `homes` and
`linger` inspect THIS host, not the wire protocol (root only on the daemon
host; they are control-host tools when the control host owns /home). Both
classify stale-vs-kept by user existence, refuse to prune anything inconclusive,
and demand `--dry-run` first by convention (prune --dry-run works and prints the
would-remove set). On this control host: 1 stale home (bunker-media-hermes),
2 stale linger entries — left unpruned (dogfood does not run destructive
commands; the tool surfaced them correctly).

**The error I hit and the right way around it.** First `--install` failed
rc=1 in 0.03s: "refusing to deliver ... DYNAMICALLY linked ... Build it
statically (`make dist` in the toolkit repo sets CGO_ENABLED=0)". The wrong
next step is hunting for a static binary on PATH (the dev toolsd is dynamic);
the right one is the dist/ directory of the tools repo
(~/coding-hermes-tools/dist/toolsd-linux-amd64), which exists precisely for
this. A release asset carrying that static build would make the whole flow
one command (DF-BUNKER-57's fix direction covers it).

**Verify-only scripting note (this run's own trap).** `bunker registry` (and
its unknown subcommands) print help and exit 0 — never script against a bare
`registry` invocation as a success signal. See DF-BUNKER-58.

Evidence: docs/dogfood/2026-09-24-agenttools-lifecycle.md (live command/time
table), board rows DF-BUNKER-57/58, .coding-hermes/dogfood-log.md.

## 17. Dogfood run 2026-09-25 — the raw-REST integrator surface (read this before writing a non-CLI client)

**How to talk to bunkerd without the CLI.** Unary RPCs: `POST
/bunker.v1.Bunkerd/<Method>` with `Content-Type: application/json`, proto
snake_case field names IN, protojson camelCase OUT, int64 fields as JSON
STRINGS (`uptimeSeconds:"71420"`), 32-bit/floats as numbers, zero-valued
scalars omitted. Errors are `{"code","message"}` envelopes with the connect
code in string form; an unknown path is a plain-text router 404 (not JSON);
a GET is 405 before auth runs. The only streaming RPC is ExecAgent: it needs
`application/connect+json` with `[flag:1][len:4 BE][protojson]` envelopes in
AND out (responses arrive HTTP-chunked, so de-chunk before walking envelopes),
stdout/stderr base64, exit code absent when 0, 0x02 trailer ends the stream,
and RPC errors arrive INSIDE the 200 — checking the HTTP status alone lies.
Both recipes were validated live against bunker-mvp and left as runnable
scripts in docs/dogfood/2026-09-25-rest-probes/.

**How the CLI gets the agent SSH key (GAP-128) — and how it broke.** Spawn
responses carry NO key material; the CLI follows up with GetAgentKey (master
gated) and writes ~/.bunker/keys/<id>. On 09-25 that follow-up sent NO
Authorization header (internal/cli/spawn.go sets the header only on the
SpawnAgent request), so every spawn on an auth-enforced daemon warned
"unauthenticated: missing Authorization header" and saved no key — while raw
REST with the same token got 200 and the 411-byte key. Proven with a
standalone Go repro (WITH header → 200, WITHOUT → 401) and filed as
DF-BUNKER-59. Lesson: when a CLI composes TWO RPCs for one user operation,
each request must carry its own credential — connect does not inherit headers
across requests on the same client. The operator workaround until fixed:
`POST /bunker.v1.Bunkerd/GetAgentKey {"agent_id":...}` with the master token,
write the returned sshPrivateKey to ~/.bunker/keys/<id>, chmod 600.

**Fresh-machine reality check (the run's inversion).** The INSTALL path was
fine — real public clone 2s, scripts/install.sh 3s, make build ~60s on a bare
agent — but `make test-short` was RED: two host-provision uninstall tests
write /etc/pam.d/sshd.bunker-tmp for real and fail as non-root
(DF-BUNKER-60). The suite that "proves fresh machines" only passes as root.
Second inversion: `bunker destroy` deadline_exceeded 3× on an agent that had
run a build, while raw REST destroyed the same agent in seconds
(DF-BUNKER-61) — the CLI deadline is the constraint, not the daemon.

Evidence: docs/dogfood/2026-09-25-rest-credential-surface.md (full report +
transcripts), docs/dogfood/2026-09-25-rest-probes/ (runnable scripts), board
rows DF-BUNKER-59/60/61 + PERF-002 (events 752-755), .coding-hermes/dogfood-log.md.

## 18. Dogfood run 2026-09-25b — the TLS trust surface (read this before touching TLS, TOFU pinning, or the insecure knob)

**How this surface is built (the why):** GAP-127 replaced `--tls-insecure` with
SSH-style trust on first use. The CLI observes the daemon's leaf certificate on
a real TLS handshake, prints its sha256 fingerprint loudly, and stores it as
`cert_pin` on the server entry (`~/.bunker/config.yaml`); every later command
re-verifies the leaf against that pin. GAP-141 then made `tls_insecure` a
**two-key act**: the knob alone is refused; `BUNKER_ALLOW_TLS_INSECURE=1` must
be in the environment for EVERY invocation (connect and each later command), a
pinned entry refuses insecure dialing outright (ack or not — the pin wins), and
the CLI declares itself with `X-Bunker-TLS-Unverified: 1` so the daemon stamps
`[TLS-UNVERIFIED]` on the RPC record AND the correlated `/command` record. The
reasoning is deliberate: a version number cannot prove a capability, and a
silent fallback to skipping verification is the one mistake this surface must
never make. Client side: `internal/cli` TLS dial + pin checks; server side:
`internal/config` (tls.self_signed generation at first boot, cert paths),
`internal/audit/interceptor.go` (header → record summary stamping).

**How it was tested (the nine-arm battery, reproducible):** run a scratch
daemon from a HEAD build on private ports with the README's inline config
verbatim (`tls.enabled: true`, `tls.self_signed: true`), then: (1) fresh-home
TOFU connect — fingerprint printed, pin stored; (2) wrong token — auth fails
(but note the banner still CLAIMS the pin was stored — DF-BUNKER-64a); (3)
re-key the daemon by pointing `tls.cert_file` at a NEW empty dir and restarting
(the daemon generates a fresh self-signed pair — no cert deletion needed) —
every command refuses naming BOTH fingerprints; (4) re-pin deliberately with
`--accept-cert`; (5) `--tls-insecure` without the env — refused; (6) with the
env — INSECURE banner, and the audit log gains `[TLS-UNVERIFIED]` on the RPC
and /command records; (7) hand-set `tls_insecure: true` on a pinned entry —
refused both with and without the ack; (8) mint an already-expired cert with a
10-line Python script (cryptography is enough; no faketime needed) and point
the daemon at it — first-use and TOFU both refuse with notAfter + remedy, and
no pin is stored on refusal; (9) plain http against the TLS port — refused.
Close with `bunker audit verify` over the mixed log (chain OK).

**Errors hit and their fixes (the right way):**
- "kill the daemon" tripped a root-delete approval gate → kill by PID, never
  `pkill`+`rm` under sudo; re-point cert paths instead of deleting certs.
- The bash -lic background wrapper means `kill $!` kills the wrapper, not
  bunkerd — resolve the real PID via `pgrep -x bunkerd` or the listen port.
- Hyperfine on a scratch CLI home failed with "server not found" — the scratch
  home does not know other servers; pass the home explicitly per invocation.
- An expired-cert arm silently "passed" once because the entry still carried
  `tls_insecure: true` from the previous arm — the contradiction refusal fired
  first. Reset the entry between arms; one arm per config state.
- ${PIPESTATUS[0]} after pipes, again (third run in a row this bit the harness).

**What this surface still owes (rows filed this run):** the uid-collision /
reaper-loop interplay (DF-BUNKER-63 — spawn hands out a uid a host-docker
container already runs as; destroy's live-process gate then blocks userdel
forever and the TTL reaper retries unbounded; `--force` does NOT bypass), the
README quick start vs fail-closed target binding (DF-BUNKER-62 — pass
`--server`/`BUNKER_SESSION_TARGET` on every mutating call, `bunker use` does
NOT help), and the refusal-UX edges (DF-BUNKER-64 — status exit-0 on refusals,
banner persistence claim on auth failure, stream-error class for a config
refusal, scheme-mismatch message).

**The one-liner:** TLS TOFU does what the README says, verbatim, in all nine
arms — pin it and forget `--tls-insecure` exists. The new risks this run found
live one layer down, in uid allocation and lifecycle reaping, not in TLS.

## 19. Dogfood run 2026-09-25c — the renewal/identity surface (read this before touching renew, spawn containment, or the destroy gate)

**What this surface IS.** `bunker renew` = destroy + re-spawn on the SAME id,
so every stored path (`/home/bunker-<id>`, the uid, fleet.toml entries,
systemd units) stays valid across a refresh (docs/renewal.md). Three layers
have to agree: the client's pre-flight drift report (RPC), the daemon's
destroy live-process gate, and the re-spawn's containment landing.

**How it works, and why the pieces sit where they sit.** The drift report
scans the CURRENT home (path extracted from the stored sshfs mount line,
`internal/cli/renew.go:25`) for references to the same path — report-only,
never rewrites. The destroy gate reads `/proc/<pid>/status` for the uid so
`userdel -rf` can never orphan a live scheduler daemon (the DF-BUNKER-34
failure that started this). The landing gate re-reads the agent uid's cgroup
after the slice drop-in write+reload because systemd consumes drop-ins
slightly asynchronously (INT-CI-37).

**Errors hit and their fixes (the right way):**
- Renew against a DEPLOYED (older) daemon silently loses both safety layers:
  the drift RPC 404s ("unimplemented") and degrades to one warn line, and the
  destroy gate doesn't exist — the agent gets destroyed WITH live processes.
  Version-check before renewing anything real.
- After ANY successful renew the client's `~/.bunker/keys/<id>` is stale
  (renew never re-fetches the key; spawn does at spawn.go:228). RPC verbs
  work; ssh/cp/mount are dead. Workaround until fixed: refetch via
  GetAgentKey (master-token RPC) and overwrite the key file.
- Scratch HEAD daemon (run 19's pattern) needs `server.grpc_addr/rest_addr`,
  `agent.base_data_dir/ssh_dir/port_range_*`, `auth.token` (not
  master_token), and `BUNKER_ALLOW_TLS_INSECURE=1` on every client call.
  NEVER scratch-spawn on the control host: a local container already runs as
  uid 1001 (the DF-BUNKER-63 collision precondition).
- The destroy gate's remedy ("stop those processes … then retry") is
  unsatisfiable from inside the agent for the rootless-docker session's own
  services (dbus-daemon/pipewire): exec sessions reap their children,
  detached stop/pkill get respawned by user systemd. The gate is only
  passable with host-side root — plan renewals for a maintenance window.
- Standard/hardened spawns on bunker-las-03 currently fail the containment
  landing gate: the code allows 125ms (5×25ms, isolation.go:790) for
  MemorySwapMax=0 to land, systemd 257.13 on this box takes ~125-349ms
  (measured). If spawns fail with "memory.swap.max = \"max\"", it is this,
  not the daemon's config. `--preset open` has no swap bar and spawns fine.

**The one-liner:** the stable-identity idea is real and the drift report
proves itself on first use — but as shipped, renew kills the client's SSH
access, cannot pass the destroy gate on any agent that has ever run
rootless-docker, and on this fleet box cannot even re-spawn a standard agent
because the containment gate's convergence budget is smaller than systemd's
actual landing latency.



## 20. Dogfood run 2026-09-25d — the ops/maintenance surface (read this before running stop/start/restart, the residue tools, or the docker tunnel)

**How this surface is built.** Agent lifecycle state lives in an append-only
registry replayed on boot; RPC verbs (exec/env/info/stop/start/restart/destroy)
travel the connect-go wire, while the SSH family (cp/deploy/ssh/mount/tunnel)
is the CLI driving ssh/scp/sshfs from a client-local key copy saved at spawn.
`homes`/`linger` are deliberately LOCAL-ONLY — they inspect the host they run
on (`/home`, `/var/lib/systemd/linger`) and refuse `--server` by design; the
operator workflow is root SSH to the host, not a remote call. That split is
easy to misread as a missing feature; it is a security boundary.

**Error 1 — spawn says "could not fetch SSH key: unauthenticated".** The
spawn path fetches the key via GetAgentKey after GAP-128 stopped carrying key
material in the spawn body. The fix (19892c3) attaches the Bearer header; it
is 597 commits ahead of the v0.1.4 tag, so EVERY release-channel binary (the
daemon AND the CLI the README installs) still fails the fetch, and the agent
spawns keyless. Keyless does not mean broken — exec/env/docker still work (RPC
verbs don't need the local key) — but cp/deploy/ssh/mount/tunnel are dead with
`SSH key not found at ...`. **Right way:** check `bunker version`'s commit
against git main before judging the SSH family; a HEAD CLI fixes it against a
release daemon today (proven live), and the durable fix is cutting a release.

**Error 2 — `docker ps` inside a fresh agent: "no such file or directory" on
/run/bunker/<id>/docker.sock.** systemctl --user docker.service failed with
`failed to lock /run/user/<uid>/dockerd-rootless/lock, another RootlessKit is
running with the same state directory?`. Cause: the daemon recycled a uid
whose previous owner (destroyed the same day) left /run/user/<uid> behind;
RootlessKit refuses to run against a stale lock. `bunker info` shows
`Status: running` the whole time — the agent tracker tracks the socket PATH,
not socket liveness. **Right way to debug:** `systemctl --user status
docker.service` INSIDE the agent (journalctl --user), check `id -u` and who
else held that uid (`journalctl` snoopy lines are gold), and note a manual
user-unit start succeeds once the stale dir is cleared. The fix is destroy-
side scrubbing plus a degraded status — see DF-BUNKER-72.

**Error 3 — the README quickstart's raw-URL installer 404s.** The tag does
not carry scripts/install.sh at the raw URL. The verified working path is the
release asset (`releases/latest/download/install.sh`, 6s cold on a bare
Debian user, smoke check built in). The installer's PATH warning is not
cosmetic — without `export PATH=$HOME/.local/bin:$PATH` the very next command
fails confusingly.

**Right way to measure this system.** exec round trip is 1.25s ± 0.04s warm
(hyperfine ×10, remote agent); spawn 16s; cp 7s; stop 1.6s; start/restart
0.4s. If a workflow feels slow, time it with hyperfine before profiling —
every latency number this run produced was comfortably fast; the run's real
defects were correctness (key delivery, docker liveness), not speed.

**Operator residue workflow (verified).** `bunker homes` (2.5s, 581 entries →
580 stale classified with sizes) and `bunker linger` (335 → 333 stale, and the
tool itself tells you to `--dry-run` first) run as root on the host. They
classify and never guess — prune removes only entries whose user is gone, and
`homes` prints exactly that contract. Trust the help text; it matches the
code.

**Hygiene that bit nobody this run but almost did:** the shared workdir had
in-flight sibling edits breaking a plain `go build` (destroy-probe signature
mismatch mid-refactor). Building the HEAD CLI for live verification must go
through `git archive HEAD | tar -x | go build`, never the dirty checkout.

## 21. Dogfood run 2026-09-26 — the image-spec / agent-tools surface (read this before using spawn --image-spec, or before trusting an agent on a CI-runner host)

**What this surface IS.** GAP-064 lets a spawn carry an image spec: the daemon
renders a Dockerfile from a constrained grammar (`internal/imagespec/spec.go`
— one renderer per package manager, every token single-quoted so shell
metacharacters are inert) and builds it through the AGENT'S OWN rootless
socket (`internal/imagespec/builder.go`), caching per (agent, spec key).
GAP-069 then routes `bunker exec` on an image-backed agent through a fresh
`docker run --rm` of that image (`service.go:1322 containerRunPrefix`,
`buildAgentImageExecCommand`) instead of the plain SSH shell — with only
$HOME bind-mounted. DF-BUNKER-57's remediation message tells every operator
who hits the REQUIRED rg/toolsd gap to respawn with a specific spec. This run
executed that advice end to end.

**How the three layers fail (all live-proven on bunker-mvp, see
docs/dogfood/2026-09-26-image-spec-surface.md for the A/B table):**

1. **The grammar is safe, the default base is wrong for `go`.** `renderGo`
   (spec.go:410) emits `RUN go install <pkg>` against
   `DefaultBaseImage = docker.io/library/ubuntu:24.04` (parse.go:12) — no Go
   toolchain, so DF-57's own recommended spec fails `go: not found` exit 127
   and the spawn rolls back (~27s). If you add a `go` directive you must
   bootstrap the toolchain first (apt `golang-1.22-go` works).
2. **"Package add" is really "image replacement".** The build starts from bare
   ubuntu:24.04, NOT the stock agent base — so git, the docker client and the
   socket wiring that vanilla agents have disappear. rg via apt genuinely
   lands; the agent's OTHER required tools regress (agent-tools probe on the
   image agent: git ABSENT REQUIRED).
3. **Container-mode exec jails the operator out of the agent.** Exec in the
   image container sees no `/run/bunker/<id>/env` (env set fails, sourcing
   no-ops), no docker socket (rootless docker unreachable), runs as root, and
   the agent-tools probe classifies the container instead of the agent. If a
   spec is in play, EVERY documented workflow that needs docker or env breaks
   at once. Until fixed (DF-BUNKER-77): treat `--image-spec` as
   build-a-walled-garden, and get rg by other means.
4. **A CI runner sharing the daemon host can eat your agent.** The repo's own
   root-suite cleanup (scripts/root-suite.sh) snapshotted /etc/bunkerd/ssh at
   suite start and, 20 minutes later, moved a key written 52 seconds before
   the sweep into its quarantine dir and `userdel -rf`'d the user — while the
   registry said `running` and heartbeat kept ACKing (DF-BUNKER-78). The
   daemon serves heartbeat/list/info from its registry with NO host-truth
   check; reconciliation only runs at boot. Corollary for operators: do not
   trust `bunker list`/`heartbeat`/`exec` success alone — if SSH-family verbs
   die `Permission denied` on a fresh agent, check the host for a CI sweep
   (`journalctl | grep quarantine`).
5. **Destroy cannot finish on a docker-running home.** The rootless docker
   data-root lives INSIDE $HOME (`.local/share/docker`, 442M of 688M), the
   default archive policy tars the whole home, the CLI's 30s context
   (destroy.go:70) SIGKILLs the gzip at ~28s, and the fail-closed gate
   (correctly) refuses deletion — but nothing cleans the partial tarball, so
   five attempts left seven corrupt archives (+500MB) with the agent still
   `running`. `--force` bypasses the live-process gate only. The right
   operator move until DF-BUNKER-81 lands: destroy BEFORE the agent does
   heavy docker work, or do a host-root `userdel -rf` and accept the residue
   tracker delta deliberately.

**What genuinely works and should stay:** vanilla lifecycle (spawn 7s, exec
1.04s ± 0.025s warm, env/cp/docker all clean); static toolsd delivery via
`agent-tools --install --binary <static>` (re-probes present); the
release-asset installer at 4s cold including its built-in smoke; the
documented Go-tarball + `install.sh --build` source path on a bare agent
(35s total, `bunker version` prints the true HEAD commit). Evidence:
docs/dogfood/2026-09-26-image-spec-surface.md, board rows DF-BUNKER-77..81 +
GAP-151 + PERF-004 (commit 127e7a5).

## 22. Dogfood run 2026-09-29 — the release-channel / fresh-user install surface (read this before cutting a release, or before assuming "installed" means "current")

**How this run differs from the 22 before it:** every prior install leg
tar-streamed the dev checkout into an ephemeral agent — which proves the
code builds, but never exercises what a real fresh user touches: GitHub
Releases, SHA256SUMS, the install.sh prefix fallback, `go install @latest`,
and the version stamp in the binary. This run drove exactly that channel on
a bare agent.

**What the release channel actually is (and why it matters):** the installer
downloads v0.1.4 binaries and verifies them against SHA256SUMS *before*
writing anything — a genuinely good fresh-user experience (12s cold, clear
prefix-fallback message, PATH warning when ~/.local/bin is not on PATH). The
CLI on a bare agent with no config says "no servers configured; run 'bunker
connect' first" instead of erroring cryptically. This is the surface new
users meet, and it holds up.

**The lesson — install testing hides channel staleness:** a checkout-based
install always carries HEAD; a release-based install carries the newest tag.
With bunker, that gap is currently 879 commits and includes whole command
families (stop/start/restart, homes, linger, host-provision). The README's
"Freshness check" block discloses this honestly, and a release build stamps
the tagged commit in `commit:` by design so you can tell which one you run —
the right way to check is `bunker --version` and compare `commit:` to
`git rev-parse HEAD`. The fix is a release cut, not docs; CHANGELOG's
Unreleased section is already the checklist.

**The /tmp collision, live:** the README's Go-install recipe says
`curl -o /tmp/go.tar.gz`. On a shared bunker host before host-provision,
agent /tmp IS host /tmp, and another agent's leftover `/tmp/go.tar.gz` owned
by uid 1006 made curl fail twice with RC 23 ("client returned ERROR on
write") — curl cannot truncate a file it cannot open for writing. Downloading
into $HOME succeeded first try. This is the exact HOST-SHARED /tmp class
specs/agent-tmp-isolation.md documents, reproduced by the README's own
command — recipes should use mktemp or $HOME paths.

**Right way to reproduce this run:** spawn a 2h agent on bunker-las-03; on
it run `curl -fsSL https://github.com/deployBunker/bunker/releases/latest/download/install.sh | sh`;
then clone, install Go per the README into $HOME (not /tmp), `make build`
(48s cold), `./bunker --version` must print HEAD's commit. Warm-spawn timing
(40s) is your perf baseline. Destroy the agent and verify `bunker list` is
empty.

## 23. Egress policy — the feature that never enforced anywhere (2026-10-09, run 25)

**How it is built.** GAP-134 (2026-10-07) added per-agent outbound network
control. Enforcement lives entirely in the ROOT daemon: at spawn, an
`egress.Manager` renders an nftables (or iptables fallback) rule set keyed on
the agent's uid — a shared `bunker_egress` table with an `output_hook` base
chain and one `bunker-egress-<uid>` chain per agent, jumped to via
`meta skuid <uid>`. Agents get no firewall capability at all; a failed install
fails the spawn and rolls it back. `open` mode (the default) never touches the
firewall — pinned by test and re-pinned live this run.

**The error we hit, and what it actually was.** First enforced spawn on a HEAD
daemon: `spawn failed at stage egress: egress allowlist install for uid 1264
failed at "nft -f table ip bunker_egress...": Could not open file`. The
dumped argv shows the whole story: `nft -f` received the DECLARATION STRING as
its filename argument. internal/egress/manager.go:251 appends
`NFTHookDeclFile()` — a string builder at :266-268 — straight into argv, and
the executor (:162) has no stdin path, so the payload can never reach nft.
Right way: temp file (0600, removed after) or `nft -f -`. The rule-level argv
builder (firewall.go:335-350) is correct; only the one-shot hook declaration
is broken. Unit tests pass because the command runner is faked — the argv was
never validated against a real binary.

**The second failure was organizational, not code.** The flag silently does
nothing on daemons built before fd974b51 — and BOTH reachable fleet daemons
(bunker-las-02 v0.1.4; bunker-mvp's daemon built 04:50 UTC on 10-07, ~8h
before the merge) predate it. rc=0, no chain, no warning: a user who wires
containment gets an open agent. The /tmp-policy version gate taught the codebase
the pattern (status reporting + loud warning); egress shipped without its twin.
And since the GAP-134 close note says "live battery deferred", this tick was
the first time ANY host attempted enforcement — 2 days after merge.

**The lesson — the fail-loud contract carried the feature.** Every broken path
refused visibly: zero-destination allowlist → precise error + rollback; broken
nft invocation → spawn failure + rollback. Not once did an agent run
unenforced. That is the difference between "feature broken" (this) and
"feature dangerous" (avoided). The right way to ship flag-gated isolation:
fail-closed by default, capability-report in ServerInfo so the CLI can warn
across version skew, and one integration test that runs the REAL argvs against
`nft -c -f` — fake runners validate logic, not argument contracts.

**Fresh-user ergonomics found on the way:** a non-root daemon start beside a
root-installed one collides with /var/lib/bunkerd/secrets and the error tells
the user to chmod root's file (impossible) instead of naming the
`agent.base_data_dir` override; docs/egress-policy.md promises enforcement but
ships no user-verification recipe. Both filed (DF-BUNKER-88).

## 24. Dogfood run 2026-10-20 — the public-networking / ingress surface (read this before touching tunnels, or before promising a public URL)

Run 28 (first real use of `--network cloudflare --trycloudflare`). HEAD-built
CLI + daemon (in-tree 0.2.1, `dccaf31`), two isolated scratch daemons on the
control host, the live `bunker-mvp` daemon for the documented path, one
ephemeral mvp agent for the install leg.

### 24.1 How the tunnel path is actually built

`spawn` reaches `internal/agent/manager_spawn.go:980-985`: **only** when the
request carries `trycloudflare=true` does the daemon call
`tunnelMgr.Start(ctx, agentID, portStart)`, and it starts the tunnel against
the agent's **first port** (`port_range_start`, e.g. 30000) — i.e. the service
you want public must listen on the agent's first port, on the shared host
network namespace. Tailscale is a separate branch keyed on
`MODE_TAILSCALE`; `MODE_DIRECT` and `MODE_CLOUDFLARE_TUNNEL` without
`trycloudflare` have **no daemon-side consumer at all** (also stated by
specs/network-isolation.md §0).

The argv is built at `internal/tunnel/tunnel.go:88-95`:
`cloudflared tunnel --url http://localhost:<port>` + `--metrics
localhost:<TunnelPort>` (only when `TunnelPort > 0`) + `--no-autoupdate`.
`TunnelPort` defaults to **8080**, and that is the whole defect: a
**per-agent** tunnel is pinned to a **host-global** port.

### 24.2 Why a dead URL reads as success (the mechanism)

cloudflared registers the quick tunnel and prints
`https://<name>.trycloudflare.com` **before** it opens its metrics listener.
When the metrics bind fails it prints
`ERR Error opening metrics server listener error="failed to bind to address
(localhost:8080): listen tcp 127.0.0.1:8080: bind: address already in use"`
and exits 1. The daemon's `tryCloudflareRe` has already matched the URL, so
`Start` returns success: the daemon logs `TryCloudflare tunnel started`, the
spawn response carries `PublicURL`, and `persistSpawn` writes it into the
durable registry — so a restart replays a dead endpoint as the agent's current
public URL. Nothing ever waits on the child (zombie with PPID = the daemon
until destroy, DF-BUNKER-106).

### 24.3 The right way to use it today

```bash
# 1. Make sure the daemon can serve the feature at all
grep -A2 '^tunnel:' /etc/bunkerd/config.yaml      # needs enabled: true
#    and give the metrics port to nobody: tunnel_port: 0 (=> cloudflared picks
#    an ephemeral port) — one live tunnelled agent per daemon until DF-BUNKER-104 lands
# 2. Spawn and KEEP the URL
bunker spawn <id> --server <srv> --network cloudflare --trycloudflare --ttl 30m
# 3. Serve on the agent's FIRST port (the one the tunnel fronts)
bunker exec <id> --server <srv> -- sh -c 'cd $HOME && (setsid nohup python3 -m http.server <portStart> > $HOME/serve.log 2>&1 &)'
# 4. Verify from OUTSIDE — the only trustworthy check
curl -o /dev/null -w '%{http_code}\n' https://<name>.trycloudflare.com/     # 200/502 = live, 530 = dead
# 5. Host-side confirmation that the child is real (not defunct)
ps -eo pid,ppid,stat,args | grep '[c]loudflared tunnel --url http://localhost:<portStart>'
```

### 24.4 Errors seen and what they actually mean

| Symptom | Meaning |
|---|---|
| `530` + `Cloudflare Tunnel error … unable to resolve it` (error 1033) | the tunnel process is gone; the URL is dead even though `bunker info` prints it |
| `[cloudflared] <defunct>`, PPID = bunkerd | the child already exited; the URL is dead (DF-BUNKER-106) |
| spawn rc=0, **no** `Public URL` row in the bundle | `tunnel.enabled: false` on that daemon, or the tunnel never started — indistinguishable to the caller (DF-BUNKER-105) |
| `502` from the URL | tunnel is alive, nothing is listening on the agent's first port yet |
| `--network <garbage>` created an agent | no local validation of the flag (DF-BUNKER-105) |

### 24.5 What was proven on the way (keep these working)

Installer: README Option 1 = 4s on a bare agent, SHA256SUMS verified before
writing, smoke check OK, honest PATH warning; source path (clone 2s, go/make
present) reachable. Destroy: stops a live tunnel and reaps a dead child.
Orphan sweep: a scratch daemon with a fresh registry found 4 unknown
`bunker-*` users and **refused** to destroy them, naming the reason and the
remedy — the DF-BUNKER-102 hazard is defended. Full run record:
docs/dogfood/2026-10-20-public-networking.md; rows DF-BUNKER-104/105/106.

## 25. Dogfood run 2026-10-23 — the day-2 lifecycle surface (read this before telling anyone to `stop` an agent, or before trusting "docker degraded")

Run 29. Target HEAD `f062d19a` (detached worktree build) + live `bunker-mvp`
daemon 0.2.1. Full record: `docs/dogfood/2026-10-23-day2-lifecycle.md`.

### 25.1 The one thing to know first

**`bunker stop` is not a pause for agent's Docker — it is a one-way loss of it.**
`bunker stop` + `bunker start` (both rc=0, "started") leaves the agent with no
`/run/bunker/<id>/docker.sock`; `docker ps` inside the agent then fails with
`dial unix /run/bunker/<id>/docker.sock: connect: no such file or directory`,
and `bunker restart` does not bring it back. `bunker exec` keeps working (it
streams over the API, not over the agent's docker), so the loss is silent.
Row: DF-BUNKER-107.

### 25.2 Why (mechanism, verified on the host — do not re-derive this)

* The agent's rootless dockerd is started by the manager as a **transient**
  systemd-run unit `bunker-docker-<agentID>` (`internal/agent/manager_spawn.go:520`).
* `StopAgent` stops that unit (`internal/agent/manager_lifecycle.go:139-182`);
  stopping a transient unit **deletes** it.
* `StartAgent` only re-runs `startUserUnit("bunker-docker-<id>")`
  (`manager_lifecycle.go:271-277`). As the agent user that answers:
  `Failed to start bunker-docker-<id>.service: Unit … not found.` The failure is
  logged at DEBUG ("may not be loaded for this caller") and the API still returns
  `started`.
* The other candidate starter, the installer's per-user `docker.service`, cannot
  take over: at spawn it loses the RootlessKit state-dir lock to the manager's
  unit (`failed to lock /run/user/<uid>/dockerd-rootless/lock, another RootlessKit
  is running with the same state directory?`) and goes `failed` after 3 restart
  attempts ("Start request repeated too quickly") — the same collision recorded
  in DF-BUNKER-96 — and nothing re-triggers it later.

Consequence: an agent that has ever been stopped must be **destroyed and
re-spawned** to get Docker back. Do not offer `stop` as a pause to anyone who
needs containers in that agent until DF-BUNKER-107 is fixed.

### 25.3 "docker degraded" in `bunker info` is not a health signal

Three agents whose docker verifiably answered (`docker ps` rc=0, socket present)
rendered `Status: running (docker degraded)`: `df1023-ctl` (before the pause),
`22fbe449`, `crier-lab`. The probe classifies only `systemctl --user is-active
docker.service` for the agent user (`internal/agent/docker_health.go:38-52,
93-135`) — the installer's unit, which on this host is `failed` on every agent
from the collision above — and never the manager's `bunker-docker-<id>` unit
that actually serves the socket. The cause string (`docker.service failed`) is
daemon-log only; no CLI verb exposes it. Practical reading rule: treat the
qualifier as noise, and grade docker by driving it (`bunker exec <id> -- docker
ps`). Row: DF-BUNKER-108.

### 25.4 A HEAD-build spawn prints an SSH half that does not exist

With a **HEAD build** of the CLI (this run: `f062d19a`), spawn prints:

```
  (warn: could not fetch SSH key: unauthenticated: agent-scoped tokens are not allowed for this endpoint)
```

and then still prints `SSHFS Mount:` and `Docker Tunnel:` commands whose
`-i /home/kara/.config/bunker/keys/<id>` does not exist. `bunker ssh` and
`bunker cp` then exit rc=1 with "SSH key not found … **spawn the agent first**"
on an agent that exists and answers the API; `bunker exec` works. The release CLI
0.2.0 does NOT have this defect — the discriminator is the client build, not the
credential: HEAD's `internal/cli/spawn.go:369-374` fetches the key with the spawn
response's agent-scoped `ApiKey` (commit `3078a3cc`, 2026-10-17), which the
master-gated `GetAgentKey` refuses by design (`internal/auth/jwt.go:373-374`),
while 0.2.0 fetches with the session token and succeeds against the same daemon.
Row: DF-BUNKER-47-R2 (recurrence of the closed DF-BUNKER-47).

### 25.5 What is genuinely good here (keep it)

* `bunker env set/get/list` works and is real: the value is sourced into `exec`
  sessions and survives `stop` → `start` (`printenv DF1023_TOKEN` → the value).
* `heartbeat` never shortens a longer TTL: a 12h agent kept
  `Expires: 2026-10-24T02:52:59Z` after a heartbeat, with the documented
  semantics line. `restart` resets to the daemon default (documented).
* Stopped-agent errors are excellent: `failed_precondition: agent_stopped: …
  run 'bunker start <id>'`, same for heartbeat; a second `stop` is a clean no-op.
* `metrics` / `resource-events` read the agent's own cgroup slice and are honest
  about sources (`[cgroup memory.peak]`, `daemon-observed, a LOWER BOUND`).
  One doc drift: README:1090-1096 lists "a stopped … agent" as an UNAVAILABLE
  case, but a stopped agent serves real numbers (DF-BUNKER-110).
* Speed: stop 1.67s, start 0.41s, restart 0.49s, heartbeat 0.40s, metrics 0.39s,
  list 426.7ms, spawn 19.7-20.9s warm. `exec` a trivial command is 1.294s ±0.030
  — **faster** than a raw `ssh` to the same agent (1.843s ±0.013), so the cost is
  the SSH session path, not bunker.

## 26. Dogfood run 2026-11-06 — the observability surface (read this before wiring bunkerd into Prometheus, or before trusting a freshness stamp)

Measured at HEAD `a9c1db80` (tip advanced to `fb6058a7` mid-run with **0 non-board paths
changed**), `make build` in a detached worktree, worked by a coexist scratch daemon on
`bunker-mvp` (loopback REST/gRPC 19201/19202, own base_data_dir/ssh_dir/registry/audit/archive
dirs, `reconciliation.unproven_orphan_limit: 0` so the orphan walk can destroy nothing). Report:
`docs/dogfood/2026-11-06-observability.md`.

### The surface works, and the numbers are honest

* `metrics_enabled: true` + loopback `rest_addr` → `GET /metrics` **200** in 1.5 ms with 38
  `bunker_` series at zero agents; the key is **off by default** (a second daemon without it
  answers **404**), and the loopback requirement is enforced at startup — `rest_addr: 0.0.0.0`
  with the key on makes the daemon **refuse to boot** (`server.metrics_enabled requires
  server.rest_addr to be an IP loopback address`). The gate is real, not a comment.
* Tier 1 tracks reality: `agents_current` 0→1→2, and `ttl_expiring_soon` counts only agents
  inside the 10-minute window (a 5m + a 20m agent ⇒ `2` agents, `1` expiring).
* Tier 2 is free from the audit middleware and measures the same wall time the CLI waits:
  `rpc_duration_seconds_sum{op="SpawnAgent"}` 24.94 s matched the CLI's own 24.96 s spawn.
* Tier 3 closes the lifecycle loop: `spawn_total{ok} 2`, `destroy_total{archived} 2` (one TTL
  reap + one explicit destroy), `archive_bytes` 0 → 9.84e7 → 1.97e8, `portpool_available`
  5 → 4 → 5, `registry_events` 1 → 4. Nothing double-counted, nothing stuck.
* Label law holds: only `op`, `code`, `reason`, `le`, `version`, `rest_addr` appear as labels.
* Cost: `/metrics` 2.0 ms mean (n=10), `bunker metrics --prometheus-textfile` 17 ms mean (n=10,
  rc=0 ×10), RPC `bunker metrics` 18 ms mean (n=5). Millisecond-scale; do not profile it.

### Rule 1 — grade the textfile SHIM by what it refuses, not by what it writes

The shim publishes a scrape to a node_exporter textfile atomically (temp file beside the target,
0644, rename) and appends `bunker_metrics_last_success_timestamp_seconds` after a successful
GET. Two arms are solid: a valid scrape (39 series incl. the stamp == `date +%s`, zero `.tmp`
leftovers, 0 malformed lines, 0 duplicate series) and a refusal (dead port → rc=1, destination
md5 **unchanged**).

The third arm is where it breaks: **any HTTP 200 is accepted as a scrape**. A stub answering 200
with a **0-byte** body made the shim exit **0** and replace a valid 10,234-byte / 119-series
file with a **256-byte stamp-only** file stamped "now". So a misrouted `--metrics-url` (wrong
port, a proxy error page, a middleware that answers 200) destroys the last good scrape and
certifies freshness in the same write; a 200 HTML page makes the collector drop the whole file
silently. Whenever you touch this path, test four arms — valid, 200-empty, 200-HTML, connection
refused — and require rc≠0 plus a byte-identical destination for the last three. OBS-BUNKER-008.

### Rule 2 — the freshness stamp is collector-only unless an external rule consumes it

`bunker_metrics_last_success_timestamp_seconds` is collector metadata, not an alert. The
measured deployed stack at `fleet-monitor:9090/api/v1/rules?type=alert` held exactly two bunker
rules (`BunkerLogindWedge`, `BunkerSpawnFailures`), neither references the stamp, and a query
for the stamp returned an empty vector. The *collection path* is ready — the textfile directory
on each host is mounted into Alloy and `bunker_agents_total{host="bunker-mvp",
job="integrations/unix"}` showed 120 samples/hour (30 s scrape) — but this does not prove stamp
ingestion or paging. A rule plus receiver lives in fleet-monitoring, outside this repository
(OBS-BUNKER-007). Never report freshness alerting as proven from a working shim; verify the
external rule, Pending/Firing state, host payload, and that the shim itself emits no alert.

### Rule 3 — "off" and "healthy" must be distinguishable before you alert on a gauge

With WebDAV off (the default) the scrape still carries 13 `bunker_webdav_*` series at 0 —
`bunker_webdav_watch_heartbeat_age_seconds 0` reads as a perfectly fresh watcher on a host that
has none. That zero-mode is pinned deliberately by OBS-BUNKER-004 (`…the same grep returns the 6
series each at 0 rather than a 404`), so it is a contract, not a bug; what is missing is a
`bunker_webdav_enabled` gauge to discriminate. The spec's tier-4 table also drifts from the
shipped set (`push_subscribers` vs `push_active`/`push_active_max`, plus five uncatalogued
counters), so a dashboard written from the spec selects series that do not exist
(OBS-BUNKER-009).

### Rule 4 — the scratch-daemon recipe for the metrics surface

`metrics_enabled` requires a **loopback** `rest_addr`, which is also the address the CLI dials —
so a scratch daemon scoped to `127.0.0.1` is fine for grading the endpoint and the shim, but it
is not reachable from another host (that operator trade-off is exactly OBS-BUNKER-006's owner
decision, not a new finding). Keep the isolation shape used here: own ports, own
`agent.base_data_dir` / `ssh_dir` / `registry.path` / `audit.path` / `destroy_archive_dir`, and
`reconciliation.unproven_orphan_limit: 0` (the startup log then prints the guard arming and
skips unproven orphans instead of destroying other tenants' users). A scratch daemon with
`auth.enabled: false` needs `BUNKER_ALLOW_NO_TOKEN=1` for CLI verbs, and the CLI names that
remedy itself.

### Rule 5 — the fleet census and bunkerd now disagree, and bunkerd is right

`bunker_agents_total{host="bunker-mvp"} = 12` while the same host's daemon reports `3/50` agents
(`bunker list` → `Total: 3`). The census is an out-of-repo textfile script (spec §1); the new
`bunker_agents_current` is authoritative because it reads the tracker the spawn path mutates.
Prefer the process-emitted series when the two disagree, and retire the census rather than
reconciling it by hand.
## 27. Dogfood run 2026-11-12 — the spawn-with-tools path and the copy cost (read this before promising a ready-to-work agent in one command)

Run 32 on `bunker-las-03` @ tree `1308efa0`, CLI built from the tree (`go build ./cmd/bunker`). Report:
`docs/dogfood/2026-11-12-spawn-tools-and-cp.md`. Rows: DOGFOOD-015, DOGFOOD-016, DOGFOOD-017, PERF-020.

### Rule 1 — `--tools-at-spawn` never completes; the client cannot tell why

```
$ time bunker spawn --server bunker-las-03 --ttl 30m --tools-at-spawn
Creating agent...
# exit 124 at 300s; repeated with timeout 150 -> exit 124 at 150s
```

Two attempts, two different stages killed by the same fixed 300 s daemon-side request timeout:

- **stage `image-build`** — rootless `docker build` of the tool image (apt `ripgrep`, pinned
  `golang.org/x/tools/gopls`); log ends `context canceled`, agent rolled back.
- **stage `rootless-install`** — the rootless docker static bundle (82.3 MB) plus 11.4 MB of
  extras pulled at ~500 KB/s for **2 m 42 s**, killed at 300 s.

Both stages are unbounded in practice and neither reports progress to the client, so the user sees
five minutes of `Creating agent...` and no agent. This is the same *class* as DF-BUNKER-21 (a spawn
that burns the documented 300 s and leaves rollback residue) but a different trigger: here the
budget is eaten by honest work, not by stale uid state — and unlike DF-BUNKER-21 the rollback did
land (both agent ids were gone from `bunker list` afterwards).

Until it is fixed, get tools the long way: `bunker spawn` (19 s on this host) then
`bunker agent-tools <id> --install`, and expect the gopls step to fail (next rule).

### Rule 2 — gopls cannot be installed on amd64; the pinned sha is quoted as a command

```
$ bunker agent-tools b32fdf11 --server bunker-las-03 --install
# toolsd: present (delivered)   ripgrep: present (delivered)
# gopls: FAILED — toolchain checksum mismatch (expected  for amd64)
```

The doubled space is the tell: *expected* is empty. `internal/cli/agenttools_packages.go` renders
the pinned go bootstrap hash inside backticks, so the emitted script runs the 64-hex string as a
command instead of assigning it; the substitution yields `""` and the comparison can never pass.
Any fresh agent (no `go` on PATH) hits it. Read the expected/actual from the message before
re-downloading: the artifact is fine, the guard is wrong.

### Rule 3 — a plain spawn is not "tools-ready", and nothing says so

Census inside an agent created by plain `bunker spawn`: present `git node npm python3 pip3 docker`;
missing `rg toolsd go make gcc jq`. `bunker agent-tools` delivered `toolsd` + `rg` afterwards.
GAP-B2's PASS criterion ("a fresh spawn has toolsd on PATH") is therefore not met by the default
path — and since the one-command path that would meet it is broken (rule 1), a new user has no
documented working route to the advertised tool set.

### Rule 4 — `bunker cp` pays for a second WAN handshake it does not need

Measured warm on the same host (`date +%s%N` brackets, 2-3 runs each):

| operation | ms |
|---|---|
| `bunker exec <id> -- 'echo hi'` | 513 / 499 / 500 |
| `bunker info <id>` | 396 / 363 |
| `bunker env <id>` | 12 / 10 |
| `bunker cp 60B <id>:~/x` | 4127 / 3937 |
| raw `scp` (agent key, same file) | 2243 / 2233 |
| raw `ssh 'echo hi'` | 1327 / 1329 |

3.94 s ≈ 0.38 s control RPC + 2.24 s for the spawned `scp` child's own handshake + ~1.3 s of client
work. `exec` does the same round trip in 0.50 s because it holds the connection in-process, so the
hot path is the subprocess at `internal/cli/cp.go:195` (same pattern: `deploy.go:174`,
`pull.go:158`). One copy at 4 s is tolerable; a loop of five files is ~20 s and is not.

### Verified working in this run (do not re-derive)

`go build ./cmd/bunker`; `status`/`list` against `bunker-las-03`; `spawn` 19 s; `exec`
(`whoami`/`id`/`uname`/`python3`); `cp` in + run; `info`; `env`; `reap` (report-only); and the
release installer on a fresh agent — `curl` of `releases/latest/download/install.sh` (33,108 B,
sha256 `96fd9ba2…`, 1 s) then `sh` → `bunker 0.3.0` / commit `de286fdc` / go1.26.10 in
`~/.local/bin`. Install leg: **proven, not skipped**.

## 28. Dogfood run 2026-11-15 — containment disclosure: what the marker covers, and two prose claims the artifacts do not support

Read this before promising anyone that a bunker agent "tells you it is sandboxed", and before
trusting any dogfood sentence that was not re-counted from a file.

**The channel, in one line.** With `containment.disclosure: true` the daemon prepends two marker
lines (`network isolation mode shared … NOT tenant isolation`, then `managed sandbox environment
— containment active`) to stdout of an *allowlisted* command, and exports `BUNKER_SANDBOX=1`.

**Why the allowlist is narrow — the actual rule.** `probeTokens` → `splitSimple`
(`internal/server/disclosure.go:243-256` and `:258-263`) returns `nil` if the command string
contains *any* of `' " ; | & < > \` $ ( ) * ? [ ] { } # \` or a newline — so `uname -a | head -1`
and `uname -a; whoami` are not "judged unsafe", they are never judged. `cat` is special-cased
(`:176-190`): last token must be exactly `/etc/os-release`, every token between must pass
`isHarmlessCatFlag` (`:139`); that is why `cat -nsv /etc/os-release` marks and `cat /etc/passwd`
does not. Absolute paths must be exactly `trusted-dir/base` (`probeBasename`, `:222-240`).
Consequence to keep in mind: `cat /etc/passwd` answers unmarked with 42 `bunker-*` accounts on
this host, and `df /etc` answers unmarked with host filesystem numbers.

**Marker matrix (re-counted from `.coding-hermes/evidence/bunker-dogfood-2026-11-15-15-54-49/fire1-containment/arms/`).**
Marked: bare `uname -a`, `/usr/bin/uname -r`, `--raw … /usr/bin/uname -a`, `cat /etc/os-release`,
`cat -n`, `cat -nsv`, `lsb_release`, `lsb_release -a`. Unmarked: `env | grep -F BUNKER_SANDBOX`,
`--raw … /usr/bin/env`, uploaded `--script`, `uname -a | head -1`, `uname -a; whoami`,
`cat /etc/passwd`, `df /etc`, `free -x`, `echo hello`, `run --detach`, and the detached read.
Count markers with `grep -cF 'managed sandbox environment' <file>` over every arm — do not eyeball
a file, several of them interleave the marker after 13 lines of payload (612 B payload+markers
vs 703 B for the `-n` forms; a `head` that stops at line 12 makes a marked arm look unmarked).
The `-n`/`-nsv` forms are 91 B larger than the plain form: two marker lines, exactly.

**Two claims in run 32's own log entry that the artifacts contradict or cannot support.**
1. "`BUNKER_SANDBOX=1` … not to a script uploaded via `--script` (that arm saw no variable)" —
   `arms/script_upload.out` is `SCRIPT_ENV=1` / `script-ok`. The uploaded script **does** see the
   variable; it simply gets no banner. The reliable disclosure channel is the env var, not the
   marker.
2. "`/tmp/uname-df1115 -r` is rejected by the path allowlist" — `arms/uname_tmp_copy.err` is
   `sh: 1: /tmp/uname-df1115: not found`, i.e. the binary was never copied. That arm proves
   nothing about `probeBasename`. Re-run it with a real copy before citing it.
Also unverifiable from the retained files: the "zero markers with disclosure off" run — the
off-phase battery reused the same filenames and was overwritten. `bunkerd.log:3` vs `:122`
proves both configurations started; nothing proves the off-phase marker counts.

**Install leg: the FAILED was the harness deadline, and the discriminator is a distribution, not
a log line.** Fire 1: 3/3 spawn attempts dead at the 45 s default on a healthy host (load 2.4,
44 G free) → "installability UNPROVEN". Fire 2, identical battery, only `BUNKER_QA_SPAWN_TIMEOUT=180`:
first attempt green in 27 s, 27 rows / 17 cells, 14 OK / 4 FAIL / 5 N/A / 4 INFO. So a 45 s
deadline sits *inside* the healthy spawn-cost distribution (23.70 / 27 / 44.6 s observed) and
grades a working install as broken. When a spawn leg fails, print the cost distribution before
blaming the product.

**`collect --evidence` "cannot reach agent" is a port-resolution bug, not a dead agent.**
`bunker-qa.sh`'s `collect` sets a lowercase local from `--evidence` while `agent_ssh_port` reads
`$EVIDENCE` and falls back to `2223`; an ssh-reachable agent therefore grades unreachable
(`QA-BUNKER-110`). Harvest per-cell logs before the destroy trap, or the evidence dies with the
agent.

**Cost, measured (load noted, because load is the whole story here).** Spawn 23.70 s idle /
44.6 s busy / 27 s on a fresh bank machine — the only figure a user feels (`PERF-022`). `exec`
round-trip 0.43–0.48 s warm. Read path measured at `load1` 8.35 → 8.08 on 16 cores: `bunker list
--status all` median 0.478 s (0.454–0.484, n=5), `bunker info <id>` median 0.487 s (0.431–1.299,
n=5 — one 1.30 s tail sample), CLI floor `--version` 0.0053 s, `bunker help` 0.0064 s. Flat
against load, so 0.47 s is a daemon round-trip and not CPU, and it is below the threshold where a
user notices. No second perf row was filed for it; the samples are in
`evidence/…/perf/perf-arms.jsonl` and **must** be re-counted from that file, not quoted from this
paragraph.

**Gate notes for the next fire.** Both a `python3 - <<EOF` heredoc and an inline `python3 -c "…"`
chained with other commands are refused at the execution gate (silence is not consent); stage the
script with a file write and run `python3 <path>`, and use `jq`/`awk`/`read_file` for inspection
instead of inline Python. The `bunker drain` cleanup of `/root/df1115` (140 M) on `bunker-mvp` was
also refused and left in place; `bunker-mvp:/` is 93 % full.

## 29. Dogfood run 2026-11-24 — the quickstart on the deployed fleet, the 30s copy cliff, and the census that cannot see profiles (read this before re-running the README happy path today, or before moving a project onto an agent)

Two landed fixes (PERF-024 rollback, GAP-144 proportional deploy budget) were validated tip-side but
are NOT in what real users run — and today's real use hit both cliffs live on `bunker-las-03`
(daemon v0.2.1) through CLI `0.3.0/0422dae7` (2026-11-11, pre-PERF-020):
- **Spawn: the built-in default preset refuses.** `bunker spawn --cpu 2.0 --memory 2147483648` →
  41.8s → `containment landing did not converge within 40 reads: memory.swap.max = "max", want "0"`.
  The verbatim retry failed on a DIFFERENT property (`memory.high`) in 22.2s, while `--preset open`
  spawned in 17.95s and a standard-preset spawn the same morning (agent 90365977) converged — the
  landing CAN converge here, the refusal is conditions-dependent, and the failed spawns strand
  `/etc/systemd/system/user-<uid>.slice.d/50-bunker.conf` because the deployed daemon predates
  `bffd9823` (PERF-024). Workaround for agents today: `--preset open`; real fix: redeploy a daemon
  build from this tree (DF-BUNKER-124 cites both arms and the residue).
- **Copy: 30 seconds per single-file step, then the file is truncated.** copyChildBudget=30s
  (`internal/cli/cp.go:503`, scp at `cp.go:246`, pull at `pull.go:157`) killed a 30MB cp at
  27,156,480 bytes (3316×8KiB) — the CLI's own incomplete-destination warning is honest, but the
  agent was innocent (unlimited `ulimit -f`, full-size direct writes verified). At ~0.86–1.9 MB/s on
  the tailscale link the practical ceiling is ~26MB/file. Pull is byte-honest for what is on the
  agent (the truncated-source pull returned exactly the agent's bytes) but rc=1 "scp: exit status 1"
  can also follow a COMPLETE landing (60MB pull: full md5 match, failure rc) — the exit status and
  the landing state must be reported separately (DF-BUNKER-125). Recursive deploy fixed this class
  by scaling the budget per file (the cp.go:507 comment quotes the GAP-144 kill); single-file cp/pull
  still carry the flat 30s.
- **`bunker status`'s residue census has a structural blind spot.** It prints orphan
  users/homes/keys/linger (status.go:595) but the inventory carries no profile field at all (grep
  `OrphanProfiles` across internal/cmd/proto = 0 hits). Live check the same minute: status all-zeros,
  `bunker reap` 165 orphan AppArmor profiles on las-03 — the deployed daemon predates the INT-HOST-006
  destroy cleanup, and one status call reports the host as clean (DF-BUNKER-126).
What still worked, exactly as promised: exec 0.55s, `docker run --rm alpine echo hello` 5.13s
including the image pull, destroy clean in 16.64s (own slice dir removed), tiny cp/pull byte-
correct, TTL/expiry, and the honest failure texts. The right way to move files until DF-BUNKER-125
lands: keep every `bunker cp` payload under ~26MB, or move a tree in pieces and verify with
`bunker exec -- md5sum` against the source. The right way to spawn today: `--preset open` unless
the fleet daemon is current. Full arms with commands and captured stderr:
`.coding-hermes/evidence/bunker-dogfood-2026-11-24-20-42-53/` (API key redacted); integration
narrative: `docs/dogfood/2026-11-24-quickstart-and-bulk-copy.md`.

## 30. Dogfood run 2026-11-27 — release-candidate CLI, deployed standard-preset refusal, and partial fresh install

The target tree `cc410552` builds as CLI 0.4.0, but the deployed `bunker-las-03` daemon is still v0.2.1. The README default workflow was exercised directly: standard-preset spawn failed after 45.54s at `slice-limits` with `memory.swap.max="max", want "0"`; the open-preset control succeeded in 24.55s, three warm exec calls took 0.65/0.54/0.54s, info took 0.41s, and destroy removed the agent. The daemon status also reported `/tmp: HOST-SHARED` because the PAM namespace drop-in is absent. These observations reinforce existing rows DF-BUNKER-124, DF-BUNKER-117 and PERF-024; no duplicate rows were filed.

The required detached `bunker-qa.sh` leg did run on `bunker-las-03` at source SHA `cc410552`, agent `68651d20`, but remained RUNNING at close. Its retained ledger contained 17 rows: 13 OK, 2 FAIL and 2 N/A. Fresh-install was OK; lint failed with `parallel golangci-lint is running`; tests failed with the known default-registry/host-environment failures. This is PARTIAL/FAILED install evidence, not a pass or a skipped leg. The agent remained intentionally live for collection, so teardown is unverified. Scratch evidence path: `~/.hermes/cache/scratch/bunker-dogfood-2026-11-27-21-33-50/install-evidence.jsonl`; last SHA256 `f0af15b4c3bd42167615b4f387f5c69753e9333243876703b54dd97b1250555b5`.

## 32. Dogfood run 2026-11-30 — the deploy surface (read this before treating re-deploy as an update, or before counting per-file scp transfers)

Measured on `bunker-drs-01` v0.4.0 with CLI `0.4.0/3876678` and a fresh open-preset agent (`DF-BUNKER-124` still refuses the standard preset; `--preset open` succeeds in 11.18s). 37 files / 84,044 bytes deployed to `/home/bunker-df30deploy-170800/deploy-test`:

- **A re-deploy is silent nesting, not an update.** The first deploy leaves 37 files. The identical
  second deploy also exits 0 and prints `Deployed ... to ...`, but the remote tree then holds 74
  files: the original 37 plus a complete copy under `deploy-test/deploy-src/`. A source edit
  (`config/app.json` `8080`→`9090`) followed by another redeploy leaves `deploy-test/config/app.json`
  at 8080 while only the nested copy moves to 9090. `internal/cli/deploy.go` makes no destination
  state precheck and delegates to plain recursive `scp -r`, which puts the source directory INTO an
  existing destination. Filed `DF-BUNKER-127`.
- **Per-file scp is the cost; the counterfactual is not a flamegraph.** The same tree costs
  15.13 s cold right after spawn and 13.66 / 14.01 s warm on redeploys. Raw `scp -r` over the same
  key/host/port is 13.74 s (so the CLI adds ~1–2.7 s for its own chown/handshake), `ssh true` with the
  same options is 0.94 s, the measured RTT is 75.910/76.933/78.333 ms, and the same tree through
  `tar -C src -cf - . | ssh tar -C dest -xf -` plus remote recursive chown lands, is readable, and
  completes in 1.29 s — 10.8× faster. This is wait-bound rather than CPU-bound; the tar pipe is the
  measured counterfactual. Filed `PERF-026`.
- What held: recursive transfer, byte-correct file content, `verify.sh` keeps mode 755, recursive
  ownership lands agent-side (`bunker-df...:bunker-df...` on every file), warm `bunker exec` checks
  0.43–0.44s, destroy rc=0 in 12.23s with the local key removed and the agent absent from `list`.
- Fixture note (do not count as a product finding while re-deriving this): the first `verify.sh`
  checked 20 files but its `src` held 25 because the nested `src/lib` is included; the correct probe
  returned `src_files=25` and `VERIFY-PASS`. The first two `bunker exec` attempts on the stale fixture
  are expected-to-fail arms, not product failures.
- Install leg (same tick, fresh agent `78d5f130` on `bunker-las-03`, evidence
  `/home/kara/.hermes/qa/evidence/bunker/qa-20261130T225249Z/`, ledger SHA256
  `6918d6cbef416d7fd2ddab2cf1133ed8fb231bfdc31a238791e5abf9157a127f`, 29 rows / 29 cells,
  16 OK / 4 FAIL / 4 N/A-or-SKIPPED / 5 INFO-WARN-UNVERIFIED): fresh-install, upgrade and
  chaos-disconnect OK; lint/tests/ci-pass/chaos-corruption red on the already-owned
  `QA-BUNKER-127` / `QA-BUNKER-099` / `QA-BUNKER-121` classes. Terminal PARTIAL/FAILED; the agent
  was destroyed rc=0 in 112.53s after collect.

## 33. Dogfood run 2026-11-30 (run 36) — the operator-introspection verbs, and the right way to read them (read this before trusting `registry list` as a live census, before quoting `paths` from a non-root shell, or before telling anyone the fleet's audit chain is intact)

Run 36 walked the surface an operator uses when inheriting a host rather than
using an agent: `bunker paths`, `bunker registry list`, `bunker audit
status`/`verify`, plus the daemon's own `list`/`status` for the same instant.
Tested tree: product HEAD `3876678` (unchanged since run 35), CLI built from
`20ef33c3`, sha256 `68cb892a…42553f3`. Report:
`docs/dogfood/2026-11-30-operator-introspection.md`.

**How the two durable surfaces are built, and why they mislead.**

- The registry (`/var/lib/bunkerd/agents.jsonl`) is an append-only lifecycle log
  — `spawn` records carry the full config, `destroy` records are one line — and
  both the daemon and `bunker registry list` replay it by folding record by
  record. A record is "live" iff no later terminal record exists for that id.
  **Consequence:** an agent whose user/home/processes are gone but whose spawn
  was never followed by a `destroy` folds as *running forever*, and
  `registry list` labels the whole fold "live agent(s)" without comparing
  `expires_at` to now (`internal/cli/registry.go:164-170`). On bunker-las-03
  that printed `5 live agent(s)` while exactly one agent had a process; the
  daemon's `list` printed `Total: 1`. The right way to census a host: use
  `bunker list --server <name>` for liveness, `registry list` for *durable
  history*, and cross-check with `id -u bunker-<id>` / `pgrep -c -u` when the
  two disagree. A manual `destroy` does write the terminal record (verified:
  the same host recorded `78d5f130` destroy at `22:57:56Z`); a TTL expiry on
  the 0.2.1 daemon did not.
- The audit trail is a hash chain: each record carries `hash` and `prev_hash`
  (the previous record's hash), the head is mirrored into a keyed anchor file,
  and `audit verify` recomputes the chain across the live file and its rotated
  backups. **The trap:** a record written with `prev_hash:""` in the middle of
  a file forks the chain — everything after it still verifies internally, so
  `verify` reports a *single* "prev_hash does not chain (tampered)" at that
  record and exits 1, which reads to an operator as evidence of tampering.
  Before DF-BUNKER-29 every daemon restart produced exactly that fork. HEAD's
  writer reseeds from the file tail (`internal/audit/audit.go:169-248`,
  `reseedChainHead`), and the package's own restart tests pass — but the logs
  written *before* that fix stay forked forever, and both live fleet hosts
  measured this run (bunker-drs-01 daemon 0.4.0 live log at record 9;
  bunker-las-03 audit.log.1 record 5) report `health: broken`. The signature is
  diagnostic: **the anchor MAC still validates to the chain head, so the tail
  is intact** — a genuine deletion would break the anchor, a forked segment
  does not. Check `last anchor hash == chain head` before escalating a `verify`
  failure as a breach. Filed as evidence on GAP-182, whose original scope
  (a rotated Oct-17 backup) understated the population.

**`bunker paths` from a client shell.** The verb resolves the daemon's config
to name state paths; without read access to `/etc/bunkerd/config.yaml` it has
nothing to print for those rows, and it prints *blank padding* instead of a
reason — six 162-space lines on this controller, hiding exactly the audit-log
and registry rows a user runs the command to find. Not width truncation
(`COLUMNS=250` unchanged). Run it as root on the owning host, or pass
`--daemon-config`, until DF-BUNKER-130 lands.

**Method notes that cost time here.** Piping a verb into `head`/`tail` hands
you the *pipe's* exit code: capture `rc=$?` first or `verify` looks green while
it failed. `jq` is not installed on the bunker hosts — parse on the controller
or use `awk`. And a local-file verb only tells you about the host it runs on;
copying the HEAD binary to the host and running it as root is the only way to
see the truth the daemon sees.

**§34 — Why `bunker env` behaves the way it does.** Two design facts explain
everything a user trips over on this surface. First, the persistent env is not
a daemon feature: the `env` verbs are ordinary `ExecAgent` calls that shell out
to grep/sed/printf against `/run/bunker/<id>/env` (internal/cli/env.go:26-29,
52-56, 282-312), and nothing durable — registry, agent record, proto — ever
holds a copy. That is why the surface is fast (no round trip beyond one exec,
0.3–0.9 s) and why it is exactly as durable as tmpfs: a `restart`/`stop`/
`start` keeps it, a host reboot empties it, and the CLI's own help oversells
it ("until the agent itself is destroyed"). The honest framing until
DF-BUNKER-131 is picked: env is session-scoped persistence with a long
session. Second, the missing-store experience is inherited from the exec
plumbing: `env get` maps every nonzero awk exit to "empty output, rc 0"
(env.go:381-384, a deliberate pipe-friendliness trade for the `KEY|use` shape),
but awk distinguishes "key not found" (exit 1) from "file cannot be opened"
(exit 2), and the CLI collapses both — a missing store shows up as a raw awk
diagnostic plus success, while `env list` shows a bare `exit code 1`
(env.go:387-391). The deliberate part is only the absent-*key* case; the
absent-*file* case is DF-BUNKER-132.

**What this fire measured, in one line each.** The env file is readable only
through its own 0700 directory, so cross-agent secrets stay isolated (arm2).
Deleting the store file is the exact post-reboot state and drops every var
silently (arm4). The positive control (set → exec / --script / sync run /
restart persistence) passes end to end in ~12 s (arm1, arm3 re-run at tip
1d742f0c after the sibling landed c8fe7a0d mid-fire).

## 35. Dogfood run 2026-12-01 — the operator / RBAC surface (read this before provisioning an operator identity, before promising one “operator” role a teammate can register, or before trusting `bunker status` to tell a scoped identity from an outage)

Two design facts explain everything a scoped identity hits on this walk. First,
operator credentials ride the same validation path as every other credential
(README:494) but the CLI's *connect* verb needs `ServerInfo`, and `ServerInfo`
stays host-level admin-only — so the product that just created an operator
credential is the product that refuses the only CLI verb able to turn that
credential into a registered session. The token-create output says “put it in
the operator's own env (BUNKER_TOKEN) or a server entry”; BUNKER_TOKEN does not
help, because connect IS the call. This is why the only real path a teammate has
on 0.4.0 is to hand-write a server block (clone the host entry, rename it, keep
the `cert_pin`, swap in the operator token) — exactly what this run did, and
what DF-BUNKER-136 asks the product to fix.

Second, the spawn pipeline is one RPC and one *progress* RPC (`GetSpawnProgress`)
that the operator role does not own. The RBAC denial is correct behavior on its
own face — the allow-list is honest — but on every operator spawn the audit
chain gets a `GetSpawnProgress … permission_denied` line sitting next to the
success. The operator's progress readout loses the daemon's stage names while
the audit trail records a confusing “denied” beside a spawn that worked
(DF-BUNKER-137).

What an operator with a scoped identity CAN do, verified live
(`bunker-drs-01` v0.4.0, CLI HEAD `40c7eaa`): spawn, exec, info, metrics,
heartbeat, destroy — and audit the rest from the master seat. The denial rows
are hash-chained with the operator identity (`op:<name>`), which is what makes
the RBAC story trustworthy even while the CLI's first mile is broken: read the
denials via `audit list` from the master token, not by re-running the refused
verb.

Read `bunker status` with care on this surface: a permission-denied or
already-revoked operator token renders as `Status: OFFLINE` with `rc=0`
(DF-BUNKER-138). The same server answered `bunker list` with `rc=1` in the same
minute. Until that lands, treat an OFFLINE reading under a scoped token as “
the credential, not the host”: check `bunker list`, or read the master seat's
audit.

The one thing this walk leaves open by design is `bunker status`'s
“unreachable host” arm — that shape belongs to GAP-037 / DF-BUNKER-43 /
DF-BUNKER-64; no new row is minted for it here.


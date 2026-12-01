---
name: bunker-usage
description: >-
  How to actually USE the Bunker platform (bunkerd + bunker CLI) — the real
  workflows, the working commands, the previously-broken-now-verified features,
  and the pitfalls that tests don't catch. Load this before doing anything with
  bunker/bunkerd, writing E2E scripts, or triaging agent lifecycle bugs.
  Verified against the live auth-enforced MVP on 2026-08-18
  (docs/dogfood/2026-08-18-integration.md); audit CLI + fleet notes added
  2026-08-29 (docs/dogfood/2026-08-29-integration.md); exec flag grammar,
  /tmp semantics, mount and install notes re-verified against live
  bunker-las-04 at CLI HEAD 66d4150 on 2026-09-16
  (docs/dogfood/2026-09-16-integration.md); REST-integrator recipes (unary +
  connect streaming) added 2026-09-18 against bunker-las-02 at HEAD 967c331
  (docs/dogfood/2026-09-18-integration.md); durability battery (TTL reap,
  kill -9 registry replay, sub-key scoping, audit chain, reconciliation)
  verified 2026-09-19 against a scratch HEAD daemon
  (docs/dogfood/2026-09-19-integration.md); isolation boundary + mount/
  scratch defects re-verified live at HEAD 93d7a53 on 2026-09-20
  (docs/dogfood/2026-09-20-integration.md, diagnostics.md §13);
  ops/maintenance surface + release-channel key gap + uid-recycle docker
  failure verified 2026-09-25 against bunker-mvp at 0.1.4/509fc42
  (docs/dogfood/2026-09-25d-ops-surface.md, diagnostics.md §20);
  image-spec + agent-tools delivery + CI-race destroy hazards verified
  2026-09-26 against bunker-mvp/cube-las-00
  (docs/dogfood/2026-09-26-image-spec-surface.md, diagnostics.md §21);
  containment-disclosure allowlist + spawn-cost distribution re-read from
  committed evidence on 2026-11-15 (evidence built from HEAD 67fbe1eb)
  (docs/dogfood/2026-11-15-containment-disclosure.md, diagnostics.md §28);
  missing --config path = silent defaults (green `port-pool check`, false
  "config loaded" log) measured 2026-11-15 against HEAD
  (evidence/bunker-dogfood-2026-11-15-15-54-49/missing-config/, DF-BUNKER-122).
version: 1.22.0
category: software-development
---

# Bunker Usage — How to Drive This System For Real

Bunker = multi-agent hosting platform. `bunkerd` (daemon, needs **root**, runs on a Linux host) + `bunker` (CLI, runs anywhere). Each agent is an isolated Linux user with its own rootless Docker daemon, cgroup limits, and port range. Control everything through the CLI or the connect-go gRPC/REST API.

## Current HEAD dogfood snapshot (2026-11-12)

- **Run 32, tree `1308efa0`, `bunker-las-03`** (docs/dogfood/2026-11-12-spawn-tools-and-cp.md, diagnostics.md §27): the core loop works — `go build ./cmd/bunker`, `spawn` 19 s, `exec` 0.50 s, `cp` 4 s, `info` 0.38 s, `env` 0.01 s, `reap` clean, and the release installer installs `0.3.0`/`de286fdc` on a fresh agent (curl 1 s, 33,108 B). Three defects: **`spawn --tools-at-spawn` never completes** (killed at the fixed 300 s daemon timeout in `image-build` or `rootless-install`, client stuck at `Creating agent...`), **`agent-tools --install` cannot deliver gopls on amd64** (`toolchain checksum mismatch (expected  for amd64)` — the pinned sha is emitted inside backticks), and **a plain spawn is not tools-ready** (no `rg/toolsd/go/make/gcc/jq`) while GAP-B2's criterion claims otherwise. Get tools the long way: `spawn`, then `agent-tools <id> --install`.

## Current HEAD dogfood snapshot (2026-10-26)

- Current HEAD `db612dab` builds with `make build`; the CLI reports 0.2.1 / Go 1.26.10. A clean clone plus `make build` worked in a fresh agent when the host had capacity.
- Current CLI SSH keys resolve under the XDG/BUNKER_HOME path shown by `bunker paths` (for example `~/.config/bunker/keys/<agent-id>` on this host), not necessarily the legacy `~/.bunker/keys` path used by older release binaries. Keep release-vs-HEAD distinctions explicit; see README-007.
- Before calling a fresh install a product failure, check the bunker host's free space. On 2026-10-26 bunker-mvp was 94% full and the fresh-install battery failed with `no space left on device` during Go compilation; this is tracked as DF-BUNKER-113/114/115 and QA-BUNKER-085.
- Grade Docker by driving it: `bunker exec <id> -- docker ps` and verify `/run/bunker/<id>/docker.sock`. A current dogfood run saw `bunker info` report `running (docker degraded)` while the serving socket was present; DF-BUNKER-108-R2 tracks provenance and re-verification.

## Entry points

- **Live servers (fleet, 2026-08-29):** public MVP `78.46.173.180` (REST :18080, gRPC :19090, SSH :22; v0.1.3) + Tailscale boxes `bunker-las-01..04`, `cube-las-00`, local `bunker-7840hs` (127.0.0.1:10002). **Auth is ENFORCED everywhere** (since GAP-014): empty/missing token → 401; every call needs `Authorization: Bearer <token>` (stored in `~/.bunker/config.yaml` by `bunker connect`). Switch boxes with `bunker --server <name> status|list|audit`; spawn always targets the ACTIVE server (`active_server:` in config) — check `bunker status` first. Server-reported hostnames only resolve on the server itself.
- **Binaries:** `make build` or `go build -o bunker ./cmd/bunker`, `go build -o bunkerd ./cmd/bunkerd`; `go install github.com/deployBunker/bunker/cmd/bunker@latest` serves the newest TAG (may lag HEAD — compare `bunker version` commit vs `git rev-parse HEAD`, README GAP-058 note).
- **CLI config:** `~/.bunker/config.yaml` is the legacy/release location; current HEAD resolves config and keys through the XDG/BUNKER_HOME path shown by `bunker paths` (for example `~/.config/bunker/config.yaml` and `~/.config/bunker/keys/<agent-id>`). Keep release-vs-HEAD distinctions explicit; see README-007. The precedence is: flag > env > per-user config dir (`${XDG_CONFIG_HOME:-~/.config}/bunker`) > legacy `~/.bunker` (read alias) > system defaults.
- **Test config for local daemon:** `test-config.yaml` (auth off, /tmp/bunkerd-test, port 9095) — daemon runs as non-root but spawn will fail at `useradd` (root required, undocumented in README).

## The working workflow (verified 2026-08-18)

```bash
bunker connect http://78.46.173.180:18080 --token <token>   # writes ~/.bunker/config.yaml
bunker status                                               # ONLINE, version, agents, real CPU/mem/disk — 0.56s
bunker list                                                 # current agents
bunker spawn --ttl 1h                                       # ~10s → connection bundle (key, ports, TTL, sshfs/tunnel cmds); use --agent-id <name> for a named agent
bunker spawn --image-spec spec.json --ttl 1h                # GAP-064: customize the agent image (apt/go/npm/pip/cargo/gem/composer package adds, validated & cached server-side)
bunker info <id>                                            # status, expires, limits (CPU 2.0, mem 4 GB, disk 20 GB, 10 containers)
bunker exec <id> -- uname -a                                # isolated user: bunker-<id>
bunker exec <id> -- docker run --rm alpine echo hi          # rootless Docker works (3.4s first pull)
bunker env set <id> FOO=bar                                 # NOTE: KEY=VALUE as ONE arg
bunker env list <id>                                        # FOO=bar
bunker env get <id> FOO                                     # bar (get needs the KEY arg)
bunker exec <id> -- sh -c 'echo $FOO'                       # env visible in exec (sourced at start)
bunker cp /local/file <id>:/tmp/file                        # scp round-trip, byte-identical
bunker metrics <id>                                         # real memory/disk usage
bunker heartbeat <id>                                       # TTL extended (acknowledged + new expiry)
bunker run <id> --detach --name job -- sh -c 'sleep 3; echo done >> /tmp/j.log'   # systemd transient unit, survives disconnect
bunker destroy <id>                                         # 1.9s; server back to prior agent count
```

REST (same surface, JSON over HTTP): `POST http://<ip>:18080/bunker.v1.Bunkerd/<Rpc>` with `Authorization: Bearer <token>` and `Content-Type: application/json` — e.g. `.../ListAgents`, `.../ServerInfo`.

## REST client recipes (verified 2026-09-18, las-02 @ HEAD 967c331)

**Unary RPCs** — as documented in `docs/integration.md`: proto **snake_case in**,
protojson **camelCase out**, 64-bit fields as JSON **strings** (`"uptimeSeconds"`),
`{"code","message"}` + real HTTP status on error (`404 not_found`, `400
invalid_argument`, `401 unauthenticated`). Spawn takes **`agent_id`** (never
`name` — see pitfalls), and `{"ttl":"banana"}` is rejected **before any side effect**.

**Streaming RPCs (`ExecAgent`, `RunAgent`) — NOT `application/json`.** The
documented content type returns a bare `415` with an empty body. The shape that
works is connect streaming:

```
POST /bunker.v1.Bunkerd/ExecAgent
Content-Type: application/connect+json
Authorization: Bearer <token>
body = [flags:1][len:4 big-endian][json payload]     # ONE envelope, NO end-of-stream envelope
```

Response is `200`, `Transfer-Encoding: chunked`; de-chunk, then read envelopes:

```
flags=0x00 {"stdout":"<base64>"}   # stdout/stderr are base64 bytes, one frame per write
flags=0x00 {"stderr":"<base64>"}
flags=0x00 {"exitCode":3}          # present ONLY when non-zero
flags=0x02 {}                      # end-of-stream trailer
```

```python
import json, struct, base64, urllib.request
def frame(payload, flags=0): return struct.pack(">BI", flags, len(payload)) + payload
req = urllib.request.Request(url + "/bunker.v1.Bunkerd/ExecAgent",
      data=frame(json.dumps({"agent_id": aid, "command": "docker run --rm alpine echo hi"}).encode()),
      headers={"Content-Type": "application/connect+json", "Authorization": f"Bearer {token}"})
# parse: de-chunk the body, then [flags][len][payload] repeatedly; base64-decode stdout/stderr
```

Both spec-shaped endings are rejected: a trailing `0x02` byte → `invalid_argument
"protocol error: incomplete envelope: unexpected EOF"`, a trailing
`[0x02][0x00000000]` envelope → `internal "unmarshal end stream message:
unexpected end of JSON input"` — and both arrive as **HTTP 200 with an error
object inside the stream**, so check the frames, not just the status.
`Connect-Protocol-Version` is not required. Working reference client:
`/tmp/dogfood-bunker-rest/{bunker_rest,exec_stream}.py` (reproduced in
`docs/dogfood/2026-09-18-integration.md`).

**NEW in v0.1.3 — audit trail (GAP-047/049/050, verified live 2026-08-29):**

```bash
bunker audit list --server bunker-las-03                    # table: ts/caller/method/agent/outcome/summary
bunker audit list --server <box> --agent <id>               # per-agent RPCs incl. exec (fixed 406508b)
bunker audit list --server <box> --since 2026-08-29T00:00:00Z
bunker audit export --server <box> --since ...              # raw JSONL incl. hash+prev_hash chain
bunker audit verify --path /var/log/bunkerd/audit.log       # LOCAL ONLY (daemon host), no --server
```

Every authenticated RPC is appended (JSONL, 0600) with caller/agent/duration/
outcome; token values are NEVER logged. `verify` checks the SHA-256 chain
across rotated backups (.1–.3).

Spawn ≈ 10s. Limits are real — check them at `/sys/fs/cgroup/user.slice/user-<uid>.slice/{memory.max,cpu.max,pids.max}` (NOT `/sys/fs/cgroup/memory.max`), drop-in at `/etc/systemd/system/user-<uid>.slice.d/50-bunker.conf`.

## Durability recipes (verified 2026-09-19, scratch daemon @ HEAD e344088)

```bash
# Prove TTL auto-destroy in ~2 minutes (the reaper ticks every 60s):
bunker spawn --ttl 2m ttl-canary
# → within ~2-3 min: "TTL expired, destroying agent" in the daemon log,
#   user gone, registry destroy event appended. No operator action needed.

# Prove crash safety the honest way — kill -9, then restart:
sudo kill -9 $(pgrep -x bunkerd | head -1)   # SIGKILL, no graceful flush
# restart the daemon → startup logs "restored:<N>" and each agent keeps
# its EXACT persisted port range; exec works immediately after replay.

# Scratch-daemon on a shared host (never touch the fleet daemon):
#   own ports + registry/audit/ssh paths in /tmp, own BUNKER_HOME,
#   reconciliation mode: adopt on the first restart if foreign bunker-*
#   users exist on the host. See docs/dogfood/diagnostics.md §8.
#   RUN 27 INCIDENT (2026-10-16): `--config` alone does NOT isolate state —
#   the compiled defaults still pointed at /var/lib/bunkerd/agents.jsonl and
#   the scratch daemon replayed the PRODUCTION registry (11497 events, 5
#   live agents) and began destroying a live agent within 60s. MANDATORY
#   isolation set: agent.base_data_dir + agent.registry.path + audit.path
#   under the scratch root (see DF-BUNKER-102).
#   SECOND ROUTE TO THE SAME HAZARD (2026-11-15, DF-BUNKER-122): a --config
#   path that does not exist is NOT an error. internal/config/config.go:1745
#   gates ReadInConfig behind os.Stat, so ENOENT (= a typo) silently loads the
#   built-in defaults AND the daemon then boots toward the default registry.
#   Measured: `bunkerd --config ./overcommit.yaml port-pool check` → BOOT
#   REFUSED rc=1, but `--config ./overcomit.yaml` (one character shorter) →
#   "verdict: OK" rc=0, pool 10000-19999, max_agents 100 — a green pre-flight
#   for a file that does not exist, computing from defaults while echoing your
#   path. The daemon arm logs {"msg":"bunkerd config loaded"} (no path field,
#   server.go:147) and writes a fresh jwt_secret before dying on the default
#   registry path, so neither the log nor the error names your file. RULES:
#   pass an ABSOLUTE --config path; never treat a green `port-pool check` or a
#   "config loaded" log line as proof the file was read; confirm isolation by
#   the effect (registry path in the startup/validation error, ports actually
#   bound), not by the log.
#
# bunker fs / WebDAV surface (verified 2026-10-16, scratch daemon @ 14f0ca5):
#   daemon needs server.webdav_enabled: true + webdav_root: <abs path>.
#   fs snapshot = ONE call (requests_total=1 verified, 91 nodes, 398ms warm);
#   fs mount prints its banner then BLOCKS — background it.
#   Writes are WHOLE-FILE-ONLY: cp/tee publish fine (byte-identical
#   read-back at 82KB/287KB), shell redirection (>, >>) and git-on-mount
#   chmod fail EOPNOTSUPP (DF-BUNKER-100). Generate locally, publish whole.
#   Delegated ops actually served: capabilities/events/snapshot;
#   status/diff/rev-parse/ls-files/watch answer 501 with a named slice
#   (DF-BUNKER-103). iobattery on a mount: 4/6 families error with raw EIO
#   (DF-BUNKER-101); throughput survives (~3 MB/s vs ~5 GB/s local NVMe).
```

Agent-scoped sub-keys (minted on spawn when `auth.jwt_secret` is set):
the sub-key is rejected on the Bunkerd service (401) and `Agent/GetInfo`
is clamped to the sub-key's own agent — but `Agent/Metrics` currently
enforces NEITHER (DF-BUNKER-28): treat metrics data reached via a sub-key
as unscoped until that row lands.

## Previously broken — now verified (2026-08-18)

All features broken as of 2026-08-03 (tasks DOGFOOD-001..006) are fixed and verified live against the auth-enforced MVP:

| Feature (was broken ≤ 2026-08-03) | Status 2026-08-18 | Notes |
|---|---|---|
| `bunker env set/get/list/unset` | ✅ all work | `env set <id> KEY=VALUE` as ONE argument (no space between KEY and VALUE); `env get <id> KEY` — get/list fail with a clear usage error if the KEY arg is missing |
| `bunker exec <id> -- sh -c '<compound>'` | ✅ works | compound commands, `if`/`for`/`while` no longer syntax-error (DOGFOOD-001 fix holds) |
| `bunker cp` / `bunker deploy` / `bunker tunnel` | ✅ work from a client | hostname/key-path issues fixed; no manual IP/`~/.bunker/keys/<id>` substitution needed anymore |
| `bunker spawn --ttl banana` | ✅ rejected cleanly | `invalid_argument: invalid ttl "banana": must match "[0-9]+[hmd]"` — no more silent 6h agent |
| `bunker destroy <unknown-id>` | ✅ idempotent exit 0 | `Agent <id> not found.` and exit 0 (DOGFOOD-005 fix holds) |
| `bunker status` CPU/Memory/Uptime | ✅ real values | 0.56s; no more zeros/unknown |

## Key lifecycle — the real credential model (2026-09-22/23, live on bunker-mvp @ 16fff6d)

Three credential classes; never test one and claim things about another:

1. Master/static bearer token (48-char opaque; daemon `auth.token`; operator CLI config
   per server entry). `key rotate` does NOT touch it — it bypasses JWT machinery entirely.
   The ONLY credential for Bunkerd-service (admin) RPCs (`GetAgent`, `KeyList`,
   `RotateJWTSecret`, `RevokeKey`, spawn/destroy/exec).
2. Agent sub-keys (43-char opaque; in the spawn bundle `API Key:` line ONLY — the agent's
   own `~/.bunker/` has NO config file, and no local SSH key is fetched: the bundle even
   warns `could not fetch SSH key: unauthenticated`). Valid ONLY on the Agent service
   (`/bunker.v1.Agent/GetInfo|Metrics|Heartbeat`). On Bunkerd endpoints a LIVE sub-key
   gets `401 {"message":"agent-scoped tokens are not allowed for this endpoint"}` BY
   DESIGN — scope-denial = key is LIVE; `invalid token` = revoked/unknown. Prove
   revoke-immediacy against `Agent/GetInfo`, not `Bunkerd/GetAgent`.
3. JWTs signed by the HS256 secret — what `key rotate` governs. NO CLI command currently
   issues one; to observe rotation, mint one yourself (secret = raw hex bytes of the
   output; HMAC over `<b64url(header)>.<b64url(payload)>`, standard HS256).

KNOWN P0 (DF-BUNKER-45): `key rotate` mutates `s.jwtAuth` but request validation runs in
interceptor instances built at boot — so rotation NEVER takes effect on the live path
until the daemon restarts with a manually-persisted secret file. Until that is fixed,
treat rotate as "deferred to restart", not zero-downtime, and do not build automation on
the overlap window. Rotate output (`auth.jwt_secret_file` + restart wording) describes
the JWT SIGNING secret — never paste it into the CLI config `token:` field (that is the
static master token; you will lock yourself out — recovery: older config backup or
`auth: token:` in /etc/bunkerd/config.yaml on the daemon host).

Revoke is the strong part of the surface: immediate, survives restart (both verified
live), hash-chained audit records in /var/log/bunkerd/audit.log (rotate and revoke
each append one correlated record; fingerprints/key-ids only, never secrets).

## Pitfalls

- **🔴 `bunker spawn --tools-at-spawn` never returns (2026-11-12, DOGFOOD-015)** — 2/2 attempts killed at the daemon's fixed 300 s request timeout, once in `image-build` (rootless `docker build` with pinned gopls) and once in `rootless-install` (82 MB rootless docker bundle at ~500 KB/s = 2 m 42 s). The client prints only `Creating agent...` for five minutes and then exits 124 with no stage name; both agents were rolled back. Until fixed: plain `spawn` (19 s), then `bunker agent-tools <id> --install`. Diagnose with `journalctl -u bunkerd` — the stage that was running is the last line before `context canceled`.
- **🔴 `bunker agent-tools <id> --install` cannot deliver gopls on amd64 (2026-11-12, DOGFOOD-016)** — fails with `toolchain checksum mismatch (expected  for amd64)`; the empty *expected* is the bug: `internal/cli/agenttools_packages.go` renders the pinned sha inside backticks, so the script runs the hash as a command and compares against `""`. toolsd + ripgrep still land. Any fresh agent (no `go`) therefore has no gopls.
- **⚠️ A plain spawn is NOT tools-ready (2026-11-12, DOGFOOD-017)** — verified census inside a plain-spawned agent: `git node npm python3 pip3 docker` present; `rg toolsd go make gcc jq` absent. GAP-B2's "fresh spawn has toolsd on PATH" criterion does not hold on the default path. Run `bunker agent-tools <id>` before relying on `rg`/toolsd verbs.
- **🟡 `bunker info` Live Tools is always `unknown` on 0.4.0 (2026-12-01, DF-BUNKER-135)** — the in-agent census at `internal/agent/tools_observation.go:37` is over-escaped, so the remote shell prints `""toolsd"tabsentn""` with no tab separators; the daemon logs `live tools census failed … tools census: exit status 2` and `info` falls back to `unknown (no completed in-agent command -v census)`. `bunker agent-tools <id>` still works and is the authoritative tool census until this is fixed. Do not read `unknown` as "tools absent" or as a broken agent.
- **🟡 `bunker cp` costs ~4 s per file over a WAN link (2026-11-12, PERF-020)** — 3.94 s warm for 60 B vs 2.24 s raw `scp` and 0.50 s `exec` on the same connection; the `scp` child's second handshake (`internal/cli/cp.go:195`, same at `deploy.go:174`/`pull.go:158`) is the overhead. Budget ~4 s per file or batch instead of looping.
- **Never run the E2E battery from a client** (`e2e-full-battery.sh` needs root + on-server paths; it creates/deletes `bunker-e2e-*` users).
- **Server-reported hostname ≠ reachable host.** Any raw SSH/SCP/SSHFS command printed by spawn uses `bunker-mvp` and server paths — substitute the real IP and client key. (The `bunker cp` / `deploy` / `tunnel` CLI subcommands are fixed and work from a client directly.)
- **Don't trust "CI green" for SSH features** — the battery runs on the server where hostname+keys resolve. Remote-client behavior is the real test.
- **Auth is REQUIRED** — the MVP has enforced auth since GAP-014; an empty/missing token is rejected (unauthenticated → connect error; no Content-Type → 415; wrong service path → 404). Never commit real tokens — the test token `test-regression-token` (in e2e scripts) is fine for the MVP.
- **REST path is `bunker.v1.Bunkerd`, not `bunkerd.v1.Bunkerd`** — `POST http://<ip>:18080/bunker.v1.Bunkerd/<Rpc>` with `Content-Type: application/json`; a guessed service name 404s, errors are connect codes (`CodeNotFound`, `CodeInvalidArgument`, `CodeUnauthenticated`, `CodeResourceExhausted`). **Exception: streaming RPCs** (`ExecAgent`/`RunAgent`) need `application/connect+json` + envelope framing — see the REST recipes section; `application/json` there is a bare `415` with no envelope.
- **`SpawnAgent` takes `agent_id`; a `name` field does not exist (2026-09-18, DF-BUNKER-23)** — `docs/integration.md` §5 still advertises "name" (and env vars). Posting `{"name":"build-1"}` returns `200` with a RANDOM `agentId` and no warning; `GetAgent {"agent_id":"build-1"}` then 404s. Use `{"agent_id":"build-1"}` for a deterministic handle, and treat an unknown-field `200` as a silent drop.
- **Orphan private keys accumulate on daemon hosts (2026-09-18, DF-BUNKER-24)** — `destroy` cleans its own key, but hosts carry keys for users that no longer exist: las-03 139/139, las-02 4/7, demo host 1/1 (check with `id bunker-<key>`). Same residue family as GAP-080 (orphan homes + linger). If an experiment uses a *known* agent id, re-spawn reuses the same key name — don't assume a fresh key means a fresh host.
- **A spawn can hang ~5 minutes and then fail with `user manager did not start` (2026-09-18, DF-BUNKER-21)** — measured on bunker-las-02 when the agent's UID still carried the previous occupant's systemd state (`user-<uid>.slice` active, linger entry, stale `/run/user/<uid>`; 145 linger entries on that host). The client sees only a socket timeout at the documented 300s request timeout (the 500 lands at 5m0.001s), and the rollback ALSO fails (`rollback userdel failed: context deadline exceeded`), leaving the user, home and a fresh linger entry behind — invisible to `GetAgent` (404) and `bunker list`. Diagnose with `journalctl -u bunkerd` on the daemon host; a spawn on a clean UID took 21.8s on the same box.
- **Scratch agents:** always `bunker destroy <id>` after a run (1.9s, idempotent); TTL auto-destroys but don't rely on it. `bunker list` to confirm zero. On 0.4.0 the automatic reaper can need a second tick: the first destroy is refused by the `live_processes` gate naming `[systemd]` (the agent user manager), then the retry a minute later succeeds — observed 72–94 s from expiry to terminal on three agents (DF-BUNKER-116 evidence).
- **spawn positional name arg works (fixed DOGFOOD-008)** — `bunker spawn --ttl 30m my-agent` names the agent `my-agent`; `--agent-id` also accepted; ids match `^[a-z0-9-]{1,64}$`.
- **`bunker metrics <id>` memory is PER-AGENT (fixed: DOGFOOD-011 + GAP-060)** — read from the agent's own cgroup: `/sys/fs/cgroup/user.slice/user-<uid>.slice` (cgroupv2), whose `memory.max` IS the agent's `--memory` limit (the systemd-run dockerd unit and every exec session scope both live in that slice). When the per-agent read is unavailable (stopped/destroyed agent, deleted user), the values fall back to the HOST-level read — and since GAP-060 (61dafd2) that fallback is explicit: the `AgentMetricsResponse` carries `host_level_fallback` (field 10, proto/bunker/v1/bunker.proto) and the CLI prints `NOTE: host-level fallback (agent cgroup unavailable — metrics are HOST values, not agent values)`. If you see the NOTE, treat the numbers as host values. Disk numbers are per-agent; real limits via `bunker info` or on-host `user.slice/user-<uid>.slice/*`.
- **Audit `--agent <id>` exec filter works (fixed: DOGFOOD-012, commit 406508b)** — ExecAgent is a server-streaming RPC (the interceptor never sees its request message), but the handler now stamps the real target into a per-request sink (`audit.StampStreamAgentID`) and `remote_addr` comes from `conn.Peer()`, so exec records carry the right `agent_id` and address. Older logs from before the fix still show `agent_id:""` rows — filter those by `--since` timestamps + `bunker audit export`.
- **`bunker audit verify` is local-only** — runs on the daemon host (`--path /var/log/bunkerd/audit.log`); `--server` → `unknown flag` (DOGFOOD-013; group help over-promises).
- **exec is the ONE command with different flag grammar (2026-09-16, DF-BUNKER-8)** — `DisableFlagParsing: true` + a hand-rolled peeler means flags are only recognized AFTER the agent-id: `bunker --server X exec <id> ...` fails `agent "--server" not found` and `bunker exec <id> --timeout 900 -- ...` (flag after `--`) fails too. Right form: `bunker exec <id> --server X --timeout 900 -- cmd`, or simplest: `bunker use <server>` once, then bare exec. Everything else (spawn/list/status/info/audit/cp/env/metrics/heartbeat/destroy) accepts the global `--server`.
- **/tmp semantics depend on the DAEMON version, not the CLI (2026-09-16, DF-BUNKER-9)** — on v0.1.3 daemons (all current tags), exec sessions see the HOST /tmp and `run --detach` units get their own PrivateTmp, so the three tmp views differ; per-agent private /tmp (GAP-075) is only in daemons built from ≥ 9703082, which is in NO release tag yet. Never look for detached-job output in /tmp — write/read `$HOME`.
- **`bunker mount` can fail with raw `read: Connection reset by peer` against a healthy agent (2026-09-16, DF-BUNKER-11)** — raw ssh + sftp both fine; consistent with agent-host sshd parallel-session limiting. No CLI retry yet; wait and retry manually.
- **`bunker cp` destination is `<agent-id>:<path>`** — a bare local path errors `accepts 2 arg(s), received 3`-style usage noise; the remote form is mandatory.
- **Server version check before diagnosing** — `bunker status` prints the daemon's Version; the fleet can lag repo HEAD by a major version (las-04 = v0.1.3 on 2026-09-16), so behavior differences may be version drift, not bugs (DF-BUNKER-10).
- **`bunker audit verify` false-positives after ANY daemon restart (2026-09-19, DF-BUNKER-29)** — the hash-chain head lives only in process memory; a restarted daemon's first record carries an empty `prev_hash`, so verify reports "tamper detected" on a log nobody touched. Until fixed, `audit verify` is only meaningful on a daemon that hasn't restarted since the log was created.
- **Adopt mode destroys orphans without readable port metadata (2026-09-19, DF-BUNKER-30)** — `reconciliation.mode: adopt` adopts ONLY if `/home/bunker-<id>/.bunker/ports` is readable and in-pool; a hand-made `useradd bunker-x` orphan is WARNed and destroyed even in adopt mode. This is fail-closed by design, but the config.example.yaml comment doesn't mention the precondition.
- **Cleanup probes: use exact names** — `pgrep -f 'bunkerd --config …'` matches your own checking shell (two false "still running" readings in one session on 09-19); use `pgrep -x bunkerd` + `getent passwd bunker-<id>` instead.
- **🔴 `bunker mount` is BROKEN at HEAD (2026-09-20, DF-BUNKER-38)** — EVERY documented form fails: `bunker mount <id>` → `mount preflight: no remote path to check`; `bunker mount <id> <mnt> --path <direxists>` → `remote path "…" does not exist or is not a directory` even when it provably does. Root cause: `internal/cli/mount_preflight.go` `runWithTimeout` does `cmd.Start()` and then hands the same `*exec.Cmd` to `cmd.CombinedOutput()` (which calls Start again → `exec: already started`, empty capture → the confident wrong message). The same helper breaks `bunker umount <mountpoint>` (`unmount … failed (normal: exec: already started; lazy: exec: already started…)`, rc=1). **To actually mount today:** `BUNKER_SKIP_MOUNT_PREFLIGHT=1 bunker mount <id> <mnt> --path /home/bunker-<id>` — that works end-to-end (verified: read + write + agent sees the write). Do NOT conclude "my agent is broken" from a mount refusal: check with `ssh -i ~/.bunker/keys/<id> bunker-<id>@<ip> 'test -d $HOME && echo DIR_OK'` first.
- **`bunker mount <id>` with the documented optional mountpoint can never work (2026-09-20, DF-BUNKER-39)** — the preflight is called with an empty remote path and refuses before ssh runs. Always pass an explicit `--path` until this is fixed; a `--path` that is the agent home is `/home/bunker-<id>`.
- **The shared scratch exchange point needs `bunker host-provision --apply` FIRST (2026-09-20, DF-BUNKER-40)** — the spawn path creates each agent's capped tmpfs directory under whatever `/srv/bunker-share` already exists, so on a host where the root was never provisioned for real (`2750 root:bunker-agents`) every README exchange example fails `Permission denied` while the daemon logs `"shared scratch ready"`. Check before you trust it: `ssh <host>-root 'stat -c "%n %a %U:%G" /srv/bunker-share'`. Measured: mvp `2750` ✅, las-01 `750 root:root` ✗, las-02/las-04 missing ✗.
- **`--server` placement for `run`/`env` (2026-09-20, DF-BUNKER-41/42)** — `bunker run --server X <id> -- cmd` and `bunker --server X run <id> -- cmd` both fail `no target bound`; only `bunker run <id> --server X -- cmd` works. `bunker env set/get` accept `--server` ONLY before the subcommand (`bunker env --server X set <id> K=V`); anywhere else it is eaten as the positional and you get `requires exactly one KEY=VALUE argument`. (exec was unified in DF-BUNKER-31 but the peeler was not extended to its siblings.)
- **Some failures exit 0 when stdout is piped (2026-09-20, DF-BUNKER-43)** — `bunker audit list --server X | head` and `bunker status --json | head` print `bunker: <error>` yet report exit 0, against the README's exit-code table. In scripts, take `${PIPESTATUS[0]}` AND grep stderr for `^bunker:` rather than trusting the status; the audit `--server` path also fell back to the local root-owned log in this run.

## Cross-agent isolation — what is actually verified (2026-09-20, las-03 @ HEAD 93d7a53)

Read this before writing anything that depends on the isolation promises.

- **Detached units DO get their own `/tmp` (G3, confirmed live for the first time).** On the same agent:
  `exec -- sh -c 'echo m > /tmp/x; ls /tmp | wc -l'` sees the session `/tmp` (host-shared when the host is not
  provisioned — the host's own files and `/tmp | wc -l` ≈ 1219); `run --detach -- sh -c 'ls /tmp | wc -l'` sees
  **1** and cannot see either the session marker or the host marker. Never look for detached output in `/tmp` —
  write to `$HOME` (or `/home/bunker-<id>`).
- **Agent-to-agent `/tmp` isolation is real** — B cannot read or overwrite A's `0600` file (Permission denied),
  and A's value survives B's attempt untouched.
- **The per-agent scratch cap is a real kernel bound** — a 300 MiB write into the 256 MiB agent directory stops
  at exactly 268435456 bytes (`df` 100%). The cap works; reaching the directory is what does not (§ above).
- **Confirmed fixed at HEAD (do not re-litigate):** `metrics`/`info`/`heartbeat` on a never-spawned id return
  `not_found` (DF-BUNKER-28 fabricated records gone); `audit list --server` carries `Caller` + `Agent` per
  record and `--agent` filters correctly; `stop`/`start` keep user/home/env/`/tmp`/files and `exec` against a
  stopped agent fails with the `agent_stopped` token; spawn 29-48s on a warm host.

## Right way to validate changes

1. `go build ./... && go vet ./... && go test ./... -short`
2. For exec/env changes: from a CLIENT machine, `bunker exec <id> -- "if true; then echo ok; fi"` and all 4 env subcommands.
3. For cp/deploy/tunnel: from a client machine against the live MVP (IP-based).
4. For spawn/destroy/cgroups: on a root host with the battery, PLUS a client-side lifecycle check.
5. Update `.coding-hermes/tasks.md` + `.gitreins/tasks.yaml`; run `gitreins guard` before commit.

## Where to look when something breaks

- Exec/env weirdness → `internal/server/service.go` (`buildAgentExecCommand` L~372, `buildExecSSHCommand` L~437), `internal/cli/env.go`
- Audit trail gaps → `internal/audit/interceptor.go` (`WrapStreamingHandler`; the msg-invisible streaming gap is closed for ExecAgent via `StampStreamAgentID`, DOGFOOD-012/406508b), `internal/audit/audit.go` (chain/rotation/shipping/seals), `internal/cli/audit.go`
- Metrics wrong numbers → `internal/resource/cgroup.go` (`ReadAgentCgroupMetrics` reads the per-agent `user-<uid>.slice`; host fallback flagged via `host_level_fallback`, DOGFOOD-011/GAP-060), `internal/server/service.go` `AgentMetrics`, `internal/cli/metrics.go` (the NOTE line)
- SCP/tunnel host/key issues → `internal/cli/cp.go`, `internal/cli/deploy.go`, `internal/cli/tunnel.go`
- Key hygiene after destroy → `internal/cli/destroy.go` (client key cleanup landed — CLI prints `Removed local SSH key`, DOGFOOD-014 verified fixed 2026-09-18) and the daemon-side sweep for orphaned `/etc/bunkerd/ssh/<id>` keys (DF-BUNKER-23, still open)
- Spawn/destroy/TTL/cgroups → `internal/agent/`
- API contract → `specs/api.md`; architecture → `specs/architecture.md`
- Full dogfood evidence + diagnostics → `docs/dogfood/2026-09-23-remote-dev-workflow.md` (current: remote dev workflow run), `docs/dogfood/2026-09-22-integration.md` (key lifecycle), `docs/dogfood/2026-09-20-integration.md` (isolation/mount), `docs/dogfood/diagnostics.md` (§15 = remote dev workflow, §14 = key lifecycle, §13 = isolation/mount)

## Remote Dev Workflow (2026-09-23, HEAD 945cd5c)

The deploy→build→test→run loop on a remote agent works. Key commands and their
real-use behavior:

- `bunker deploy <dir> <agent>:/path --server <srv>` — SCP recursive, 6s for 4 files. Ownership set to agent user.
- `bunker cp <file> <agent>:/path --server <srv>` — SCP single file, 4s. Ownership set to agent user.
- `bunker exec <agent> --server <srv> --timeout <N> -- <cmd>` — SSH-based, 0.5s. Fast. `/tmp` persists on SSH-based agents (las-03). On image-spec agents (dedi-2), `/tmp` evaporates per exec (SURF-012).
- `bunker exec --script <file>` — uploads and runs a local script. Works well for multi-step build+test+run.
- `bunker run <agent> --server <srv> --timeout <N> -- <cmd>` — same speed as exec (0.6s).
- `bunker run --detach` — RESOLVED (DF-BUNKER-51, measured on bunker-mvp 2026-10-16): the process runs in a REAL system-level systemd transient unit `bunker-run-<id>-<suffix>` created via `systemd-run --system --uid` on the DAEMON host. Manage it with `systemctl status/stop <unit>` ON THE DAEMON HOST as root — `systemctl --user` (even SSHed in as the agent) shows nothing, because it is not a user unit. Unit name printed since 6d8a1868 includes that hint.
- `bunker env set/get/list/unset` — persistent env vars in `/run/bunker/<id>/env`. Works for GOPATH/GOCACHE/APP_MODE etc. BUT PATH is silently overridden by the SSH session (DF-BUNKER-48).
- `bunker tunnel <agent>` — SSH tunnel to agent's Docker socket. Works perfectly: `DOCKER_HOST=tcp://localhost:2376 docker <cmd>` gives full Docker access.
- `bunker mount <agent> [mountpoint] --server <srv>` — SSHFS mount. WORKS at HEAD (945cd5c) but BROKEN in released binary 00c3555 (DF-BUNKER-49). Always pass `--path /home/bunker-<id>` if using an older CLI.
- `bunker umount <agent>` — only works for default mountpoint path. Custom mountpoints need `fusermount -u <path>` (DF-BUNKER-50).

### Known gotchas (remote dev)

1. **No Go in default image** — install manually: `curl -sSL https://go.dev/dl/go1.21.13.linux-amd64.tar.gz -o ~/go.tar.gz && tar xzf ~/go.tar.gz -C ~ && rm ~/go.tar.gz`. Then use `~/go/bin/go` (absolute path, because env PATH is overridden).
2. **No sudo** — agents are non-root. Install everything in user space.
3. **SSH key saved at spawn** — current HEAD writes the key under the XDG/BUNKER_HOME path shown by `bunker paths` (e.g. `~/.config/bunker/keys/<id>`); legacy release binaries wrote to `~/.bunker/keys/<id>` (DF-BUNKER-47 was fixed). Use `-o IdentitiesOnly=yes -i <path-from-bunker-paths>` for manual SSH.
4. **sshfs + ssh-agent** — if your ssh-agent has many keys, raw `sshfs` without `-o IdentitiesOnly=yes` fails with "Too many authentication failures" (GAP-144). The CLI's mount command includes this flag, but the spawn output's copy-paste command does not.

## Agent tool delivery + lifecycle (2026-09-24, live on las-03, df-agenttools-0924)

- `bunker agent-tools <id>` probes the agent for toolsd/rg/git/jq/gopls — exit 0 with a named table even when tools are missing; non-zero only if the probe itself could not run.
- `--install` delivers ONLY statically-linked vendored tools. A dynamic local toolsd is refused rc=1 with the fix in the message: build static via `make dist` in the tools repo (dist/toolsd-linux-amd64). Then `--install --binary <path>/toolsd-linux-amd64`. Delivery re-probes on the agent; "copied" is never claimed as "works".
- On SSH-based agents (las-03 class) rg/gopls are reported REQUIRED but CANNOT be installed by any CLI path (no image-spec there) — DF-BUNKER-57. Don't burn time looking for the flag.
- Lifecycle: `stop` preserves state (exec fails `failed_precondition: agent_stopped` exit 1, message names `start`), `start` resumes, `restart` resets TTL to the FULL DEFAULT (2h agent → ~4h — budget for it). Files survive all three.
- `homes` / `linger` are local-only host tools (root, on the /home owner), stale-vs-kept by user existence, `--dry-run` before any prune.
- `bunker registry` has no read verb (only `compact`) and unknown subcommands exit 0 — never treat bare registry output as a successful read.
- Scripting: `bunker exec … | tail` reports the PIPE's status; use `${PIPESTATUS[0]}` (or run without pipes) when the exit code matters.

## Raw REST integrator surface + the spawn key-fetch break (2026-09-25, live on bunker-mvp)

- **Unary REST works exactly as docs/integration.md says**: POST `/bunker.v1.Bunkerd/<Method>`, `Content-Type: application/json`, snake_case IN / camelCase OUT, int64 fields are JSON strings, zero scalars omitted. No token → 401; GET → 405; unknown path → plain-text 404. ExecAgent is the ONLY streaming RPC — it needs `application/connect+json` envelope framing (`[flag:1][len:4 BE][protojson]`, HTTP-chunked responses, base64 stdout/stderr, exit code omitted when 0, 0x02 trailer, errors INSIDE the 200). Runnable validated scripts: docs/dogfood/2026-09-25-rest-probes/.
- **PITFALL (DF-BUNKER-59, P1): `bunker spawn` on an auth-enforced daemon prints "could not fetch SSH key: unauthenticated: missing Authorization header" and saves NO key** — the GAP-128 GetAgentKey follow-up in spawn.go sends no Authorization header. Until fixed, recover with raw REST: `POST /bunker.v1.Bunkerd/GetAgentKey {"agent_id":...}` with the master token → write `sshPrivateKey` to `~/.bunker/keys/<id>`, chmod 600. (Each connect request must carry its own credential — headers are NOT inherited across requests on one client.)
- **PITFALL: `bunker destroy` can die with `deadline_exceeded`** on an agent that did heavy work, while the same DestroyAgent over raw REST returns 200 in seconds — the CLI deadline is the limit, not the daemon (DF-BUNKER-61). Re-check with a list before assuming the agent survived.
- **`make test-short` is red on a fresh non-root machine** — host-provision uninstall tests write /etc/pam.d/sshd.bunker-tmp for real (DF-BUNKER-60). A fresh-machine suite failure there is the tests, not your checkout; `make build` is the honest fresh-machine gate.

## TLS trust surface (TOFU pinning + the insecure knob) (2026-09-25b, scratch daemon @ HEAD a4e98ce)

- **Verified verbatim across a nine-arm battery** (diagnostics.md §18): fresh-home `connect --tls self-signed` prints the sha256 fingerprint and stores `cert_pin`; a re-keyed daemon is refused on every command naming BOTH fingerprints; re-pin is `--accept-cert`; the expired-pin refusal names notAfter + remedy and stores NOTHING; plain http vs TLS port refuses. **Pin it once and never pass `--tls-insecure` again.**
- **The insecure knob needs `BUNKER_ALLOW_TLS_INSECURE=1` on EVERY invocation** — an ack'd `connect` does NOT carry to the next command (the next `exec` refuses). A pinned entry refuses insecure dialing with or without the env (the pin wins). Sessions send `X-Bunker-TLS-Unverified: 1`; the daemon stamps `[TLS-UNVERIFIED]` on the RPC record AND the correlated `/command` record; `bunker audit verify` still passes over the mixed log.
- **PITFALL (DF-BUNKER-62, P1): the README quick start does not run as written** — `connect` → `status` → `spawn` fails with `no target bound`. Mutating commands (spawn/exec/run/env/cp/deploy/destroy) need `--server <alias>` (or `BUNKER_SESSION_TARGET`) on EVERY call; `bunker use <alias>` does NOT satisfy them, and `spawn --help` still says "default: active server".
- **PITFALL (DF-BUNKER-63, P0): spawn can hand out a uid a host-docker container already runs as.** A container started under the PREVIOUS agent's uid keeps running after destroy; the next spawn's useradd reuses that uid → the agent user and the production process share it (measured: `kill -0` on the container PID from inside the agent, `/proc` visible). Destroy then refuses forever (live-process gate) and the TTL reaper retries unbounded; `--force` does NOT bypass. If a scratch daemon's agents hang as "running" past TTL with `destroy refused: ... still owns live processes` in its log, this is it — kill the foreign process on the host, then destroy.
- **Refusal UX (DF-BUNKER-64, P2): `bunker status` exits 0 on TLS refusals** (pin mismatch, expired, contradictory) while `list` exits 1 — script `|| alert` gates on status. The TOFU banner claims the pin was stored even when auth failed and nothing was stored. A config-class insecure-dial refusal surfaces as `stream error: unavailable:`.

## Renewal / stable identity (2026-09-25c, fleet daemon 6a6ad20 + scratch HEAD daemon a4e98ce)

- **`bunker renew --agent-id <id> --server <alias>` keeps the id/home/uid across a refresh** — verified historically on an older daemon: same uid 1001, home path unchanged, drift-report headline runs. The pre-flight drift report lists the rootless-docker unit's own `Environment=PATH`/`ExecStart` lines as "stale-path hit(s)" even though the same home path is valid after a same-id renewal — read them as references, not breakage. Home contents ARE wiped (docs/renewal.md says so — archive first, the CLI does not do it for you).
- **PITFALL (DF-BUNKER-134, re-proven 2026-11-30 on a FRESH never-restarted 0.4.0 box): the completed renewal leg refuses on `[systemd]` before destroy.** `bunker renew --agent-id <fresh-id> --ttl 1d --preset open` on a box spawned 42 seconds earlier prints the drift report, then fails rc=1: `destroy refused (live_processes): ... 1 live process(es) under uid 1000: pid ...: [systemd]`. `--no-destroy` works (report-only, rc=0); `bunker destroy <id> --force` then removes the same box rc=0. A completed renew has NOT been demonstrated on 0.4.0; do not promise a kept box can be renewed in place without a host-root maintenance window or the DF-BUNKER-134 fix.
- **PITFALL (DF-BUNKER-65, P1): after a successful renew the client's `~/.bunker/keys/<id>` is STALE — renew never re-fetches the agent key** (spawn does, renew.go doesn't call GetAgentKey). Every ssh/cp/mount dial then dies `Permission denied (publickey,password)` while `bunker exec` (token-auth RPC) still works. Recover the same way as DF-BUNKER-59: `POST /bunker.v1.Bunkerd/GetAgentKey {"agent_id":...}` with the master token, write `sshPrivateKey` to `~/.bunker/keys/<id>`, chmod 600. **Requires daemon ≥ GetAgentKey (325da4c); the deployed 0.1.4 fleet daemon does NOT have it** — on that daemon there is no recovery path at all.
- **PITFALL (DF-BUNKER-66, P1): you cannot renew an agent that has ever run rootless-docker on a current HEAD daemon** — the destroy gate counts the login session's own dbus-daemon/pipewire/wireplumber/mpris-proxy as live processes; `bunker exec` can't stop them (session close reaps children) and detached stop/pkill get respawned by user systemd. Renewals of long-lived agents need a host-root maintenance window. On the DEPLOYED daemon the gate is absent instead: renew succeeds while processes still run (orphan risk — the exact thing the gate prevents).
- **PITFALL (DF-BUNKER-67, P1): standard/hardened spawn fails on bunker-las-03 right now** — `containment landing did not converge within 5 reads: memory.swap.max = "max", want "0"`. The code allows 125ms (5×25ms, isolation.go:790) for systemd to land MemorySwapMax=0; systemd 257.13 on that box takes ~125-349ms (measured with a direct drop-in probe). Workaround: `--preset open` (no swap bar). renew has NO --preset flag, so renewing a standard-preset agent inherits this failure.
- **PITFALL (DF-BUNKER-69, P2): release 0.1.4 (509fc42) has no `renew` subcommand** — bare `unknown command "renew"`, no upgrade hint. Renewing anything requires a HEAD-built client (`cd ~/bunker && make build && ./bunker renew …`).
- **PITFALL (DF-BUNKER-70, P2): on a daemon older than the drift RPC the report degrades to one warn line** (`drift pre-flight unavailable: unimplemented: 404 Not Found`) and the renew CONTINUES — the safety scan silently disappears mid-operation; read the warn, don't let a script swallow it.

## Ops/maintenance surface (verified live 2026-09-25d against bunker-mvp @ 0.1.4/509fc42; docs/dogfood/2026-09-25d-ops-surface.md, diagnostics.md §20)

- **Lifecycle semantics (HEAD CLI):** `stop` (1.6s) pauses but KEEPS user/home/ports/files; `start` (0.4s) resumes; `restart` (0.4s) RESETS TTL to the full original (a 30m agent restarts to +6h default window — check `info` after). Files in $HOME and /tmp survive all three. `destroy` removes the user AND the client-side `~/.bunker/keys/<id>`. **Docker does NOT survive a stop (DF-BUNKER-107, P1 — see the DF-BUNKER-107 bullet at the end of this file for the mechanism and the workaround): the transient dockerd unit is deleted by stop, so after stop→start (or restart) the agent still reads `running` but has no `/run/bunker/<id>/docker.sock`.**
- **Release channel still ships the spawn-SSH-key bug (DF-BUNKER-71, P1):** the DF-BUNKER-59 fix (19892c3) is 597 commits ahead of the v0.1.4 tag. Release CLIs/daemons print `(warn: could not fetch SSH key: unauthenticated: missing Authorization header)` at spawn and never write `~/.bunker/keys/<id>`; the agent then "works" via exec/env/docker but cp/deploy/ssh/mount/tunnel ALL hard-fail with `SSH key not found at ...`. Diagnose by `bunker version` commit vs git main; HEAD CLI against a release daemon is fine (proven live). The durable fix is a release cut, not code.
- **No recovery command for a keyless agent (DF-BUNKER-73, P2):** GetAgentKey exists server-side but no CLI verb surfaces it — losing `~/.bunker/keys/<id>` means respawn. Until `key fetch` (or equivalent) exists, only respawn.
- **A "running" agent can have dead docker (DF-BUNKER-72, P1):** uid recycling can leave a stale `/run/user/<uid>/dockerd-rootless` lock; rootless dockerd then fails with `failed to lock ... another RootlessKit is running with the same state directory?` while `bunker info` says running. ALWAYS smoke docker on a fresh agent before real work: `bunker exec <id> -- docker ps` (or `DOCKER_HOST=unix:///run/user/<uid>/docker.sock docker ps` — the exec bridge sets the /run/bunker path, which only exists when docker came up). Fix = destroy-side scrub + degraded status; today, respawn onto a fresh uid is the workaround.
- **`homes` / `linger` are LOCAL-ONLY on purpose:** they refuse `--server`; run them as root ON the host (`bunker homes` → classified stale/kept with sizes; `bunker linger` → live/stale, says `--dry-run` first). Verified read-only: 581/335 entries classified in ~2.5s. Never expect a remote form.
- **`bunker agent-tools <id>`** prints exactly which remote-editing deps are missing (required vs optional) — run it before using toolsd/rg-dependent verbs.
- **Install (verified on a bare agent, 6s cold):** the release-asset installer works — `curl -fsSL -o install.sh https://github.com/deployBunker/bunker/releases/latest/download/install.sh && sh install.sh` — but the README raw-URL variant 404s (DF-BUNKER-74) and you must `export PATH=$HOME/.local/bin:$PATH` yourself.
- **Building a HEAD CLI for live verification:** never `go build` the shared checkout (sibling edits break it); `git archive HEAD | tar -x -C /tmp/src && (cd /tmp/src && go build -o /tmp/bunker-head ./cmd/bunker)`.

## Image-spec + agent-tools delivery (verified live 2026-09-26, bunker-mvp @ 0.1.4/509fc42 + HEAD CLI; docs/dogfood/2026-09-26-image-spec-surface.md, diagnostics.md §21)

- **`--image-spec` is a walled garden until DF-BUNKER-77 lands.** Exec on an image agent runs in a fresh container with ONLY $HOME mounted: env set fails (`cannot create /run/bunker/<id>/env`), docker is unreachable, exec runs as root, and the agent-tools probe classifies the container, not the agent. The apt-only spec (ripgrep + golang-1.22-go + jq, 52s cold build) DOES deliver rg — but drops git (REQUIRED) that the stock agent had.
- **The DF-57 remediation spec as printed FAILS (DF-BUNKER-79):** `{"manager":"go","packages":["golang.org/x/tools/gopls@latest"]}` renders `RUN go install` on a base with no Go → spawn fails exit 1 after ~27s. If you need a `go` directive, bootstrap the toolchain via apt first (`golang-1.22-go` works).
- **Static toolsd delivery works:** `bunker agent-tools <id> --install --binary <static toolsd>` → delivered to the agent's `~/bin`, re-probe `present`. The local dynamically-linked toolsd is correctly refused (GAP-151: the refusal names no repo — the static artifact comes from the private coding-hermes-tools `make dist`).
- **Destroy BEFORE docker work (DF-BUNKER-81):** the rootless docker data-root (`.local/share/docker`, ~450M) lives inside $HOME; the default archive policy tars it, the CLI's 30s ctx kills gzip at ~28s, and each failed attempt LEAKS a partial tarball into `/var/backups/bunker/` (seven corrupt `.tar.gz` from five attempts — verify with `tar -tzf ... >/dev/null`). `--force` does NOT bypass the archive step or the CLI deadline. On hosts where a docker-running agent must go: host-root `userdel -rf` and accept the residue delta.
- **A CI runner sharing the daemon host can destroy your live agent (DF-BUNKER-78):** root-suite's cleanup quarantines `/etc/bunkerd/ssh/<id>` + `userdel -rf` for agents it classifies as test leaks — a spawn 52s old was swept mid-window while `list`/`heartbeat` kept reporting `running` (heartbeat even EXTENDED the TTL). Signature: SSH-family verbs die `Permission denied (publickey,password)` on a fresh agent while RPC verbs work → check `journalctl | grep -E "quarantine|userdel"` on the host before re-spawning.

## Release-channel / fresh-user install surface (verified live 2026-09-29 on a bare bunker-las-03 agent; docs/dogfood/2026-09-29-release-channel-install.md, diagnostics.md §22)

- **Both README install paths work on a bare machine.** Option 1 (`curl -fsSL …/releases/latest/download/install.sh | sh`) = 12s cold: downloads both binaries, verifies SHA256SUMS BEFORE writing, falls back to `~/.local/bin` with a clear message, warns when that dir is off PATH. Option 2 (clone + README Go-tarball recipe + `make build`) = 48s cold, commit-stamped. A bare-agent CLI with no config prints a helpful "no servers configured; run 'bunker connect'" — first-run UX is good.
- **The release channel is the staleness trap (BUNKER-INST-001, P1):** release latest = v0.1.4, 879 commits behind HEAD; the prebuilt CLI lacks stop/start/restart, homes, linger, host-provision ENTIRELY. Always check `bunker --version` `commit:` against `git rev-parse HEAD` before judging a feature "missing" — it may just be a release build.
- **Install recipes must not write literal /tmp paths (BUNKER-INST-002, P2):** the README's Go recipe `curl -o /tmp/go.tar.gz` failed twice (curl RC 23) on a shared host because another agent's leftover owned that path. Download big artifacts into $HOME (or mktemp) — live proof of the HOST-SHARED /tmp class.
- **Timings (PERF-012):** installer cold 12s; source build cold 48s (empty module cache); warm spawn 40s (documented envelope 60–90s). Baselines for re-measurement after installer/spawn changes.

## Egress surface (verified live 2026-10-09; docs/dogfood/2026-10-09-egress-enforcement.md, docs/dogfood/egress-known-state.md)

- **DO NOT rely on `--egress-mode allowlist|none` yet — it does not enforce anywhere as of 2026-10-09.** On nft hosts every enforced-mode spawn FAILS (DF-BUNKER-86: `nft -f` gets rule content as the file arg, internal/egress/manager.go:251). On pre-fd974b51 daemons (las-02 v0.1.4, mvp pre-10-07 build) the flag is silently ignored: rc=0, no chain, fully open agent (DF-BUNKER-87). The fail-loud rollback on the nft path is the only guard — no unenforced agent ever runs there.
- **Verify any egress claim with the host, not the CLI:** `nft list table ip bunker_egress` must show `output_hook` + a `bunker-egress-<uid>` chain; absent = not enforced. Open-mode spawns must add NO table (live-pinned law).
- **Non-root bunkerd beside a system one:** override `agent.base_data_dir` + `agent.registry.path` under $HOME — the default /var/lib/bunkerd/secrets collision refuses startup with a misleading "fix root's file" hint (DF-BUNKER-88). Non-loopback plaintext binds are refused by design; use loopback or TLS.
- **Fresh-box timings:** clone→CLI build 55s cold (module cache empty), daemon build 14s warm-ish, spawn 16.3s cold ≈ 16.3s warm, destroy 18.1s (archive included) — all comfortably inside documented envelopes, nothing to profile.

## Public networking / ingress surface (verified live 2026-10-20 at HEAD dccaf31/0.2.1; docs/dogfood/2026-10-20-public-networking.md, diagnostics.md §24)

- **`--network cloudflare --trycloudflare` works for exactly ONE agent per daemon host — and the URL is dead for every later one (DF-BUNKER-104, P1).** The daemon starts each agent's tunnel as `cloudflared tunnel --url http://localhost:<port> --metrics localhost:8080 --no-autoupdate` (`internal/tunnel/tunnel.go:90-91`, `TunnelPort` default `8080` at `internal/config/config.go:1472`). The metrics port is HOST-GLOBAL, so the first tunnel holds it and the second `cloudflared` exits rc=1 with `failed to bind to address (localhost:8080): address already in use` — after printing its quick-tunnel URL, which the daemon's regex parses. Result: spawn rc=0, bundle + `list` + `info` print a URL, and every visitor gets **Cloudflare error 1033 / HTTP 530**. Any *other* process holding `:8080` (a stray cloudflared, a compose stack) kills even the first agent's URL the same way. Workaround until fixed: set `tunnel.tunnel_port` to 0 (the flag is only added when `> 0`, so cloudflared then picks its own ephemeral metrics port) or to a per-agent-free port, and keep the daemon's tunnel usage to one live agent.
- **Verify a published URL from OUTSIDE before believing it.** `curl -o /dev/null -w '%{http_code}' <url>` — 200/502 means a live tunnel (502 = live tunnel, no origin yet); **530 with a `Cloudflare Tunnel error` body is a dead tunnel**, regardless of what `bunker info` prints. Same check on the host side: the child must not be `ps -o stat= -p <pid>` = `Z` (`[cloudflared] <defunct>` with PPID = the daemon means the URL is already dead, DF-BUNKER-106).
- **Ingress flags are not validated and failures are silent (DF-BUNKER-105, P2).** `--network <anything>` is accepted locally (a bogus value even CREATES an agent — unlike `--egress-mode`, which fails fast); `--domain <d>` is discarded when `named_tunnel.enabled: false`; `--network tailscale` with `tailscale.enabled: false` yields no tailnet IP; and on a daemon with `tunnel.enabled: false` the documented public-networking spawn returns rc=0 with **no URL row at all** and no warning (live on bunker-mvp). The only signal is a daemon-side WARN (`manager_spawn.go:980-985`, "tunnel start failed, continuing without public URL"). Check `tunnel.enabled` in the target daemon's config before promising a URL.
- **The tunnel is not supervised.** An exited child is never detected and the dead URL stays advertised (bundle, durable registry `rec.PublicURL`, `list`/`info`) until the agent is destroyed; `bunker destroy` does clean up (stops a live tunnel — URL falls to 502 — and reaps a dead child), so the leak is bounded by the agent's TTL.
- **Timings (no PERF row — nothing user-noticeable):** spawn with tunnel 21.8s cold / 18.8s warm (mvp: 30.5s / 23.9s), tunnel bring-up ~3-4s inside the spawn, first external fetch through the Cloudflare edge 0.70-0.95s (working tunnel) vs 0.25-0.78s (dead tunnel, 530).
- **Install path is solid:** README Option 1 installs in **4s** on a bare agent, sha256-verifies both binaries before writing, and warns when the fallback `~/.local/bin` is off PATH — but the release it installs (v0.2.0, 2026-10-02) carries the tunnel defect above.

## Day-2 lifecycle — pause/resume, env, TTL, resource ceilings (verified live 2026-10-23 at HEAD f062d19a + bunker-mvp 0.2.1; docs/dogfood/2026-10-23-day2-lifecycle.md, diagnostics.md §25)

- **DO NOT use `bunker stop` as a pause on an agent you need Docker in (DF-BUNKER-107, P1).** `stop` + `start` (both exit 0, print "started") leaves the agent with **no** `/run/bunker/<id>/docker.sock`: `docker ps` inside the agent then fails `dial unix /run/bunker/<id>/docker.sock: connect: no such file or directory`, and `bunker restart` does not bring it back. `bunker exec` still works (API stream), so the loss is silent. Mechanism: the agent's dockerd is the **transient** unit `bunker-docker-<id>` (`internal/agent/manager_spawn.go:520`); stop stops it → the unit ceases to exist; start only re-runs `systemctl --user start` on that dead name (`internal/agent/manager_lifecycle.go:139-182, 271-277`, failure logged at DEBUG). **Workaround until fixed: destroy + re-spawn** — there is no verb that re-arms dockerd on a stopped agent.
- **`bunker info`'s docker qualifier is socket-derived (DF-BUNKER-108 fix).** The qualifier (`running (docker degraded)`) is computed from the agent's per-agent socket `/run/bunker/<id>/docker.sock` plus the serving unit `bunker-docker-<id>` (`internal/agent/docker_health.go`), never from the installer's per-user `docker.service` — which sat `failed` by construction on DF-BUNKER-96 hosts (RootlessKit state-lock collision) and flagged healthy agents. A serving socket renders plain `running`; when the qualifier does appear, the daemon log carries the cause naming unit + socket path. Historic note: on daemons older than this fix the qualifier was uncorrelated with docker health — grade Docker by driving it: `bunker exec <id> -- 'docker ps >/dev/null; echo rc=$?; ls /run/bunker/<id>/docker.sock'`.
- **A HEAD-build spawn produces a bundle whose SSH halves do not work (DF-BUNKER-47-R2, P1 recurrence of DF-BUNKER-47).** Output carries `(warn: could not fetch SSH key: unauthenticated: agent-scoped tokens are not allowed for this endpoint)`, yet the bundle still prints `SSHFS Mount:`/`Docker Tunnel:` commands with `-i ~/.config/bunker/keys/<id>` — a path that does not exist. `bunker ssh`/`cp`/`deploy`/`mount` then exit 1 with "SSH key not found … spawn the agent first" on an agent that exists; `bunker exec` works. **Cause is the client build, not the token or the daemon:** HEAD's `internal/cli/spawn.go:369-374` fetches the key with the spawn response's `ApiKey` (the new agent's own, agent-scoped credential — commit `3078a3cc`), which the master-gated `GetAgentKey` refuses (`internal/auth/jwt.go:373-374`). The release CLI 0.2.0 (`9b924f0`, before that commit) saves the key against the SAME daemon and SAME token — verified today with `bunker spawn df1023-k1`. Until fixed: spawn with a released CLI, or pass `--ssh-key` and skip the printed IdentityFile, or use `bunker exec` (API stream, unaffected).
- **`bunker env` is solid and is the way to configure an agent.** `env set <id> KEY=VALUE` (replace-in-place works), `env get`, `env list`; the file is sourced into every `exec`/`run --detach` and **survives `stop` → `start`** (verified `printenv` before and after a pause). It does not survive `destroy`.
- **`heartbeat` never shortens a longer TTL** — a 12h agent kept its expiry after a heartbeat (0.40s), and the CLI prints the resulting expiry plus the semantics line. `restart` is the one verb that RESETS the expiry to the daemon default (6h unless configured), so it can shorten a long agent; use it to recover a wedged session, not to extend one.
- **Stopped-agent errors are good, copy them in your own tooling**: `failed_precondition: agent_stopped: agent "<id>" is stopped; run 'bunker start <id>'` for both `exec` and `heartbeat`; a second `stop` is a clean rc=0 no-op. But note `start` will report success even though the agent's docker is gone (above).
- **`resource-events` on a stopped agent still serves real counters** (current/peak from the cgroup, `pids` included) — README:1090-1096 is wrong to list "a stopped agent" among the UNAVAILABLE cases (DF-BUNKER-110). UNAVAILABLE appears for a destroyed agent / deleted user, not a paused one.
- **Timings for planning (nothing worth profiling):** spawn 19.7-20.9s warm (cached tooling), stop 1.67s, start 0.41s, restart 0.49s, heartbeat 0.40s, metrics 0.39s, list 426.7ms, `exec` a trivial command 1.294s ±0.030 — which is FASTER than a raw `ssh <agent> true` (1.843s ±0.013), so the per-command cost is the SSH session path, not bunker.

## Observability / Prometheus surface (verified live 2026-11-06 at HEAD a9c1db80; docs/dogfood/2026-11-06-observability.md, diagnostics.md §26)

- `bunkerd` serves `/metrics` **only** when `server.metrics_enabled: true` AND `server.rest_addr`
  is a loopback IP — a non-loopback address makes the daemon **refuse to start**, not warn. Off
  by default (404). The REST listener is the same one the CLI dials, so enabling metrics pins
  the API to the host (see OBS-BUNKER-006's owner decision).
- Series: 5 tier-1 gauges (`bunker_info`, `bunker_uptime_seconds`, `bunker_agents_current`,
  `bunker_agents_max`, `bunker_ttl_expiring_soon`), tier-2 `bunker_rpc_requests_total{op,code}`
  + `bunker_rpc_duration_seconds{op}` (instantiated per op after first traffic), tier-3
  spawn/destroy/destroy_refused/archive/registry/portpool, tier-4 `bunker_webdav_*` (always
  emitted, 0 when WebDAV is off — there is no `bunker_webdav_enabled` gauge yet, so
  `heartbeat_age_seconds 0` does **not** prove a watcher is running).
- Operator collection path: `bunker metrics --prometheus-textfile /var/lib/node_exporter/textfile/bunkerd.prom --metrics-url http://127.0.0.1:<rest_port>/metrics`.
  It needs no CLI config and no token (shim mode runs before config load), writes atomically,
  appends `bunker_metrics_last_success_timestamp_seconds` on success, and leaves the previous
  file byte-identical on a connection failure or non-200. **It does not validate the body**: a
  200 with an empty or HTML body still publishes (and stamps itself fresh), replacing your last
  good scrape — OBS-BUNKER-008. Scrape latency is ~2 ms; the whole shim invocation ~17 ms.
- Nothing in the deployed fleet alerts on the stamp yet (only `BunkerLogindWedge` and
  `BunkerSpawnFailures` exist) — OBS-BUNKER-007. A scratch daemon for metrics work needs own
  ports + `agent.base_data_dir`/`ssh_dir`/`registry.path`/`audit.path`/`destroy_archive_dir`
  and `reconciliation.unproven_orphan_limit: 0`; with `auth.enabled: false` the CLI needs
  `BUNKER_ALLOW_NO_TOKEN=1`.
- Containment disclosure (`containment.disclosure: true`) is a **signal, not a wall**: the banner
  lands only on allowlisted probes (`uname`, `cat /etc/os-release`, `lsb_release`, `id`, `whoami`,
  `df` without operands…), and `internal/server/disclosure.go:258-263` makes any shell
  metacharacter — including `|` — disqualify the command outright, so `uname -a | cat` is silent.
  The env var `BUNKER_SANDBOX=1` is the reliable channel: it is visible through `env`, through
  `--raw env`, **and inside an uploaded `--script`**; none of those three carries the banner.
  Unmarked commands still answer with host truth: `cat /etc/passwd` lists 42 `bunker-*` accounts,
  `df /etc` reports shared filesystem numbers. Never tell a tenant the marker means containment.
- Spawn cost is the only figure a user feels, and it is a **distribution**: 23.7 s idle, 27 s on a
  fresh bank machine, 44.6 s on a busy one. So a 45 s client/harness deadline sits inside the
  healthy range and grades a working install as broken — when a spawn leg fails, raise
  `BUNKER_QA_SPAWN_TIMEOUT` and print the distribution before blaming the product. `exec` warm is
  0.43-0.48 s and `list`/`info` are ~0.47 s flat against load (load1 8.35→8.08): a daemon round
  trip, below the threshold where anyone notices.
- `bunker-qa.sh collect --evidence` can report "cannot reach agent" for an agent that is fine:
  it sets a lowercase local from `--evidence` while `agent_ssh_port` reads `$EVIDENCE` and falls
  back to `2223` (QA-BUNKER-110). Harvest per-cell logs yourself before the destroy trap, or the
  evidence dies with the agent.
- Dogfood evidence must be committed under `.coding-hermes/evidence/<tick>/` with a
  `manifest.json` of sha256s; a scratch-only trail loses the run when scratch is pruned, and the
  next fire cannot re-verify a single claim from it. Redact agent API keys on the way in
(QA-BUNKER-112): a spawn bundle carries a live key at mode 664.

## Quickstart, bulk copy and residue census (verified live 2026-11-24 at deployed fleet bunker-las-03 v0.2.1 + CLI 0422dae7; docs/dogfood/2026-11-24-quickstart-and-bulk-copy.md, diagnostics.md §29)

- **Default-preset spawn can refuse outright on a stale fleet daemon:** 2/2
    `containment landing did not converge within 40 reads` (first `memory.swap.max`, then
    `memory.high` — the property varies per attempt) when the deployed daemon predates the PERF-024
    rollback (`bffd9823`). `--preset open` spawns fine. Until the fleet daemon is redeployed, spawn
    with `--preset open` or expect the failure after ~22-42s; each failure also strands
    `/etc/systemd/system/user-<uid>.slice.d/50-bunker.conf` on the host.
  - **Never `bunker cp` more than ~26MB per file over tailscale:** the single-file scp step carries a
    flat 30s budget (`copyChildBudget`, internal/cli/cp.go:503; pull.go:157 has the same), so at the
    fleet link's ~0.86-1.9MB/s the transfer is killed mid-flight and the destination file TRUNCATES
    (measured: 30MB -> 27,156,480 = 3316x8KiB). The honest warning says "destination may be incomplete"
    — trust it and re-verify `bunker exec -- md5sum` vs the source. Split trees into sub-26MB pieces.
    Recursive `bunker deploy` scales its budget per file (GAP-144) and does not hit this cliff the same
    way; `bunker pull` is byte-honest for the agent's file but its rc=1 can also follow a COMPLETE
    60MB landing — never read pull's exit status alone, check the md5.
  - **`bunker status`'s Residue line cannot see AppArmor profiles** (no profile field in the residue
    inventory at all). An all-zeros "Residue: 0 orphan ..." line does NOT mean a clean host: run
    `bunker reap` (dry run by default) for the profile count — 165 orphans measured on las-03 the same
    minute status printed zeros.
  - **Scp-style syntax is `cp`-only:** `bunker pull <agent>:/path` fails with `agent "c940c03f:/x"
    not found`; pull wants `bunker pull <agent-id> <remote-path> [local-dir]` plus `--server` on
    mutating commands. Read `--help` before assuming scp grammar transfers between the two verbs.
  - **Still golden:** `bunker exec` roundtrip 0.55s, `docker run --rm alpine echo hello` 5.13s incl.
    pull, `bunker destroy` clean in 16.64s (removes its own slice drop-in), tiny cp/pull byte-correct.

## Release-candidate dogfood (verified live 2026-11-27 at bunker-las-03; docs/dogfood/2026-11-27-release-candidate.md, diagnostics.md §30)

- The target HEAD `cc410552` builds CLI 0.4.0, but the deployed daemon remains v0.2.1. The README default standard-preset spawn failed after 45.54s at `slice-limits` (`memory.swap.max="max", want "0"`); `--preset open` succeeded in 24.55s. This reinforces DF-BUNKER-124/PERF-024; do not file a duplicate row.
- Three warm `exec uname -a` calls took 0.65/0.54/0.54s and `info` took 0.41s on a 12.14/12.99/14.23 load average over 16 cores. These successful paths were not user-noticeably slow, so no PERF row was filed.
- The required `bunker-qa.sh` install leg ran at source SHA `cc410552`, agent `68651d20`, and remained RUNNING at close. Its last ledger census was 17 rows: 13 OK, 2 FAIL, 2 N/A; fresh-install OK, lint failed with `parallel golangci-lint is running`, tests failed with known default-registry/host-environment failures. This is partial/failed evidence, not a pass or skipped leg; teardown was unverified because the agent was retained.

## Deploy surface (verified live 2026-11-30 at bunker-drs-01 v0.4.0 + CLI HEAD 3876678; docs/dogfood/2026-11-30-deploy-surface.md, diagnostics.md §32)

- A re-deploy into an existing destination is silently nested and still exits 0 with "Deployed": the
  second identical deploy leaves `dest/...` plus a complete `dest/<source-basename>/...` copy, and a
  source edit followed by redeploy leaves the ORIGINAL deployed file stale while only the nested copy
  updates. When iterating on a project, either deploy to a fresh destination each time, clear the
  remote path yourself, or `bunker exec` to `rm -rf` the old tree before deploy. DF-BUNKER-127.
- Do not loop `bunker deploy` or treat per-file counts as cheap. 37 files / 84 KB cost 15.13s cold
  and 13.66–14.01s warm over a ~77ms RTT (raw scp 13.74s, `ssh true` 0.94s), while a tar pipe over
  the same SSH link completed in 1.29s. For any real tree, a tar archive via `exec`/`pull` is the
  fast path until deploy itself is batched. PERF-026.
- Standard `--preset` default spawns remain refused on deployed fleet daemons (`memory.swap.max`,
  DF-BUNKER-124); use `--preset open` for workflow drills and state the caveat. The spawn bundle
  still prints the live agent API key and local ssh key path (QA-BUNKER-112) — treat the output as
  sensitive, never archive it unredacted, and destroy the agent when the drill ends (destroy rc=0
  in 12.23s here, 248 MB home archived).
- Install leg 2026-11-30 (bunker-las-03, agent 78d5f130): 29 rows / 29 cells, 16 OK / 4 FAIL /
  4 N/A-or-SKIPPED / 5 INFO-WARN-UNVERIFIED, ledger SHA256
  6918d6cbef416d7fd2ddab2cf1133ed8fb231bfdc31a238791e5abf9157a127f, collected dir
  /home/kara/.hermes/qa/evidence/bunker/qa-20261130T225249Z/. fresh-install, upgrade and
  chaos-disconnect OK; lint/tests/ci-pass/chaos-corruption red on the already-owned
  QA-BUNKER-127/QA-BUNKER-099/QA-BUNKER-121 classes; terminal PARTIAL/FAILED. Destroyed rc=0
  112.53s; no residue.

## Operator-introspection surface — `paths`, `registry list`, `audit status`/`verify` (verified live 2026-11-30 at bunker-las-03 v0.2.1 + bunker-drs-01 v0.4.0, CLI HEAD 20ef33c3; docs/dogfood/2026-11-30-operator-introspection.md, diagnostics.md §33)

These are the verbs to reach for when you inherit a host — but each one lies in a
specific, predictable way, and there is a wrong way to read all three.

- `bunker paths` — says it prints *every* resolved secret/state path. It only
  can when it can read the daemon config: as a non-root client it prints rows of
  blank padding where the audit-log / registry / secrets rows belong
  (DF-BUNKER-130). Run it as root on the owning host, or pass
  `--daemon-config /etc/bunkerd/config.yaml`. Check line content, not just that
  the command exited 0.
- `bunker registry list` — prints the *durable replay* of
  `/var/lib/bunkerd/agents.jsonl`, not a live census. Any spawn that never got a
  terminal `destroy` record folds as "running" forever and is counted in
  "N live agent(s)"; on las-03 that was `5 live` vs 1 real agent (DF-BUNKER-128).
  For liveness use `bunker list --server <host>`; when the two disagree, settle
  it on the host with `id -u bunker-<id>` and `pgrep -c -u bunker-<id>`.
  A manual `destroy` writes its record; the 0.2.1 daemon's TTL expiry did not.
- `bunker audit status` / `audit verify` — the chain is per-record
  `hash`/`prev_hash`, mirrored into a keyed anchor. A `prev_hash:""` record
  mid-file forks the chain and `verify` exits 1 with "tampered" — but a forked
  segment still leaves **the anchor MAC matching the chain head**, whereas a
  deleted tail breaks the anchor. Compare `last anchor hash` with `chain head`
  before calling a breach. Pre-DF-BUNKER-29 restarts produced this fork; HEAD
  reseeds correctly, old logs stay broken (evidence on GAP-182).
- Traps: piping into `head`/`tail` yields the pipe's rc — capture `rc=$?`
  first; `jq` is absent on the bunker hosts (parse on the controller or use
  `awk`); all of these are host-local, so copy the HEAD binary to the host and
  run it there as root.
## `bunker env` — persistent agent environment (verified live 2026-11-30 on bunker-drs-01 v0.4.0, CLI 3876678 + tip 1d742f0c; diagnostics.md §34, evidence .coding-hermes/evidence/bunker-dogfood-2026-11-30-22-01-19-dup2/)

`bunker env set <id> KEY=VALUE` writes `/run/bunker/<id>/env` on the agent host;
every `bunker exec`, `bunker exec --script`, sync `run` and detached `run
--detach` sources that file before your command. It is the right tool for
giving a long-lived agent a database URL or a service token — and it has two
boundaries to know before you rely on it:

- **The store is the host's tmpfs.** The variable survives `restart`, `stop`
  + `start` and `heartbeat`, all verified live — but it does NOT survive a
  host reboot: `/run` is tmpfs, the registry has no env field, and the CLI
  help's "until the agent itself is destroyed" is not what ships (measured:
  deleting that file leaves the agent running with the variable gone; arm4).
  Until DF-BUNKER-131 lands, re-`env set` after any host reboot, or keep the
  value in script in the agent home instead.
- **Read the exit code, not the empty string.** `env get` deliberately exits 0
  when the key is absent (pipe-friendliness), and when the whole file is
  missing it prints a raw `awk: cannot open …` to stderr and still exits 0
  (DF-BUNKER-132). In a script, check the *output*, or use
  `bunker exec <id> -- printenv KEY` and inspect `$?` yourself.

Recipes that worked first try: `bunker env set df31 ABC=x --server srv`, then
`bunker exec df31 --server srv -- printenv ABC`; cross-agent isolation holds
(the env file of agent B is unreadable by agent A: `0700` directories), so a
secret set for one agent is safe from the others.

## Operator RBAC / scoped identities (verified live 2026-12-01 on bunker-drs-01 v0.4.0, CLI HEAD 40c7eaa; docs/dogfood/2026-12-01-operator-rbac.md, diagnostics §35)

`bunker operator create <name> --role operator` makes a scoped credential that
can drive agent lifecycle and nothing else. The RBAC split is honest — the run
verified spawn/exec/info/metrics/heartbeat/destroy work under the operator
token and `ServerInfo` / `QueryAudit` / `OperatorCreate` / `OperatorList` are
refused with `permission_denied`, all hash-chained into the audit chain under
`op:<name>`. Three first-mile realities to know before you promise any of it to
a teammate:

- The operator CANNOT register its own server alias with `bunker connect` until
  DF-BUNKER-136 lands — the connect verb makes the denied `ServerInfo` call. The
  workaround nobody should have to do by hand: clone the existing server block,
  rename it, swap `token:` to the operator credential, keep `cert_pin`.
- Every operator spawn carries one `GetSpawnProgress … permission_denied`
  beside the success (DF-BUNKER-137) and shows generic progress lines without
  the daemon's stage names. The spawn itself completes.
- `bunker status --server <operator alias>` reports `OFFLINE` rc=0 on the
  `ServerInfo` refusal (and after the identity is revoked) while `bunker list`
  exits 1 — check `list` before believing an OFFLINE banner (DF-BUNKER-138).
- Deleting the identity (`operator delete`) is immediate: the same alias used
  seconds later fails with `unauthenticated: invalid token`.



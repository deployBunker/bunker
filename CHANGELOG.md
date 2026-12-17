# Changelog

## Unreleased

### Fixed

- **`bunker ssh-config` — six lifecycle defects from the 2026-12-17
  independent practical audit, each pinned by real-OpenSSH tests.**
  - *verify no longer calls an entry "absent" just because HostName equals
    the alias.* `ssh -G` echoes an unknown alias back as its own HostName,
    and the old check treated ANY `HostName == alias` resolution as
    "entry absent or shadowed" — so a legitimate `add web --host web` always
    failed verification and was rolled back. Absence is now evidence-based
    (only a hostname that differs from intent AND equals the alias carries
    the hint), and verify gained an EFFECTIVENESS probe: the alias is
    re-resolved once through a throwaway copy of the config WITHOUT the
    managed block, and an identical resolution (the block is absent, fully
    shadowed by an identical earlier block, or entirely redundant with ssh
    defaults) now FAILS verification even when every per-check value happens
    to match intent.
  - *key paths with spaces are handled safely instead of refused.* ssh_config
    quoted arguments express spaces (and tabs), and OpenSSH honors
    `\"`/`\\` escapes inside them — so an IdentityFile under e.g.
    `~/my keys/` is now rendered as a quoted argument, round-trips through
    the real binary, and parses back unquoted for list/verify/agent. The
    refusal stays for what quoting cannot express: quotes, backslashes,
    control characters and leading comment starters (the unquoted-space
    shape remains a measured whole-file fatal on OpenSSH 10.2). This also
    covers agent-mode default keys and generated identities under a state
    dir whose name contains spaces.
  - *`remove --purge-key` unloads the ssh-agent BEFORE deleting the key.*
    Both `ssh-keygen -lf` (fingerprint) and `ssh-add -d` (unload) read the
    key FILE, so the old delete-first order made unloading impossible and
    left the credential usable in the running agent after the files were
    gone. The fixed order is fingerprint -> unload -> verify unload ->
    delete, with honest warnings when any step cannot be verified.
  - *subsecond `--lifetime` is refused instead of silently unbounding the
    key.* `--lifetime 500ms` used to normalize to `ssh-add -t 0`, and 0
    means NO expiry in ssh-agent — the exact opposite of what the operator
    asked for. Lifetimes below 1s are refused with the reason named;
    truncation may only ever shorten the window.
  - *remove no longer refuses an owned block because of a LATER unmanaged
    `Host <alias>` block.* first-obtained-value-wins means a twin after the
    managed block cannot shadow it, so the position-blind conflict scan
    (add and remove) is now position-aware: fresh adds still refuse any
    unmanaged twin (the new block appends last), updates only refuse twins
    that PRECEDE the managed block, and remove removes the owned block and
    reports the leftover twin with its line number plus its shadowing
    consequence.
  - *a failed add's rollback can no longer erase concurrent edits.* The old
    rollback restored the pre-write snapshot byte-for-byte, so an edit
    another session landed in the rollback window was destroyed. The
    rollback now reverts ONLY the alias's own managed block (removing it on
    a fresh add, restoring the previous block text on an update); every
    other byte — including concurrent edits — survives.

### Added

- **`bunker ssh-config add` refuses values that could corrupt the config or
  smuggle ssh directives.** `--host`/`--user`/`--key` values are now required
  to be single tokens (no whitespace or control characters) that do not
  start with a ssh_config comment starter (`#` or `;` — ssh reads the rest
  of the line as a comment, drops the value, and refuses the WHOLE file
  with "Missing argument"), and `--port`
  must be 1-65535; the store-level `addEntry` enforces the same rule for
  every caller, so a value like `10.1.2.3\n    StrictHostKeyChecking no` is
  refused with the file untouched instead of being written verbatim into the
  managed block (a newline ends the rendered line early and the remainder
  becomes directives — first obtained value wins in ssh_config, so an
  injected downgrade ahead of the block's own `accept-new` would silently
  win). Bracketed IPv6 literals (`--host '[::1]'`) are normalized to the
  bare literal in both source modes: ssh -G echoes the brackets (so a
  bracketed entry verified fine) while `HostName [::1]` can never be
  connected to. Found by the 2026-12-17 practical end-to-end battery
  (isolated-config IPv4 agent leg, ephemeral localhost sshd IPv6 leg, and
  the alias driven through the real Hermes SSH backend via the operator's
  `config.d` Include).

### Added

- **`bunker ssh-config` — the client-side OpenSSH integration lifecycle.**
  Registers Bunker targets (agents via the daemon, or operator-managed
  hosts) as MANAGED Host blocks in `~/.ssh/config`, between
  `# BEGIN/END bunker-managed <alias>` markers, so plain `ssh <alias>` /
  `scp` / editor remotes work. Non-destructive by contract: everything
  outside the markers is preserved byte-for-byte, an idempotent re-add
  rewrites nothing, a conflicting unmanaged `Host <alias>` block is refused
  instead of overwritten, and writes are flock-serialized and atomic (temp +
  rename). `add` verifies the freshly written entry with the REAL
  `ssh -G` and rolls the file back byte-exactly when the effective config
  does not match the intent (e.g. an earlier block shadows it);
  `verify` reports the same resolution comparison on demand. Identity
  lifecycle: host mode can generate a fresh ed25519 identity under the
  bunker state dir (never overwriting), `remove --purge-key` deletes
  state-dir identities only, and `agent add/list/remove` drive the
  operator's RUNNING ssh-agent (SSH_AUTH_SOCK required — bunker never
  starts a background agent) with a bounded default lifetime (4h,
  `--no-expiry` to opt out) and a verified add/remove. Safe defaults:
  `StrictHostKeyChecking accept-new` against the real known_hosts (never
  `no`, never `/dev/null`), `ForwardAgent no` unless `--forward-agent` —
  which prints an explicit credential-exposure warning (forwarding is
  interactive convenience, not unattended access). The help and README
  state the limits: a passing verification proves CONFIG RESOLUTION only —
  not reachability, authorization, or host integrity, and not a confinement
  or security guarantee.

- **Agent-user systemd units in-tree, with the 0700 confinement measured
  (SURF-002).** The toolsd socket-activation units that `bunker surface
  install` materializes on an agent now live in the repo
  (`systemd/user/toolsd.socket`, `systemd/user/toolsd@.service`), pinned
  byte-identical to the installer constants by tests. The surface verify step
  now measures the agent's runtime dir and hard-fails when it is not 0700,
  and the lifecycle contract is pinned as systemd --user socket activation —
  never an SSH login hook, so `exec`/`cp`/`deploy` stay untouched.
  See `docs/surface-socket-lifecycle.md`.

## 0.4.0 (2026-11-16)

Range `v0.3.0..HEAD`: 114 non-merge commits, of which 2 `feat` and 1 `fix`.
Board, foreman, docs and qa bookkeeping commits are not listed; the seven
`perf` commits are PERF-021 measurement records with no shipped behavior
change. This section is version-surface preparation only — the cut itself
remains gated (see docs/evidence/RELEASE-readiness-2026-11-15T1344Z.json).

### Held / not shipped in this release

- **Containment disclosure marker (GAP-067, ca927ae9) is not accepted as
  shipped behavior.** The stored verdict for judged commit `0325d3c6` is
  `passed=false` / `changes_required`
  (`.gitreins/history/2026-11-12/d17bbbcf/verdict.json`); the RELEASE-027
  decision record chose option (c), hold
  (`docs/evidence/RELEASE-027-decision-20261117T160350Z.md`).

- **`bunker-qa.sh` collect evidence path wiring (QA-BUNKER-FOREMAN-3,
  02eb50d4) remains held from accepted release notes.** Stored verdicts for
  judged commits `b49d4990` and `fbdf61dd` are `passed=false`
  (`.gitreins/history/2026-11-12/e3304f26/verdict.json`,
  `.gitreins/history/2026-11-12/ea7de237/verdict.json`, and
  `.gitreins/history/2026-11-12/dba1a2af/verdict.json`).

### Added

- **Container-mode command-builder scaffolding (GAP-065, 68bc13b8).**
  `internal/agent` gains the container-mode command-builder skeleton its
  callers will build on; scaffolding plus unit coverage only, no behavior
  change to existing spawn paths.

## 0.3.0 (2026-11-09)

Range `v0.2.0..v0.3.0`: 1191 commits, of which 33 `feat`, 148 `fix` and 11
`perf`. Board, foreman and harness bookkeeping commits are not listed. The
`0.2.1` version stamp and the CHANGELOG section it created were **never
tagged** (the cut was held on the pre-release gate defect fixed below), so
their entries ship here as well — see the last sub-section of this release.

### Added

- **`bunker reap` — one pass over every plane an interrupted destroy leaves
  behind (INT-HOST-007).** Dry run by default; `--apply` removes only entries
  whose user no longer exists, across rootlesskit AppArmor profiles, agent
  homes, systemd linger entries and the per-agent `/run/bunker/<id>` runtime
  directories that no destroy revisits when the destroy itself never ran. User
  lookups run concurrently (PERF-016, 2.1x) and the home-size walk is
  level-synchronous (PERF-015, 5.81x at load 59-62). A `Probe: partial` line
  means at least one plane was unreadable, so the counts are a lower bound.

- **`bunker key fetch` — the CLI recovery path for an agent whose key was
  lost (DF-BUNKER-73).** Re-fetches an agent's SSH key from the daemon with an
  operator token, so a deleted `~/.config/bunker/keys/<agent-id>` no longer
  means destroying a live agent. Spawn moved to the same operator-token path
  (DF-BUNKER-47-R2).

- **SSH key families and second-family recovery (QA-BUNKER-46).** An agent can
  carry a second key family so a rotated or lost primary key does not orphan
  it; the recovery ladder is documented in the runbook the row points at.

- **`hidepid` network mode (NET-BUNKER-011) and a namespace-aware port
  allocator (NET-BUNKER-009).** The procvis/hidepid mode vocabulary landed with
  its gates, units and detached-run wiring; port allocation now resolves
  per-network namespaces instead of assuming one flat host range. The
  startup-reconciliation and spawn-in-flight sweep fixes (FLEET-INFRA-1) close
  the pool leak and the race that let a reservation be reaped mid-spawn.

- **Named destroy refusals over the wire.** `DestroyAgent` now returns
  `FailedPrecondition` with the refusal's own message instead of a generic
  failure, so a client can tell "agent has live processes" from "agent not
  found" without parsing prose.

- **`agent-tools` delivery is automatic at spawn and reversible (TOOLS-003).**
  The tools an agent's editing verbs need are delivered when the agent is
  created, `--install` still works ad hoc, and `--uninstall` removes the
  delivered files and re-probes to prove absence.

- **`rest_addr` parity (QA-BUNKER-74).** `config.example.yaml` shows a
  reachable tailnet bind and the client's dial address derives from the same
  value, so an example config no longer documents a listen address the CLI
  never dials.

### Changed

- **Observability is loopback-only by default.** `bunkerd` exposes Prometheus
  metrics on loopback with a `bunker_webdav_enabled` discriminator, and the
  textfile shim refuses a non-`bunkerd` HTTP 200 instead of reporting a stale
  scrape as fresh (previously the shim's own health page could satisfy its
  freshness probe).

- **Spawn refusals are named.** `--network` is validated and unservable
  ingress combinations are refused before any state is created
  (DF-BUNKER-105); the uid-collision precheck steps over bounded residue
  instead of failing (INT-CI-060); `bunker list` bounds its connect phase so
  an offline server cannot hang the command; `bunker tunnel` no longer pins
  cloudflared's metrics listener to a host-global port (DF-BUNKER-104);
  `bunker iobattery` classifies unsupported write shapes as their own outcome
  rather than a raw error (DF-BUNKER-101); `make install` honours `PREFIX` and
  `DESTDIR`; persistent `exec` pins `TMPDIR` inside the agent's data dir.

- **Performance (measured, not asserted).** Canonical audit verification reads
  the raw stored bytes instead of re-deriving fields (PERF-017, 3.55x),
  bounded audit queries use an O(1) backward scan (PERF-003), `bunker reap`
  classifies user lookups concurrently (PERF-016, 2.1x) and `bunker homes`
  walks sizes in parallel (PERF-015, 5.81x under load).

- **The rootless installer is pinned to an immutable commit template**
  (commit `d492f85d`), closing the last moving-URL input in the supply-chain
  manifest path.

### Fixed

- **The local release gate no longer forbids the release order it documents
  (RELEASE-021).** `scripts/pre-release-check.sh` tree mode failed whenever
  `git describe --tags --abbrev=0` was not exactly `v<version>`, so the bump
  commit — which by `docs/release-checklist.md` must pass the gate BEFORE its
  tag exists — could never be green locally: with the v0.2.1 stamp already on
  the tree the gate said `FAIL: newest tag v0.2.0 != v0.2.1`, and the same
  commit sequence for v0.3.0 said `!= v0.3.0`. That made RELEASE-020's
  "gate must exit 0, create no tag" criteria mutually unsatisfiable. The gate
  now mirrors CI's INT-CI-072 policy: a newest tag OLDER than `Version` is the
  between-tags bump state and prints a `WARN` naming the `git tag` step, while
  a `Version` that has gone BEHIND the newest tag is still a hard `FAIL`
  (released versions are not reverted); source disagreement and the
  `## Unreleased` heading rule are unchanged, as is `--tag` mode.

- **A client deadline is not the daemon's verdict, and `destroy --timeout`
  exists (DF-BUNKER-61).** `bunker destroy` reported
  `destroy agent: deadline_exceeded: context deadline exceeded` for an agent the
  daemon then destroyed fine — the CLI's own deadline expired while the
  daemon's teardown was still working, and the CLI turned that into a hard
  failure statement. On a deadline expiry destroy now **re-lists** the daemon's
  agents before saying anything: gone → it reports the agent destroyed and
  exits 0; still listed → it reports the destroy as NOT CONFIRMED (with the
  `bunker info`/retry guidance) and exits non-zero; listing impossible → same
  fail-closed report naming the reason. It never resends the destroy while one
  may be in flight (two archives + `userdel` on one home is the opposite of
  idempotent), so the confirmation is read-only. `--timeout <duration>` sets an
  explicit client deadline in place of the size-derived one (DF-BUNKER-81) and
  skips the size probe — for a home whose derivation is too short, or when a
  failed probe left the floor. Raising the deadline is always safe; lowering it
  below the daemon's archive budget aborts the archive and the daemon refuses
  the destroy with the home retained.

- **Agents can reach their own docker socket again (INT-CI-080).** The
  ISO-002 path-visibility fix set `/run/bunker` to `root:0700`, which sealed
  tenant enumeration but also removed the others-execute bit that every agent
  needs to traverse to its OWN control channel
  (`/run/bunker/<id>/docker.sock` — the `DOCKER_HOST` handed to it in
  `authorized_keys` and `.profile`). Every agent-side docker command therefore
  failed with `permission denied while trying to connect to the docker API at
  unix:///run/bunker/<id>/docker.sock`, while every root-side check kept
  passing (root bypasses DAC, and the `ssh -L` tunnel endpoint is opened by
  sshd's privileged monitor) — which is how it reached CI as a green "docker
  socket exists" cell followed by agent-side failures. The parent is now
  `root:0711`: no group/world READ (no enumeration, unchanged threat model),
  others execute-only. `AssertAgentRunRoot` reddens on `0700` as well as on
  `0755`/`0750`, and `EnsureAgentRunRoot` repairs a host left in the old state
  on the next spawn. The E2E battery now probes reachability AS THE AGENT
  (`docker info` through `bcli exec`) instead of stat-ing the path as root, and
  section 8 keeps each spawn's output and waits per pid, so a failing spawn
  reports its cause instead of aborting the run with `command failed (exit 1)
  at line N: wait ...`.

### Landed between v0.2.0 and the 0.2.1 version stamp (2026-10-02 → 2026-10-17)

- **The bunker-fs mount's write shape is documented, printed and carried on its
  refusals (DF-BUNKER-100).** A dogfood session cloned a repository onto a
  bunker-fs mount and lost an afternoon: `git init` fails with `chmod on
  .git/config.lock failed: Operation not supported`, and `>`/`>>` onto an
  existing path are refused `EOPNOTSUPP` — while nothing in the CLI or the docs
  said the mount publishes WHOLE FILES only. The contract now exists in one
  place (`internal/fsclient/writeshape.go`) and is printed by `bunker fs mount`
  in its help text and once more in the banner at the moment of mount, and
  recorded in README, docs/mount-drivers.md §4, docs/spec/BFS-005 §5.5 and the
  dogfood report. The refusals got the same treatment: an in-place write through
  a handle that is not a create is now a NAMED refusal (`write_shape_unsupported`,
  the same cause the BFS-030 resize refusal already used) counted in the mount's
  `write_shape` status block with the path that was refused, `chmod`/`chown`/
  `utimes` log the reason git cannot run on the mount (FUSE carries no text back
  to the caller, so the errno there is necessarily the bare `EOPNOTSUPP`), and
  every write-shape refusal's message text now ends with the contract's compact
  form — the shape that works and the remediation — instead of only the
  the `Operation not supported` the kernel hands the caller.

- **Supply-chain pinning (GAP-135): the installer's downloads and the base
  images are pinned by version + sha256/digest.** The rootless install path
  used to fetch its inputs by MOVING URLs and execute them:
  `https://get.docker.com/rootless` (run as the agent user, writing executables
  into its `~/bin`) and `https://github.com/<project>/releases/latest/download/
  <binary>` for slirp4netns / fuse-overlayfs (installed on the agent's `PATH`);
  customized agent images built `FROM docker.io/library/ubuntu:24.04` — a tag,
  i.e. whatever that tag pointed at on the day of each build. All of them now
  come from a manifest checked into the repo and embedded in the binary
  (`internal/supplychain/manifest.json`), and every consumer VERIFIES before it
  executes, extracts or builds: a mismatch is a named error
  (`supplychain.ErrChecksumMismatch`, `*MismatchError` with expected vs actual
  digest) that removes the artifact and fails the spawn — never a warning, and
  never a fallback to the unverified bytes. The prebuilt binaries are pinned to
  release assets (`v1.3.6`, `v1.18`), the installer script by the
  docker-install commit it was built from, and each base image by the digest of
  its multi-arch manifest list, which the `FROM` line now carries as
  `name@sha256:<digest>` (docker verifies it, so a substituted image fails the
  pull). Two pins are structural rather than conventional: the host installer
  cache key embeds the pinned digest, so a re-pin can never be served the
  artifact the previous pin downloaded, and `Spec.CacheKey()` hashes the pinned
  reference, so a re-pin invalidates the per-agent image cache. Re-pinning is a
  reviewed manifest edit with a documented procedure and a live upstream probe
  (`BUNKER_LIVE_PIN_PROBE=1`) — see docs/supply-chain-pinning.md.

- **Per-agent resource events (GAP-121): see what an agent HIT, not just what
  it is using.** `bunker resource-events <agent-id>` surfaces the cgroup v2
  ceiling events — `memory.events` (`max`, `high`, `low`, `oom`, `oom_kill`,
  `oom_group_kill`) and `pids.events` (`max`) — plus the observed memory and
  pids peaks. `bunker metrics <agent-id>` gains a one-line `Ceiling events:`
  summary pointing at it. Counters are cumulative for the cgroup's life (an
  event count, not a rate). Honesty rules are built in and tested: an
  unreadable cgroup renders as `UNAVAILABLE`, and a daemon predating the
  surface as `NOT REPORTED` — neither is ever rendered as a clean zero; a peak
  carries its source, because a kernel `memory.peak`/`pids.peak` and the new
  daemon sampler (30s, running agents only, pruned with the live set) are not
  interchangeable — the daemon value is labelled `a LOWER BOUND`. Wire surface:
  `ResourceEvents` on `AgentMetricsResponse` (field 11), served by both the
  `Bunkerd` and `Agent` services (an agent-scoped credential can read its own
  events). Reference: docs/resource-events.md. Proto codegen is now
  reproducible: `buf.gen.yaml` pins `protocolbuffers/go:v1.36.12` and
  `connectrpc/go:v1.19.0`, the versions that reproduce the committed generated
  code byte-for-byte.

- **Operators & RBAC (GAP-130): per-operator identities with roles.** New
  `bunker operator create|list|delete` (admin only) provisions named
  credentials with one of three roles — `admin` (everything, incl. operator
  management), `operator` (agent lifecycle only; operator management, key
  and secret lifecycle, audit query and host-level server info are denied
  with `permission_denied`), and `agent:self` (a machine identity bound to
  one agent: name IS the agent id). Legacy credentials (master token, master
  JWT, agent sub-keys) keep their exact pre-GAP-130 behavior. Enforcement
  runs as an RBAC interceptor after auth and audit (denials are
  hash-chained, naming the denied operator `op:<name>`); identities persist
  in `<base_data_dir>/operators/operators.jsonl` (0600); tokens are shown
  exactly once and stored only as SHA-256 hashes. See README
  "Operators and RBAC (GAP-130)" and docs/integration.md §4.

- **Destroy gate remedy made self-satisfying for rootless agents
  (DF-BUNKER-66):** `bunker destroy` (and `bunker renew`) used to refuse with
  `live_processes` while counting the rootless-docker login session's OWN
  `default.target` services — dbus-daemon, pipewire, wireplumber,
  mpris-proxy — that no agent-side action could stop (the user manager
  respawns them; `bunker exec` reaps its children on session close), so
  renewing any agent that had ever run rootless-docker required a host-root
  maintenance window. The destroy path now stops that session infrastructure
  itself — the systemd user manager first (the respawner), then the session
  services, with a bounded SIGKILL pass over anything that survives — and the
  live-process gate absorbs whatever session-infrastructure remainder
  survives the grace windows (extending DF-BUNKER-56's session-pair
  absorption). A refusal now names ONLY real operator processes (a
  scheduler daemon, a node server), and its remedy text says so. Reported
  in docs/dogfood/2026-09-25c; recipe updated in docs/renewal.md.

- `bunker agent-tools --install` now DELIVERS `rg` and `gopls` at runtime
  (DF-BUNKER-57): on SSH-based agents no image-spec path exists, yet the probe
  names rg REQUIRED — the install pulls the same pinned, signature-verified
  apt archive (`apt-get download` + `dpkg-deb -x` into the agent's `$HOME/bin`)
  and bootstraps a checksum-pinned Go toolchain for module-aware
  `go install golang.org/x/tools/gopls@latest` (GOBIN on the agent PATH). Every
  stage is re-probed; the install fails naming any tool it could not prove
  installed. `--uninstall` removes the runtime-delivered files too. The
  runtime-deliverable set is pinned to the spawn-time `AgentToolPackages` by
  test.

- Delivered tool set for the remote-editing verbs (TOOLS-B2): `rg` via apt
  `ripgrep` and the Go language server via `go golang.org/x/tools/gopls@latest`
  ship through the image-spec package-add path, recorded canonically in
  `internal/imagespec` (`AgentToolPackages` / `AgentToolSpec` — the exact
  directive `bunker agent-tools` prints), pinned by tests, and documented in
  README + specs/image-spec.md. See specs/image-spec.md §3 for the full
  delivered set.

- `bunker pull <agent-id> <remote-path> [local-dir]` copies a file FROM an
  agent's environment to the local machine (`bunker cp` is push-only);
  `--recursive` copies directories (FEAT-CLI-PULL-001, commit 558f8956)

## 0.2.0 (2026-10-01)

Commits after the `v0.1.4` release tag. Everything below is in the tree but not
in the newest release tag, so it is what the README marks as *requires a build
from HEAD*.

### Changed

- **Security (GAP-128): `bunker spawn` no longer ships the agent's SSH private
  key inside the spawn RPC response.** The wire default is key-free: a spawn
  response carries `ssh_private_key` only when the caller explicitly sets the
  new `return_ssh_private_key` request flag, and the field itself is marked
  deprecated in the proto. `bunker spawn` (the CLI) is unaffected from the
  operator's point of view — it now fetches the key through the new
  master-credential-gated `GetAgentKey` RPC after spawn and still writes it to
  `~/.bunker/keys/<agent-id>` (mode 0600). `bunker destroy --keep-key` and the
  key-reuse workflow are unchanged. Raw RPC callers: set the flag to keep the
  old behavior, or call `GetAgentKey` (authorized exactly like exec/destroy —
  master token / master JWT; agent-scoped sub-keys are rejected).

### Added

- **Stable-identity renewals (DF-BUNKER-34).** `bunker renew --agent-id <id>`
  destroys and re-spawns an agent under its STABLE id, so the home path
  (`/home/bunker-<id>`), the system user and every stored path survive a
  renewal unchanged; without `--agent-id` the command REFUSES with the recipe
  (docs/renewal.md). The pre-flight drift report scans the current home's
  systemd `--user` units, cron entries and config files for references to the
  old home path and prints every hit (report-only — never rewrites). A new
  `RenewalDriftReport` RPC carries the scan; a daemon predating it warns
  instead of blocking the renewal.
- **Loud destroy on live processes (DF-BUNKER-34).** `bunker destroy`
  verifies the agent's uid owns no live process (read from /proc) before
  `userdel -rf` and refuses with a `live_processes` error naming the uid and
  every process; `--force` does not bypass the gate. A userdel failure that
  is not the user-absent class is now a hard `userdel_failed` error carrying
  the surviving-process evidence, never the historical silent not_found.
- **Orphan-uid detection on info/list (DF-BUNKER-34).** An agent whose user
  record is gone while processes still run under its uid — the state that
  made a destroyed agent look healthy for 20+ hours — is now reported on
  `bunker info` and `bunker list` (wire field `orphan_uid_detail`; rendered
  as a named warning block). Non-empty only for the orphan class: absence is
  never a fabricated "healthy".
- Agent lifecycle commands: `bunker stop <agent-id>` pauses an agent without
  destroying it (its Linux user, home, container and allocated port range
  survive), `bunker start <agent-id>` re-arms it, and `bunker restart <agent-id>`
  does both in one call to recover a wedged session while resetting the heartbeat
  expiry
- Local host-maintenance commands: `bunker homes` / `bunker homes prune` report
  and remove orphaned `bunker-*` home directories, and `bunker linger` /
  `bunker linger prune` do the same for stale `systemd` linger entries
  (`--dry-run` first; fail-closed on an inconclusive user lookup)
- `bunker host-provision` installs, inspects (`--status`, `--json`) and removes
  (`--uninstall`) the host-side per-agent `/tmp` isolation boundary — dry run by
  default, and it requires the daemon to report the `isolation-grant` capability
- `go run ./cmd/docs-drift` (also `make docs-check`, wired into CI): a
  deterministic offline check that the README's documented CLI surface exists in
  the newest release tag or is marked as requiring a build from HEAD, that no
  release tag older than the newest one is presented as current, and that this
  section exists while commits sit after the tag

- `make test-sh` (DF-BUNKER-25): runs `scripts/install_test.sh`, a network-free
  suite of 49 assertions — unsupported platform refuses with exit 42, checksum
  mismatch refuses with exit 42 and installs nothing, a missing SHA256SUMS entry
  refuses, `--from-dir` installs both binaries for the plain and
  `bunker-<os>-<arch>` layouts and is idempotent, the default release path
  installs from a `file://` mirror for both the latest and the tag-pinned asset
  URLs, `--dry-run` writes nothing, and `--build` without a Go toolchain names
  the README section instead of surfacing Error 127
- `scripts/install.sh` (DF-BUNKER-25): one-command install for a fresh host —
  the default mode downloads the prebuilt release assets for linux/amd64 or
  linux/arm64 and verifies both binaries against the release's `SHA256SUMS`
  before anything is written; `--from-dir` installs local binaries
  (offline/air-gapped), `--build` builds from the checkout with `go build` and no
  `make`, plus `--version`, `--dir`, `--dry-run` and `--help`. It refuses with
  exit 42 on an unsupported platform, a checksum mismatch or a missing checksum
  entry, falls back to `$HOME/.local/bin` when `/usr/local/bin` is not writable
  instead of escalating privileges, and smoke-checks the installed binary's
  `--version` (warning when the version stamp is missing)
- `make release-binaries` (DF-BUNKER-25): the single source of truth for the
  release artifacts — cross-compiles linux/amd64 and linux/arm64 for both
  `bunker` and `bunkerd` with the same ldflags as `build`, then writes
  `SHA256SUMS` and copies `scripts/install.sh` into `dist/`
- TLS certificate pinning for the CLI (GAP-127): `bunker connect --tls
  self-signed https://host:9090` observes the daemon's leaf certificate over a
  real TLS handshake, prints its sha256 fingerprint loudly, and stores it as
  `cert_pin` on the server entry. Every later command — `status`, `list`,
  `spawn`, `exec`, `destroy` — verifies the leaf against that pin, so a
  self-signed daemon no longer needs `--tls-insecure`. A changed certificate is
  a non-zero-exit refusal naming both fingerprints and the deliberate re-pin
  command (`--accept-cert`); a self-signed server with no pin and no first-use
  mode is refused with instructions; a contradictory `cert_pin` + `tls_insecure`
  entry (or `--tls self-signed --tls-insecure` on one command line) is refused.
  `--tls system` verifies against the system root store and plain-HTTP loopback
  stays the zero-configuration dev path. The new config keys are optional, so
  configs written before this change load and behave exactly as before, and the
  README quick-start now connects over TLS by default
- `.github/workflows/release.yml` (DF-BUNKER-25): on a `v*` tag it calls
  `make release-binaries` (the build commands are not duplicated in YAML) and
  publishes `bunker-linux-amd64`, `bunkerd-linux-amd64`, `bunker-linux-arm64`,
  `bunkerd-linux-arm64`, `SHA256SUMS` and `install.sh` as a GitHub Release,
  idempotently: an existing release for the tag has its assets replaced
  (`--clobber`) and the workflow asserts all six names are attached
- Makefile `check-go` guard (DF-BUNKER-25): `build`, `build-daemon`,
  `build-cli`, `install` and `release-binaries` refuse with the documented
  recovery steps (README Install section, tarball URL, PATH export, and the
  `$HOME` extraction pitfall) when no Go toolchain is on PATH, instead of
  surfacing `sh: 1: go: not found` (exit 127)

### Fixed

- **`bunker destroy` is finishable on a rootless-docker home (DF-BUNKER-81).**
  An agent home whose bulk is the rootless docker data-root
  (`<home>/.local/share/docker` — 442M of a 688M home on the dogfood host) could
  not be destroyed: the archive `tar` was bounded by a fixed budget (the CLI's
  30s deadline, later a 15s compensating-step budget), its `gzip` child was
  SIGKILLed at ~28s, and the fail-closed archive gate correctly refused the
  delete — five attempts, five `home_retained` refusals, agent still `running`,
  and each attempt leaking a truncated tarball. Three changes fix it. (1) The
  archive budget is derived from the home's SIZE
  (`config.ArchiveBudgetForHomeSize`: base + bytes/4MiB/s, floor 10m, cap 4h) and
  the CLI's deadline follows it with a margin and a printed
  `home <size>; archiving before delete, deadline <d>` progress line, so no
  fixed literal can race a large archive again. (2) The agent's own rootless
  docker data-root is EXCLUDED from every archive — it is runtime state
  (container/overlay layers) the daemon rebuilds, not user data — which both
  shrinks the artifact and removes the bytes that made it slow; a docker-only
  home still produces a verified archive. (3) The archive is still fail-closed
  and still removes a partial tarball on any failure (including a `tar` that
  writes and then exits non-zero), and `bunker destroy` now surfaces the
  operator opt-out `--archive=false` / `--purge` (wire field `skip_archive`) to
  skip the archive for ONE destroy — the per-destroy equivalent of
  `destroy_home_policy: purge`, deleting the home with NO copy.
- `.github/workflows/release.yml` (INT-CI-021): a `workflow_dispatch` re-run of
  an existing tag took its workflow *definition* from the dispatching ref (main)
  while checking out the tag's *tree*, so `make release-binaries` was invoked in
  a tree that predates the target — `v0.1.4`'s tree (`cef10fc`, 2026-09-12) is
  six days older than the release machinery (`777a0cd`, DF-BUNKER-25) and the
  run died in 26s with `make: *** No rule to make target 'release-binaries'.
  Stop.` (run 35425592977). The workflow now resolves the build entrypoint from
  the checked-out tree itself (`make -n release-binaries`, a dry run that
  executes no recipe) with an unconditional, fail-closed step that names the
  tag, the missing ingredients and the remedy, gates the build on that
  resolution, and never checks out, archives or builds another ref — so assets
  can no longer be published under a tag from a different tree. The verification
  step also gained the provenance check it was missing: the checkout must be the
  tag commit and every binary must embed it as the toolchain's `vcs.revision`
  (`go version -m`), since a `bunker <version>` stamp alone is satisfied by a
  build of any ref stamped with the tag's version. Both properties, plus the six
  assets, the amd64/arm64 `GOOS`/`GOARCH` checks, the `SHA256SUMS` verification
  and the byte-identical installer, are pinned by `internal/releasecheck`
  (`go test ./...`), which executes the workflow's own entrypoint resolver
  against the historical tag trees offline.
- `docs/release-checklist.md` and `scripts/pre-release-check.sh` (RELEASE-004):
  the documented cut procedure plus its fail-fast local gate — the script
  verifies before any push that `internal/version/version.go`, the newest
  `## N.N.N` CHANGELOG heading and the Makefile `VERSION ?=` agree, that the
  newest tag is consistent with the version (equal is clean; a newest tag OLDER
  than the version is the documented between-tags bump state and warns instead
  of failing, mirroring CI's INT-CI-072 parity warning, while a version BEHIND
  the newest tag still fails; skipped with a warning in tag-less checkouts,
  like CI), that the first CHANGELOG heading is `## Unreleased`, and via
  `--tag <tag>` that a freshly cut tag's own tree declares the tag version
  (the exact grep CI's tag build check runs), so a bare tag push can no longer
  go red on "Version authority check" / "Tag build check"

### Docs

- README: the documented CLI surface is split into "in the newest release tag"
  and "requires a build from HEAD" instead of documenting commands the
  `go install ...@latest` path cannot run, and the freshness note no longer calls
  `v0.1.3` the newest release — it is `v0.1.4` (GAP-081)
- README (DF-BUNKER-25): the one-command installer is the first documented
  install path, the build-from-source path documents obtaining Go on a stock
  Debian/Ubuntu host (tarball under `/usr/local/go` plus the PATH export, with
  the `GOPATH == GOROOT` pitfall called out for a `$HOME` extraction), and the
  former "the repo does not ship prebuilt binaries" note now describes the
  release-asset path

## 0.1.4 (2026-09-13)

### Added
- Durable agent registry (GAP-070): append-only JSONL lifecycle log (spawn/heartbeat/destroy) replayed at startup so a `bunkerd` restart never orphans live agents; startup reconciliation of unmanaged `bunker-*` users (`destroy` default, `adopt` opt-in via `agent.reconciliation.mode`); `bunker registry compact` for rotation; the daemon refuses to start when the registry is enabled but its file cannot be opened

## 0.1.3 (2026-08-20)

### Fixed
- `go install github.com/deployBunker/bunker/cmd/bunker@latest` serves HEAD again — v0.1.3 cut as a fresh version at HEAD (97 commits past v0.1.2) so fresh installs get the DOGFOOD-008 `spawn` positional agent-id binding and the README/SKILL.md-documented behavior; tag==version==CHANGELOG parity restored (GAP-046)

## 0.1.2 (2026-08-15)

### Added
- E2E VERIFY-PASS artifact for the release — `docs/dogfood/2026-08-15-gap-044-e2e.md` runs the full battery against the tagged tree on bunker-mvp in coexist mode (GAP-044)

### Fixed
- `go install github.com/deployBunker/bunker/cmd/bunker@latest` serves the current release again — v0.1.2 cut as a fresh version because the force-moved v0.1.1 tag left the module proxy permanently serving the stale pre-bump zip; the tag-build CI gate now derives the expected version from the tag name (GAP-043)
- `bunker --version` prints the same 5-field block as `bunker version` — consistent UX-005 version contract (GAP-045)

## 0.1.1 (2026-08-10)

### Added
- `bunker ssh <agent-id> [command...]` — interactive session into an agent (GAP-034)
- `bunker --version` via cobra (GAP-035)
- `bunker systemd` helpers no longer hidden in `--help` (GAP-033)
- CI: CLI-surface smoke (`--version` + `ssh`/`systemd` in `--help`) and a version-authority check (latest git tag == `bunker version` == CHANGELOG top entry) on every push (GAP-036/GAP-038)

### Fixed
- `go install github.com/deployBunker/bunker/cmd/bunker@latest` works from a fresh checkout — generated protobuf code is now committed (GAP-027)
- `go install @latest` ships the full CLI again — the v0.1.1 tag was re-cut at HEAD after being cut from a pre-bump commit that built a 0.1.0 binary without `ssh`/`systemd`; CI now builds from the tag itself (GAP-041)
- `bunker version` reports a real commit and build time on `go install` builds — VCS metadata from the embedded build info (`debug.ReadBuildInfo`) is used when ldflags are absent, with the module version as a last-resort commit (GAP-042)
- Deterministic agent PATH — exec builders no longer inherit the daemon's ambient `$PATH` (GAP-030)
- Version defaults aligned across source, tags, and docs (GAP-031)
- `bunker status` exits non-zero when no servers are configured, matching `list`/`spawn`/`info` (GAP-037)

### Docs
- Agent port range, `max_agents` default, and demo port corrections across docs (GAP-028/GAP-029/GAP-032)

## 0.1.0 (2026-07-06)

### Features
- Multi-server support: `bunker use <server>` and `bunker status --all-servers`
- Rootless Docker container support with user namespace remapping
- Cloudflare tunnel auto-provisioning per container
- mTLS between CLI and server with certificate generation
- JWT-based API key authentication with scope enforcement
- cgroup resource enforcement (CPU, memory, PID limits)
- Tailscale integration for private networking
- Hermes Agent auto-provisioning inside containers
- Hilo code intelligence integration
- systemd unit generation for bunkerd
- CLI commands: spawn, destroy, list, info, exec, connect, status, use, mount, metrics, heartbeat

### Tests
- 459 test functions across 50 test files (532 test cases)
- 14 packages, all passing
- Live E2E battery on bunker-mvp

### Infrastructure
- Go 1.26.5
- ConnectRPC (gRPC-compatible)
- Docker SDK
- Cloudflare API

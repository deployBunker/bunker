# Both-ways: using a bunker mount AND the verb layer

One page, so you don't have to rediscover which side fits which job.

## The two ways

| | **Mount** (`bunker mount`) | **Verb layer** (`bunker exec`, and the file verbs as they land) |
|---|---|---|
| How it works | The agent's workspace appears as a local directory over SSHFS | RPC to the agent; every call is targeted and attributed |
| Copy from agent | — | `bunker pull <agent-id> <remote-path> [local-dir]` uses SCP over SSH to copy files from the agent; `--recursive` handles directories |
| Best at | Reading, grepping, diffing, inspecting git history, small edits — highest fidelity because it **is** a filesystem | Writes that must be targeted; anything that must not be able to wander to another tree |
| Bad at | **Builds/tests** — the toolchain reads thousands of small files over SFTP; locally it is 10–100× slower and burns the very CPU offloading was meant to save | Bulk reading; output is capped and encoded, so a huge grep is a bad fit |
| Failure shape | A dropped transport becomes **visible at the next syscall** (bounded, named); nothing silently half-applies | Refusals are explicit (`no target bound: pass --server/--agent`) and binding is per-session |

## The one rule

**Builds are always remote.** Inside a mount this is enforced, not advised:
mount writes a marker at the mountpoint root, and the shell wrappers from
`eval "$(bunker guard install)"` refuse `go`/`make`/`cargo`/`npm`/… with a
message naming the remote command. Bypass with `command go …` if you truly know
better; `bunker umount` removes the marker, so a stale marker can never refuse
a legitimate build later.

## When to use which

- **Explore / inspect / review** → mount. `git log`, `grep`, reading a file — the mount is a filesystem, full stop.
- **Small, known edits** → either. Prefer the mount for interactive work; prefer a verb when the edit must be refused-on-unbound (scripts, automation).
- **Automation / scripts** → verbs. Binding is explicit per invocation, so a script cannot silently re-target whichever server a sibling session last `use`d.
- **Anything that compiles** → remote, via `bunker exec <agent-id> -- go build ./...` (the guard will say so if you forget).

## Durability guarantees (what happens when the network does something)

- A blip (< the alive window) is absorbed by `-o reconnect` — no operator action.
- A dead transport is **refused at write time** within the bounded window (never an indefinite hang, never a phantom success).
- A crashed mount leaves a stranded mountpoint that the next `bunker mount`/`bunker umount` clears automatically.
- Every mount **prints the workspace identity** (`<remote> [<branch> @ <head>]`); `--expect-workspace deployBunker/bunker` refuses to mount anything else, so aiming at the wrong tree is an error, not a silent surprise.

## Known limitations (documented, not hidden)

- Mount fidelity is verified against a live agent in the GAP-112 live battery; the divergence list lives with that evidence rather than here.
- Files cached by the kernel on a dead transport serve stale reads until the recovery window elapses — the write guard refuses first, so a stale read cannot mask a lost write.
- The verb layer's binary-safe reads and stdin (GAP-094) are **live in the CLI** (`--stdin`, `--base64`, `--exec-cap`); see Exec fidelity below.

## Mount paths and namespacing (GAP-113)

A mountpoint is `<root>/<server>/<agent-id>`, where root is `$BUNKER_MOUNT_ROOT`,
then `$XDG_RUNTIME_DIR/bunker/mnt`, then `~/.bunker/mnt`. The **server is part of
the path** deliberately: agent ids are unique per server, not globally, so two
bunkers each running an agent named `dev` would otherwise share one mountpoint —
the second mount would collide with the first server's live mount, and an
operator could read the wrong tree believing it was theirs.

- Ids containing `/`, `..` or control characters are reduced to a single safe
  path component, so an agent id can never escape the mount root.
- `bunker umount <agent-id>` searches the namespaced layout and the pre-GAP-113
  `<root>/<agent-id>` layout, so mounts created before this change still clean up.
- If the same agent id is mounted from **more than one server**, `umount` refuses
  and names both paths rather than guessing: silently unmounting the wrong tree
  is the failure the namespace exists to prevent. Pass the mountpoint explicitly
  to choose.

## Exec fidelity (GAP-094)

- `--stdin <file|->` pipes a payload (or bunker's own stdin) into the remote command; binary-safe via temp file, natural EOF.
- `--base64` returns stdout/stderr base64-encoded per frame so non-UTF8 bytes survive text-only transports.
- `--exec-cap N` lowers (never raises) the per-direction output cap; the FINAL frame carries a truncation notice naming the cap and the remedy (narrow the command, or fetch the file with `bunker cp`). Output is never silently dropped.

## Which bunker? Constant surface, runtime instances (GAP-106)

The verb layer does not grow a tool per bunker. Its catalog is **fixed at
thirteen** for one registered server or fifty; "which bunker" is a runtime value
resolved per call, not a registration.

- `bunker_list` — discover which bunkers exist. One local read of the CLI config;
  no daemon, no network. Reports `active_server` for information and never binds
  with it.
- `bunker_switch(name)` — bind THIS session to a named bunker. The bind is
  session state (one file keyed by the session id), never a write to the shared
  config, so a switch cannot re-target a sibling session the way the shared
  `active_server` default once did. An unknown name refuses and names the known
  bunkers.
- `bunker_hold(name=…, release=…)` — report which bunker this session is on and
  which tier resolved it; `name` also binds, `release` clears.

Resolution order, unchanged and fail-closed at the end:

    explicit `server=`  >  session hold (switch/hold)  >  BUNKER_SESSION_TARGET  >  refusal

A capability the target lacks is an **error** (`capability_unavailable`, naming
what is absent) while the verb stays on the surface — variance is never a
dynamically shrinking tool list. The invariant is pinned by
`tools/test_bunker_shim_instances.py`: a 1-server and a 20-server config must
register an identical tool set.

## Bulk transfer vs the mount (SURF-014)

The mount is an EDIT channel. **bulk transfer** — whole repos, build outputs,
anything at or above the 8 MiB threshold — goes through `bunker cp` (scp), not
the mount. Measured 2026-09-23: a 637M clone write-through the mount reached
202M in ~10 minutes and wedged in uninterruptible D state; `bunker cp` moved
the same payload into the workspace in 28s (7.3 MB/s — roughly 150x). Raw disk
is not the limit (dd measured 890 MB/s to the workspace).

- **Small files (below the threshold):** the mount is unchanged — that is what
  it is for (editors, patch, git read paths).
- **Large files:** `bunker cp <agent-id>:/path <local>` for a single file;
  `bunker deploy` (recursive scp of a tree) or `bunker pull` for trees.
  Never clone or write hundreds of MB through the mount.
- **The routing switch** is `bulk_transfer_uses_bunker_cp` in the daemon
  config (`config.yaml`, **default ON**; env override
  `BUNKERD_BULK_TRANSFER_USES_BUNKER_CP`). OFF restores the historical
  everything-through-the-mount behaviour byte for byte. When ON, a successful
  `bunker mount` prints a large-file advisory on **stderr** (exit codes and
  stdout parsing untouched; silent entirely when the flag is off).
- The decision seam is `cli.UseBulkTransfer(size, flag)` /
  `cli.LargeFileMountWarning(size, flag)` in `internal/cli/transfer.go`,
  table-proven by `internal/cli/transfer_test.go`.


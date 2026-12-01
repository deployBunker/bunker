# Renewal Recipe — stable agent identity across renewals (DF-BUNKER-34)

**Status:** v1 (2026-09-24). The recipe this document describes is enforced
by `bunker renew` (requires a build from HEAD): the command REFUSES to run
without a stable agent id, so the anonymous-spawn renewal that caused the
aa189273 → eduos-agent → 2cdce4d0 home-path chain can no longer happen
silently.

## The rule

A renewal = destroy + re-spawn on the same host. The agent id IS the
identity: `/home/bunker-<id>` (the home path), `bunker-<id>` (the system
user), the SSH identity and every stored path (fleet.toml, scheduler.db,
systemd units) derive from it. Therefore:

> **Every renewal MUST carry the same `--agent-id` it renews.**

An anonymous spawn mints a new random id and a new home path every time.
Everything long-lived under the old home — systemd `--user` units
(duckbrain-local.service :3000, sync timers, forward services, docker
units), cron entries, config files — keeps pointing at the old home while
its user no longer exists. On the host where this was measured, five unit
files had to be rewritten by hand and a scheduler daemon kept ticking
against a deleted workdir for 20+ hours.

## The supported command

```bash
bunker renew --agent-id <agent-id> [--ttl 7d] [--server staging]
             [--preset standard] [--no-destroy]
             [--skip-drift-check | --force]
```

| flag | meaning |
| --- | --- |
| `--agent-id` | REQUIRED. The stable id to renew — the home path `/home/bunker-<id>` and every stored path follow it. |
| `--ttl 6h\|24h\|7d` | TTL for the re-spawn; empty = the daemon default. |
| `--preset open\|standard\|hardened` | Safety preset for the re-spawn. Resolution: `BUNKERD_SAFETY_PRESET`, then the server's config, then the built-in default `standard` (GAP-117). |
| `--no-destroy` | **Report-only arm**: runs the drift pre-flight and exits. Nothing is destroyed or re-spawned and no agent config is touched, so it is safe against an agent that must stay running (a drift audit before a planned renewal). |
| `--skip-drift-check` | Skip the pre-flight drift check entirely — use when the agent's old home holds no host-side state, or on a daemon that cannot serve the check. |
| `--force` | Proceed even when the pre-flight drift check FAILS (emergency renewal: the stale-reference report is unavailable and the renewal deliberately continues). |
| `--server` | Server alias; required unless `BUNKER_SESSION_TARGET` is set. Mutating commands never fall back to the shared active default. |

What it does, in order:

1. **Pre-flight drift report** — reads the agent's CURRENT stored home (from
   its sshfs mount) and scans that home's systemd `--user` units, cron
   entries, shell/env files and home-level config files (`*.toml`, `*.json`,
   `*.yaml`, `*.env`, `*.conf`, `*.sh`, `.bashrc`, `.profile`, …) for
   references to the old home path. Every hit is printed with its file, line
   number and content. The scan is REPORT-ONLY: it never rewrites (an
   automatic rewrite of a user's service units is a data mutation the daemon
   has no authority over).
2. **Destroy** — the daemon's destroy gate refuses loudly (`live_processes`)
   if the agent's uid still owns live processes; see the next section.
3. **Re-spawn the SAME id** — the spawn request carries the agent id, so the
   home path, system user and SSH identity are unchanged across the renewal.
   The command verifies the daemon answered with the same id and fails
   loudly if a daemon ever mints a different one.

### The drift pre-flight is a gate, not a courtesy

A daemon that cannot serve the check at all (an older `bunkerd` without the
`RenewalDriftReport` RPC) answers `CodeUnimplemented`, and the renewal then
**aborts before the destroy** with a named error — destroying the agent
anyway would take the old home down with no report of the stale references
it holds (DF-BUNKER-70). The two bypasses above (`--skip-drift-check`,
`--force`) exist for exactly that case and are deliberate.

### If the destroy succeeds and the re-spawn then fails

The error names the state in full — the agent and its home are already gone —
and carries two recovery facts: the exact `bunker spawn <id>` command that
re-spawns the same stable id, and the pre-renewal archive reminder (recipe
step 0), which is the only copy of the home that survives such a failure.

Without `--agent-id`, renew fails before any RPC with:

```
renewal refused: no --agent-id given — renewals MUST carry the stable agent id
(`bunker renew --agent-id <id>`): spawning anonymously mints a new home path
every renewal and every long-lived service, cron entry and stored path under
the old home goes stale (DF-BUNKER-34; the recipe is docs/renewal.md)
```

## Destroy refuses while the uid still holds processes

`bunker destroy` (and therefore renew) verifies that the agent's uid owns NO
live process before `userdel -rf` runs, reading `/proc/<pid>/status`
directly. A live process — the scheduler daemon, node server or forward
script the agent's operator installed — produces a hard refusal that names
the uid and every process:

```
destroy refused: user bunker-eduos-agent (uid 1002) still owns live processes
that userdel -rf would orphan. 2 live process(es) under uid 1002: pid 1220620:
/home/bunker-eduos-agent/bin/schedulerd ...; pid 477038: python
offbyone_forward.py. These are operator processes bunker destroy does not
kill (a previous destroy that orphaned them is exactly the failure this gate
exists to prevent). The destroy path already stops the rootless-docker
session's own services (dbus/pipewire and the systemd user manager)
automatically — whatever remains was started by the agent's operator. Nothing
was deleted; kill the processes and retry: bunker ssh bunker-eduos-agent --
pkill -U 1002  (agent user bunker-eduos-agent still exists, so this reaches
the host) — or let the destroy kill them for you: bunker destroy <agent-id>
--force (SIGTERM, then SIGKILL escalation; the home is still archived first)
```

### What destroy clears by itself (DF-BUNKER-66)

Before the gate runs, the destroy path stops the rootless login session's OWN
infrastructure at the source — the systemd user manager first (it is what
respawns the services), then the session's `default.target` services:
dbus-daemon/dbus-broker, pipewire, pipewire-pulse, wireplumber, mpris-proxy
and the xdg-desktop-portal set. Anything that survives a bounded stop grace
is SIGKILLed by pid. These processes were the finding of dogfood run 20
(docs/dogfood/2026-09-25c): every rootless-docker agent carries them (the
install enables linger and pulls in dbus-user-session), no agent-side
remedy could stop them (`bunker exec` cannot — the session close reaps its
children — and a detached stop is respawned by the user manager), and they
are not the operator payload the gate exists to protect.

So the refusal means: a REAL operator process (scheduler daemon, node
server, forward script) is still alive under the uid. Kill it with the
command the refusal carries — `bunker ssh <agent> -- pkill -U <uid>`
(reachable because the agent user still exists at refusal time) — or run
`bunker destroy <agent-id> --force` and let the destroy kill it for you.
Nothing else is required.

Nothing is deleted when the refusal fires. `--force` does not silently
bypass the gate (MISCHIEF-DF-24/DF-BUNKER-63): it runs a bounded SIGTERM →
SIGKILL escalation over the named processes — with the home still archived
first — and REFUSES LOUDLY if anything survives the escalation, because the
historical alternative is the partial state userdel -rf leaves when it
fails on a busy home — user record gone, ~35 uid processes alive for 20+
hours, one of them holding port 3000 and shadowing the next agent's
daemon — while the destroy reported not_found and the fleet looked healthy.

If userdel itself fails on anything other than an already-gone user, the
destroy now reports it as a hard error (`userdel_failed`) carrying the
surviving-process evidence, instead of the historical silent not_found.

## Orphan detection (the state that was invisible)

An agent whose user record is gone while processes still run under its uid
is now surfaced on `bunker info` and `bunker list`:

```
⚠  eduos-agent: ORPHANED UID: user record bunker-eduos-agent is GONE from the
   host but 3 live process(es) under uid 1002: pid 1220620: schedulerd;
   pid 1189: node duckbrain.js ...
```

The field is non-empty ONLY for the orphan class; healthy, unknown and
not-applicable states all render nothing, so absence never fabricates a
"healthy" verdict. The uid is resolved from the agent home's on-disk
ownership when the user record is gone — the artifact userdel-without-clean-
home leaves.

## The full recipe (operator)

```bash
# 0. Archive what matters BEFORE the renewal (renew does not copy your data).
ssh <host> 'tar czf /root/eduos-pre-renewal-$(date +%s).tgz -C /home/bunker-eduos-agent .'

# 1. Stop long-lived services cleanly (renew reports them; it does not kill them).
ssh <host> 'systemctl --user stop duckbrain-local.service cube-duckbrain-sync.timer off-by-one-forward.service'

# 2. Renew with the STABLE identity.
bunker renew --agent-id eduos-agent --ttl 7d

# 3. Restore the archived data into the (same-path) home and re-enable the
#    services; the pre-flight drift report told you exactly which files
#    carried the old path — the post-renewal files now point at a path that
#    is VALID again (the id did not change).
ssh <host> 'tar xzf /root/eduos-pre-renewal-*.tgz -C /home/bunker-eduos-agent'
```

If you renew with an anonymous `spawn` (not this command), the drift report
is what protects you: run `bunker renew --agent-id <old-id>`'s pre-flight
scan — or check the agent's files by hand — before swapping any path.

## Persistent project dev box — the kept box per project (SURF-010)

A kept box is ONE agent per project with a STABLE id, kept alive across
driving-client restarts by renewal instead of anonymous re-spawns. The
agent id IS the box: `/home/bunker-<id>` (the home path), the
`bunker-<id>` system user, the SSH identity and every stored path derive
from it (see "The rule" above) — which is exactly why a box is reattached
to, not recreated.

### The lifecycle contract

- **Spawn the box once per project, with an explicit `--ttl`:**

  ```bash
  bunker spawn <project>-dev --ttl 7d --server <alias>
  ```

  An omitted `--ttl` gets the daemon default — 6h unless the daemon
  config sets `agent.default_ttl` (internal/agent/manager_spawn.go:81-84).
  The effective expiry is stamped at spawn (ExpiresAt = now + ttl,
  internal/agent/manager_spawn.go:1030) and shown in the spawn bundle's
  "Expires:" line and by `bunker info <id>` ("Expires At:").

- **Or spawn it PERSISTENT — no expiry at all:**

  ```bash
  bunker spawn <project>-dev --persist --server <alias>
  ```

  `--persist` marks the box never-expiring (SURF-020, "Persistent dev
  boxes" below): no TTL, no heartbeat cadence, no renewal — the reaper
  never destroys it, and `bunker destroy <agent-id>` is the only way it
  goes away. `--persist` and `--ttl` are mutually exclusive and the
  combination is REFUSED (CLI and daemon), never silently collapsed.

- **Renew before the expiry lapses — heartbeat cadence:**

  ```bash
  bunker heartbeat <project>-dev
  ```

  There is no duration flag: a heartbeat extends the expiry to
  now + daemon default TTL and NEVER shortens a longer one
  (internal/agent/manager.go:293-308). Cadence rule: heartbeat more often
  than the box's current expiry — a 6h box wants at least a daily cron, a
  7d box at least a weekly one. Watch the clock with `bunker list`
  (live agents) and `bunker info <id>` (the exact expiry).

- **Identity-preserving rebuild:** `bunker renew --agent-id <project>-dev
  [--ttl 7d]` is the destroy + re-spawn on the same id documented above —
  run it while the box is alive when you want a fresh home under the same
  identity; archive first (recipe step 0).

### What a missed renewal does: the box expires and is destroyed

A box whose expiry lapses is destroyed by the daemon's TTL reaper on its
next tick — the reaper scans every minute and logs
"TTL expired, destroying agent" before it tears the box down
(internal/agent/manager.go:372, :439). The expiry destroy is the SAME
destroy path as `bunker destroy`: the home is archived first (runtime
state subdirs excluded, DF-BUNKER-81), then `userdel -rf` removes it.
So a missed renewal loses the LIVE box — its processes stop and the home
is deleted — and leaves only the pre-destroy archive on the host. There
is no grace period after the expiry timestamp.

Two clocks to know about:

- A **stopped** box still expires: `bunker stop` pauses the processes,
  not the TTL (specs/api.md: "A stopped agent is still subject to TTL
  expiry like a running one"). A pause longer than the remaining TTL is
  a destroy.
- `bunker restart` **resets** the expiry to now + default TTL — it can
  SHORTEN a 7d box to 6h (specs/api.md:222, 258-261). Heartbeat, not
  restart, is the extend operation.

### Reattach after the driving client restarts

The agent does not depend on the client that spawned it: it lives on the
daemon host until its expiry, and its identity (id, home, user, SSH
identity) plus the client-side key (`~/.bunker/keys/<agent-id>`, a
deterministic path) are stable. From a NEW client process — a restarted
Hermes session, a new shell, another machine with the same config:

```bash
bunker list --status all        # 1. find the box (the agent id is stable)
bunker info <agent-id>          # 2. check "Expires At" before it lapses
bunker ssh <agent-id>           # 3. interactive reattach
bunker exec <agent-id> -- <cmd> #    or run one command
bunker mount <agent-id> [mnt]   #    or mount the home over SSHFS
```

What survives a client restart: everything under `/home/bunker-<id>` —
repos, installed toolchains, running services — for as long as the box
has not expired, plus the client-side key and the server entry in the
bunker config. The spawn-time connection bundle does NOT need to be
kept: the key path is deterministic and `bunker info` re-derives the
rest. What a client restart never does: extend the TTL — only heartbeat
or renew does that, so the cadence above stays the operator's job.

### Persistent dev boxes: the `--persist` marking (SURF-020)

`bunker spawn <project>-dev --persist` marks the box PERSISTENT: it never
expires and the TTL reaper never destroys it — no heartbeat, no renewal
cadence, no long-TTL arithmetic. The marking is the answer to SURF-010's
AC3 ("boxes do not expire at 6h when marked persistent").

- **Mutually exclusive with `--ttl`.** A persist-marked box never expires,
  so a supplied TTL would be silently meaningless: the CLI refuses the
  combination before any RPC (`--persist and --ttl conflict ...`) and the
  daemon re-refuses it at the spawn validate stage, so a raw RPC cannot
  sneak the pair through either.
- **The reaper skips it, always.** The expiry sweep logs
  "ttl expired but agent is persist-marked (no-expiry marking); skipping
  destroy" each tick it would otherwise have reaped the box
  (internal/agent/manager.go, reapExpiredAgents). The record still carries
  an `expires_at` (the daemon default TTL is stamped at spawn), but for a
  persist-marked box that timestamp is informational only — nothing acts
  on it.
- **It survives daemon restarts.** The marking rides the durable registry
  record: it is written on the spawn event, preserved by compaction, and
  restored on replay, so a restarted daemon replays the box as persistent
  instead of reaping it.
- **See it:** `bunker list` renders a `Persistent` column (`yes` for a
  persist-marked box, `-` otherwise — never a fabricated mark), and the
  field is `persistent` on the `AgentSummary` wire type.
- **Remove the box explicitly.** The only way a persist-marked box goes
  away is `bunker destroy <agent-id>` (the same destroy gate and archive
  behavior as any other box).

`--ttl 0` remains rejected (internal/agent/ttl.go): a persist-marked box
is the supported no-expiry path, and a zero TTL string is still a format
error. The only other zero-expiry records in the daemon are ADOPTED
agents: the reconcile orphan-recovery path pins ExpiresAt to zero and the
TTL reaper skips those records (internal/agent/reconcile.go,
internal/agent/manager.go). That is a daemon-side recovery path, not an
operator-facing switch.
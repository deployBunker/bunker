# Surface socket lifecycle — agent-local unix socket over systemd --user socket activation

Status: implemented (repo-side; live battery VERIFY-PASS is the remaining gate)
Board: SURF-002
Related: `docs/prd/SPEC-toolsd-agent-surfaces.md` (the design authority),
`docs/prd/RECIPE-toolsd-socket-service.md` (the proven recipe),
`docs/prd/evidence-surfaces-mechanism.md` (the live evidence).

This page states the transport + lifecycle contract for the agent tool surface
(the toolsd socket) and the one design decision that makes it safe: **the
lifecycle is `systemd --user` socket activation, never an SSH login hook.**

## The shape

```
client ──SSH──▶ agent host ──▶ /run/user/<uid>/toolsd.sock ──▶ systemd --user ──▶ toolsd mcp
                                                          (spawns AS THE AGENT on connect)
```

Nothing listens on TCP. Nothing runs as root. Each **connection** gets its own
short-lived `toolsd mcp` process (`Accept=yes`), started by the agent's own
systemd user manager on first connect and gone when the connection closes.

## The agent-local unix socket (0700 confinement)

- The socket lives at `/run/user/<uid>/toolsd.sock` — the agent's **own**
  per-user runtime dir, which systemd-logind creates per user.
- The runtime dir is **mode 0700**. The verify step (`bunker surface install`
  and its RESULT line) measures it on the agent and **hard-fails** (exit 7,
  state `runtime-dir-not-0700`) when the dir is missing or more permissive.
  Agent-local confinement is measured, not assumed.
- The socket itself is **owner-only 0600** (`SocketMode=0600`) — strictly
  tighter than the 0700 requirement. The live evidence
  (`e2e-surface-connect-VERIFY.md`) records the agent user as the owner.
- The unit text uses the per-user specifiers `%t` (runtime dir) and `%h`
  (home), so the SAME unit text is correct for every agent: the identity that
  owns `%t`/`%h` is the agent's, because the units are written **through the
  agent's own exec context**. No absolute identity path is ever embedded.

## Why systemd socket activation — and NOT an SSH login hook

A login-triggered daemon (an sshd `ForceCommand`, a login-shell wrapper, a
forced command in `authorized_keys`) is the wrong mechanism **because
`bunker exec` works by running commands over SSH**. If a login hook
intercepts the session, every non-interactive command — every `bunker exec`,
every scp-based `cp`/`deploy`, every scripted probe — becomes the daemon
launcher or is broken outright. That would break the most-used paths in the
product.

`systemd --user` socket activation needs none of that:

- The socket unit sits in the agent's `~/.config/systemd/user` and is enabled
  on `sockets.target`; the agent's user manager (which every spawn enables
  linger for) starts listening on its own, with **zero SSH involvement**.
- Non-interactive SSH is untouched: `bunker exec`, `cp` and `deploy` behave
  exactly as before the surface exists. The surface scripts are plain,
  non-interactive POSIX shell programs run through the audited exec path
  (`execOnAgentScript`) — no login shell, no TTY, no sshd configuration
  change, no `authorized_keys` mutation, no shell rewrite.
- "The daemon is down" costs nothing: nothing is long-running. With
  connection-activation there is no daemon to babysit, and a killed
  per-connection process simply means the next connect re-activates.

The units are therefore pinned to carry no hook material at all:
`TestSurfaceUnitsCarryNoLoginHook` and `TestSurfaceScriptsNeedNoLoginSession`
(internal/cli) assert the unit files, the installer constants and every
shipped surface script contain no sshd-config, authorized-keys, login-shell
or forced-command directive.

## The unit files (single source of truth)

The canonical agent-user units live **in the repo**:

| File | Role |
|------|------|
| `systemd/user/toolsd.socket` | socket unit: `ListenStream=%t/toolsd.sock`, `SocketMode=0600`, `Accept=yes`, `WantedBy=sockets.target` |
| `systemd/user/toolsd@.service` | per-connection service template: `ExecStart=%h/bin/toolsd mcp`, `StandardInput/Output=socket` |

`bunker surface install` materializes these two files into the agent's
`$HOME/.config/systemd/user` (idempotent, atomic write), then `systemctl
--user daemon-reload`, `enable` and `start`. The in-tree files and the
installer constants are pinned byte-identical by
`TestSurfaceRepoUnitsMatchInstaller` — an edit on either side that is not
mirrored on the other fails the build before anything reaches a live agent.

## Verifying without the battery

On the agent (the battery covers this on bunker-mvp; these are the same
checks):

```
systemctl --user is-active toolsd.socket      # active
stat -c '%a' /run/user/<uid>                  # 700
stat -c '%U %a' /run/user/<uid>/toolsd.sock   # the AGENT, 600
pgrep -c toolsd                               # 0 BEFORE connect -> connection-activated
```

And the exec/cp/deploy regression arm: `bunker exec`, `bunker cp` and
`bunker deploy` must behave identically with the surface installed or not —
they never touch the socket path and no login hook exists to intercept them.

## Honest limits (unchanged from the spec)

- **Transport, not a boundary.** The service runs as the agent user, so
  anything running as that user — including the untrusted repo code the agent
  executes — can call every verb on the socket. Never document this as
  isolation; the hard boundary is uid + cgroup + namespace.
- **Audit continuity** is SURF-004's gate: mutating verbs over the socket
  must appear in the daemon's hash-chained trail (`internal/audit.RecordSocketVerb`)
  or be refused; the transport itself stays additive.
- **Live battery.** `e2e-full-battery.sh` on bunker-mvp ending `VERIFY-PASS`
  certifies the mechanism on a real host; repo-side, this page and the tests
  above pin everything the battery then proves.

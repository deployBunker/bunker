# bunker dogfood — tick `bunker-dogfood-2026-11-30-22-44-36` delivery 4

Measured tree: `4c41480e4aed6dc1af6176e65ff3b1fd3be7e269` (`origin/main` at start).
CLI: `bunker 0.4.0`, go1.26.11, sha256 `44a58a9e09dd366c05600b37bbf1f23c1c27cdb0d54c658fc8714bf85bc642df`.
Host: `bunker-drs-01`, `bunkerd` PID 12670 (active since 2026-11-16 23:14:26 EST).
Workdir: `/home/kara/deployBunker/bunker`. No product source changed.

## Why this surface

Delivery 3 left one clause explicitly unverified: "The expiry-archive clause remains
host-side unverified." This fire used that clause end to end: two 1-minute TTL agents
(cold and warm) plus a third 5-minute agent, with seeded marker payloads so archive
membership is proven by extraction rather than by trusting a log line.

## Result: expiry-archive works; first reaper tick is refused on the agent's own [systemd]

Both TTL arms archived the home before delete and left the expected tarball:

| arm | spawn | expiry | terminal (`info` = not_found) | archive | archive bytes |
|---|---|---|---|---|---|
| `df-d4-arc1` cold | 12.879 s | 19:25:39 | 19:26:38 (59 s after expiry) | `bunker-df-d4-arc1-20261201T002626Z.tar.gz` | 100,493,861 |
| `df-d4-arc2` warm | 11.218 s | 19:28:05 | 19:29:39 (94 s after expiry) | `bunker-df-d4-arc2-20261201T002926Z.tar.gz` | 100,493,649 |
| `df-d4-census` 5 m | 10.80 s | 19:43:25 | destroyed 19:44:37 (72 s after expiry) | `bunker-df-d4-census-20261201T004426Z.tar.gz` | 98,395,762 |

- Marker extraction proved content: `df-d4-arc1` → `DF-D4-COLD-marker-019a`,
  `df-d4-arc2` → `DF-D4-WARM-marker-019b`.
- Archive members: 39 entries; `.ssh/authorized_keys`, `.docker/config.json`,
  `.bunker/owner`, `.bunker/ports`, `rootless-install.sh`, `bin/docker*`,
  `.config/systemd/user/docker.service` are present. No Docker runtime member
  (`overlay2`, `docker/containers`, `docker/volumes`) was found, consistent with
  DF-BUNKER-81.
- Retention: `/var/backups/bunker` held exactly 20 tarballs before and after; each
  destroy logged `archive prune removed old archives … "removed":1`.
- Permissions: `/var/backups/bunker` is `0700 root:root`; the tarballs are `0644`
  `root:root`. Because the directory is 0700 this is not a disclosure and no row
  was filed for it.
- Client keys survive reaper-side destroy (`~/.config/bunker/keys/df-d4-arc{1,2}`,
  `df-d4-census`, 411 B, mode 600). The daemon cannot reach the client key store;
  recorded as expected residue, no row.

The warm and 5-minute arms each hit one `live_processes` refusal on the first TTL
tick, naming the agent's own `[systemd]` process; the next tick one minute later
succeeded without operator action. This is the same class as pending
`DF-BUNKER-134` (renew path), now reproduced on the automatic TTL path. The
refusal text says the destroy path "already stops … the systemd user manager
automatically", so the gate is naming a process class it claims to handle.

Evidence attached to pending `DF-BUNKER-116` as audit event
`1795277313244535928` (status untouched): terminal state took 59–94 s and one
ERROR-level `TTL reaper failed to destroy agent` on two of three arms, which
does not satisfy that row's "within one reaper interval" acceptance.

## New finding filed: `DF-BUNKER-135` (P2)

`bunker info` can never render live tools on 0.4.0. Three agents all printed:

```
Live Tools:       unknown (no completed in-agent command -v census; run 'bunker agent-tools <id>')
```

The journal carried **112** `live tools census failed` WARNs, every one
`error: "tools census: exit status 2"`. On the same agent `bunker agent-tools`
returned rc=0 and reported `git present`, so the agent was reachable.

Root cause is in `internal/agent/tools_observation.go:30-41`: the `sh -c` payload
is over-escaped (backslash-quote, double-backslash-t in the Go literal). Running
the exact argv locally under `sh`, `bash` and `dash` produced the same mangled
stdout `""toolsd"tabsentn""""rg"tabsentn""""go"tabsentn"` — no tabs, no `present`
token — while the correctly quoted equivalent printed `toolsd<TAB>present`.
`exec.CommandContext(...).Output()` discards stderr, so the daemon log cannot say
why ssh exited 2.

## Evidence files

- `expiry-archive-arm.sh` — the TTL arm driver (spawn, seed, poll, stat, extract).
- `arm-cold.txt`, `arm-warm.txt`, `spawn-*.{raw,txt,err,time}`, `seed-*`,
  `info-*`, `list-*`, `RESULT.txt` — per-arm timeline.
- `archive-stat-*`, `archive-path-*`, `archive-sha-*`, `archive-members-*`,
  `archive-marker-*-correct.txt` — archive proof and extraction.
- `bunkerd-journal.txt`, `bunkerd-journal-filtered.txt` — host journal window
  including the refusal and retry lines.
- `journal-census.txt` — `df-d4-census` lifecycle: TTL expiry, refusal,
  retry, archive, userdel, unregister.
- `info-fresh-census.txt`, `agent-tools-fresh-census.txt` — the two surfaces that
  disagree on the same agent.
- `local-census-repro.txt`, `local-census-repro.sh` — exact-argv reproduction of
  the mangled census on this host.
- `spawn-census-redacted.txt` — spawn bundle for the third agent, API key
  redacted. The other raw spawn bundles are also redacted in this tree.
- `product-delta-paths.txt`, `install-delta-paths.txt` — record-only deltas that
  justify not re-running the install battery.
- `census-probe-not-run.sh` — intended remote-side census probe; **NOT RUN**.
  The API surface blocked the command before execution (silence is not consent),
  so it remains a plan, not evidence. It is kept so a later fire can run it.

## Install leg

Covered, not re-launched. `git diff --name-only b9b73189..origin/main` contains 69
paths, all record/documentation/skill paths with no product source; the same is
true of `c29ac13a..origin/main` (21 paths). Delivery 2's battery at `b9b73189`
therefore still grades this product tree.

## Performance

Spawn 12.879 s / 11.218 s / 10.80 s warm against a long-lived daemon; already
owned by `PERF-022`. TTL expiry-to-terminal 59 s / 94 s / 72 s is a correctness
gate/backoff effect, not a throughput number a user feels as slowness. No PERF
row; filing one would devalue the real ones.

## Unverified

- The exact remote reason ssh exits 2: the remote probe was not executed (blocked
  before run). The local scope proves the payload is mangled; the exit code itself
  is observed only in the daemon journal.
- Whether the `[systemd]` refusal is deterministic on every rootless agent: 3/3
  observed here, single host, one daemon build.
- The host's configured `destroy_archive_keep` value: `/etc/bunkerd/config.yaml`
  was not readable through the tested path; retention was measured (20 files,
  one prune per destroy), not read from config.

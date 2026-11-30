# Dogfood 2026-11-30 (run 36) — the operator-introspection surface: `paths`, `registry list`, `audit status`/`verify`

Tick: `bunker-dogfood-2026-11-30-22-44-36` (delivery 1). Tested tree: product HEAD
`3876678` (unchanged since run 35; the only commits after it are board/docs/log
records), CLI built from `20ef33c3` with the Makefile ldflags —
`bunker 0.4.0 / 20ef33c3 / go1.26.11`, sha256
`68cb892a…42553f3` (`.coding-hermes/evidence/dogfood-2026-11-30-2244/binary.sha256`).

**Verdict: 🟡 PROMISING-BUT-ROUGH.** The introspection verbs exist and are fast
(17 ms registry replay over 1038 records; 37 ms audit chain scan over 14,756
records), but every one of them misleads its operator on a live host: one
reports dead agents as live, one renders the paths you asked for as blank
lines, and one says the fleet was tampered with.

## Promise (null hypothesis)

> An operator who inherits a bunker host can, without reading source or SSHing
> around blindly, learn *where* the daemon's secrets/state live (`bunker paths`),
> *what* the daemon thinks exists (`bunker registry list`), and *whether the
> forensic trail is intact* (`bunker audit status` / `audit verify`).

`bunker paths` states it prints "every resolved secret/state path";
`bunker registry list` states it prints "one current-state record per live
agent"; `bunker audit` states the trail is "hash-chained… ANCHORED… so removing
trailing records is detectable".

## What was used

Hosts: `bunker-las-03` (daemon 0.2.1, 87% disk, 5 registered agents, the tick's
install-battery host) and `bunker-drs-01` (daemon 0.4.0, current release).
The HEAD CLI was copied to both (`/tmp/dfb-2244/`) and run as root — the
documented posture for the local-file verbs (`reap`/`homes`/`linger`/`audit`
all say "run on the host that owns them, as root").

Commands actually run: `--version`, `paths`, `registry list`,
`audit status`, `audit verify`, plus `list --server`, `status --all`, and raw
host truth (`id`, `/home`, `pgrep -u`, `systemctl show bunkerd`,
`/var/lib/bunkerd/agents.jsonl`, `/var/log/bunkerd/audit.*`).

## What held

- `bunker paths` is correct **when it can read the daemon config**: as root on
  las-03 it prints 10 rows including `/var/log/bunkerd/audit.log`,
  `/var/lib/bunkerd/agents.jsonl`, `/var/lib/bunkerd/secrets`, with honest
  `0600 (intended, missing)` markers on files that do not exist yet.
- `registry list` on a healthy registry: `bunker-drs-01` (0.4.0) folds 31
  records into `0 live agent(s)`, matching the daemon's `list` exactly. Spawn /
  destroy pairs are written and replayed correctly.
- `audit status` is unusually candid: it separates keyed vs unkeyed anchors,
  reports `off-host anchor: no off-host anchor configured` instead of implying
  protection, and states that verify history is not recorded.
- Speed is a non-issue: 17 ms / 37 ms for the two scans. No perf row filed —
  nobody can feel that, and filing it would dilute the real findings.

## What broke

### 1. `registry list` calls dead agents live (DF-BUNKER-128, P2)

On las-03 the verb printed `5 live agent(s)`. Exactly one had a process
(`78d5f130`, 14 procs). The other four had no processes at all, three had no
home, one had no user; the daemon's own `list --server bunker-las-03` printed
`Total: 1 agents`. Each ghost is a single spawn record (`status=running`) with
**no destroy record**, so the replay fold keeps it running forever — and the
same output line already prints its long-past `expires=` value.

```
5 live agent(s)                     # bunker registry list
955b460a … expires=2026-11-17T22:04:21Z
cc3ec5a8 … expires=2026-11-26T10:49:39Z
Total: 1 agents (server: bunker-las-03)   # bunker list
```

Attribution: `internal/cli/registry.go:164-170` — `len(store.Live())` labelled
"live agent(s)", no expiry comparison. The reader-side fix needs no daemon
change (the daemon-side TTL-terminal-record gap is a separate, version-scoped
question: the 0.2.1 daemon on las-03 never wrote a destroy for TTL expiry, while
a manual `destroy` on the same host did — verified: `78d5f130` destroy record
appears at `22:57:56Z`).

### 2. `paths` is blank exactly where it matters (DF-BUNKER-130, P3)

Same binary, non-root controller (where users actually run the CLI):
4 populated rows + **6 rows of exactly 162 spaces**. The blank rows are the
audit-log, registry, secrets and token rows — the ones the command exists to
name. As root the same rows render. `COLUMNS=250` changes nothing, so this is
not width truncation. A user asking "where is the audit log?" gets whitespace
and no hint that `/etc/bunkerd/config.yaml` is root-only or that
`--daemon-config` exists.

### 3. The fleet's audit chains verify as "tampered" (evidence → GAP-182)

Both hosts fail their own integrity check:

| host | daemon | broken at | record ts | anchor |
|---|---|---|---|---|
| bunker-drs-01 | 0.4.0 | **live** `audit.log` record 9 | 2026-11-17T04:14:48Z | MAC validates to chain head |
| bunker-las-03 | 0.2.1 | `audit.log.1` record 5 | 2026-08-27T06:12:14Z | MAC validates to chain head |

Both break the same way: a record carrying `prev_hash:""` **mid-file**, with the
next record chaining from it. On drs-01 that record is 22 s after the daemon's
`ActiveEnterTimestamp` (2026-11-17 04:14:26Z) — the pre-fix restart fork
(DF-BUNKER-29). The anchor MAC matching the head rules out trailing truncation,
so this is a forked segment, not a deletion. `audit verify` exits 1 and prints
`tamper detected`; `audit status` prints `health: broken`.

Writer-side is fixed at HEAD — `TestRestartReseedsChainHead`,
`TestRestartAfterRotationReseedsChainHead`, `TestReseedSkipsDamagedTail`,
`TestRecordSocketVerbChainsAcrossRestart` all pass in `./internal/audit`. The
residual, and the reason this is filed against **GAP-182** rather than a new
row, is that (a) a legitimate pre-fix segment start is indistinguishable from a
corrupted link, and (b) there is no remediation/annotation path: every
long-lived host reports "tampered" forever. GAP-182 scoped itself to an
"audit.log.3 Oct-17 segment"; the measurement corrects the population — the
live file itself is affected.

### 4. Fresh-install suite is red from capability tests that should skip (DF-BUNKER-129, P2)

The install battery on a fresh agent reports `ci-pass`/`ci-act` FAIL with seven
named tests in `internal/agent`: `TestCgroup_MemoryLimitKillsStressProcess`,
`TestConcurrency_SpawnFiveAgents`, `TestSpawn_DefaultResponseHasNoPrivateKey`,
`TestSpawn_OptInFlagStillReturnsPrivateKey`,
`TestRemoveAgentAppArmorProfile_UnloadsAndRemoves`,
`TestRemoveAgentAppArmorProfile_UnloadFailureStillRemovesFile`,
`TestOrphanUIDCheck_HomeOwnershipUIDSource`. On the dev host the same package is
green in 0.042 s — but `-v` shows `SKIP`, not `PASS`. A fresh install therefore
turns skipped capability gaps into red tests.

## How to do it right (recipes proven this run)

```bash
# build the CLI from the tested tree, with version stamps
go build -ldflags "-X github.com/deployBunker/bunker/internal/version.Version=0.4.0 \
  -X github.com/deployBunker/bunker/internal/version.Commit=$(git rev-parse --short HEAD)" \
  -o ./bunker ./cmd/bunker

# local-file verbs are HOST-local and root-only: copy the binary, run on the host
scp ./bunker <host>:/tmp/bunker && ssh <host> '/tmp/bunker paths'
ssh <host> '/tmp/bunker registry list'      # header line names the file it read

# cross-surface truth: registry (durable) vs list (daemon) vs ps
ssh <host> 'for a in <ids>; do id -u bunker-$a; pgrep -c -u bunker-$a; done'

# audit chain: status first (it prints the anchor state), then verify for rc
ssh <host> '/tmp/bunker audit status; /tmp/bunker audit verify; echo rc=$?'
```

Traps met on the way: (1) piping to `head` hands you *its* exit code — capture
`rc=$?` before any pipe, or `verify` looks like rc=0 while it failed; (2) the
`jq` binary is not installed on the bunker hosts, so parse on the controller;
(3) `bunker paths` and a non-root shell silently produce blank cells rather than
errors — check line lengths, not just presence.

## Install leg (never a silent pass)

`bunker-qa.sh` on `bunker-las-03`, agent `78d5f130` (created 22:20:08Z, TTL 3h),
source HEAD `20ef33c3`. Final ledger: 29 rows — 16 OK, 4 FAIL, 2 UNVERIFIED,
1 WARN, 2 SKIPPED, 2 N/A, 2 INFO.
`fresh-install` **OK** (`go build ./...` on the fresh agent) and `upgrade` **OK**
(v0.2.0 tree → HEAD reinstall clean). The reds are `lint` (aborted:
"parallel golangci-lint is running" — corroborates pending QA-BUNKER-127),
`tests`/`ci-pass` (the seven capability tests above), and `chaos-corruption`
(its target was the repository fixture `qa-ev-2026-10-07-b11/evidence.jsonl`,
i.e. the battery's own evidence file, not daemon state — classified as harness
evidence, not a product verdict). Teardown done and verified this tick: agent
destroyed rc=0, `list` shows no agents, host has no user/home/key/process/linger
entry, destroy record at `22:57:56Z`.

## Rows and records

- `DF-BUNKER-128` P2 — registry lists expired ghosts as live.
- `DF-BUNKER-129` P2 — clean-machine capability tests FAIL instead of SKIP.
- `DF-BUNKER-130` P3 — `paths` blank rows hide audit/registry paths.
- `GAP-182` audit event — chain-segment break measured on two hosts, population
  corrected from a rotated backup to the **live** log.
- `QA-BUNKER-127` audit event — lint-cell abort corroborated with the exact
  message and the full ledger tally.

No source, board status, visibility or permission was changed by this run.

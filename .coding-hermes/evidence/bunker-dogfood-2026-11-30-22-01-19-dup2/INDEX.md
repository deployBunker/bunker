# Evidence — dogfood delivery 2, tick `bunker-dogfood-2026-11-30-22-01-19` (2026-11-30)

This bundle is the raw-trail companion to the log entry
`.coding-hermes/dogfood-log.md` ("2026-11-30 delivery 2 of label
bunker-dogfood-2026-11-30-22-01-19"). It records ONE documented surface none of
this tick's earlier deliveries touched: the **persistent environment surface**
(`bunker env set|get|list|unset` + the env sourcing inside `exec`, `exec
--script`, `run`).

## Setup

- Host: `bunker-drs-01` (bunkerd 0.4.0, ONLINE, `/tmp` HOST-SHARED — the
  already-open `DF-BUNKER-117`), reached through the tailnet address redacted
  here as `<host>`.
- CLI: built from the launch tree `3876678` (arms 1–2), then re-built from the
  *current tip* `1d742f0c` (`scripts/tip-1d742f0c-binary.sha256`) for arms 3–4
  after a sibling lane landed `c8fe7a0d` mid-tick. `internal/cli/env.go` is
  byte-identical between the two trees (`git diff --stat 3876678..HEAD --
  internal/cli/env.go` empty), so the surface under test did not change.
- Every agent in this bundle was spawned by this lane with `--preset open`
  and destroyed by this lane at the end of its arm (`list --server
  bunker-drs-01` → `No agents found`). No foreign agent was touched.

## Arms

| file | what it proves |
|---|---|
| `arms/arm1-env-persistence.log` | positive control: `env set` → `exec` / `exec --script` / sync `run` all see the value; it survives `restart` and `stop`+`start`; verbs cost 0.32–0.91 s; spawn 10.51 s, destroy 12.59 s |
| `arms/arm2-isolation-and-tmpfs.log` | isolation holds: `/run/bunker` is `0711 root:root`, the per-agent dir is `0700 <agent>:root`, and a *second* agent gets `Permission denied` reading the first one's env file (`readable_rc=1`). Same log measures the store: `stat -f -c %T /run` → `tmpfs`, `df -T /run` → `tmpfs 3271920 748 3271172 1% /run` |
| `arms/arm3-tip-confirm.log` | the same set/get/exec flow re-run on a binary built from tip `1d742f0c`; `stat` of the env file shows `664 <agent>:<agent>` inside the `0700` dir |
| `arms/arm4-volatile-store-clear.log` | the store is the ONLY copy: after `rm -f /run/bunker/<id>/env` (exactly what a tmpfs clear leaves behind) `exec` sees `<UNSET>`, `env list` exits 1 printing only `bunker: exit code 1`, `env get` exits **0** while printing the raw `awk: cannot open "/run/bunker/<id>/env"` error, and `info` still reports the agent `running` |

`scripts/probe-arm*.sh` are the exact scripts that ran (byte-for-byte except
this bundle's redactions).

## Redactions applied to every committed copy

- `API Key: …` in spawn bundles → `<REDACTED-agent-api-key>`
- the scratch secret value used in arm 2 → `<REDACTED-scratch-secret>`
- the tailnet address → `<host>`; the local controller path → `~`
- agent home paths → `/home/<agent-home>`

Raw captures (per-command stdout/stderr files) stay in the lane scratch tree and
are deliberately not committed; each log quotes the rc, wall time and the lines
that carry the claim.

## Not covered here

- The install leg. It was run by delivery 1 of this same tick (`bunker-qa.sh`,
  agent `78d5f130`, source `20ef33c3`); this delivery cites that evidence rather
  than spending a second battery — with the qualification recorded in the log
  entry that a 19-line help-text commit (`c8fe7a0d`, `internal/cli/spawn.go`)
  landed afterwards, so coverage is *materially* intact, not byte-identical.
- Any reboot test. No host was rebooted; the tmpfs fact is measured, the
  reboot consequence is stated as the mechanism it is.

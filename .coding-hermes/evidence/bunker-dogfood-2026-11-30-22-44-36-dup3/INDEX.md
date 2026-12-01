# Evidence — dogfood delivery 3, tick `bunker-dogfood-2026-11-30-22-44-36` (2026-11-30/12-01 UTC)

Records-only duplicate-delivery receipt for the ONE clause delivery 2 of this
tick explicitly left unverified: a completed `bunker renew` on a box that was
**never restarted**. Product tree byte-identical to delivery 2's tested tree,
so no other product surface was re-walked and no install battery was re-run.

## Provenance

- Tick label: `bunker-dogfood-2026-11-30-22-44-36`.
- `agent.log` turn_context lines for the label: 3
  (`2026-11-30 17:44:44`, `18:17:12`, `19:00:55` EST); this fire is delivery 3.
- Start parity: HEAD `c29ac13a` == `origin/main` (`rev-list --left-right --count`
  = `0 0`); `git status --porcelain` empty.
- Product delta from delivery 2's record commit `c29ac13a` to `origin/main`:
  empty at launch.

## Install leg — covered, not relaunched

Delivery 2 of this same tick ran the full ephemeral battery on dedi-2 at
source `b9b73189` (agent `0fcbbbbb`, 28 ledger rows, durable copy
`~/.hermes/qa/evidence/bunker/qa-20261130T235022Z`, ledger copied to
`../bunker-dogfood-2026-11-30-22-44-36-dup2/arms/battery-evidence.jsonl`).
`git diff --name-only b9b73189..c29ac13` contains only `.coding-hermes/`
record paths and `docs/dogfood/diagnostics.md` + `skills/bunker-usage/SKILL.md`
— no product source. No battery is due and none was launched.

## Arms run this fire

CLI built from the exact tested tree, not the stale host binary:

- `arms/version.txt` — `bunker 0.4.0`, commit `c29ac13`, go1.26.11,
  built 2026-11-30T23:57:46Z.
- `arms/binary.sha256` — scratch binary sha256
  `8e53460ebc850567e8f0e60fbde9916a1ba90ee3627efdd50101a5e18054d6a7`.
- `arms/spawn-bundle-redacted.txt` — fresh agent `df-d3-renew` on
  `bunker-drs-01` (daemon 0.4.0), `--preset open --ttl 1d`; API key redacted.
  Spawn 12.68 s rc=0; expiry exactly +24 h (`info.out`).
- `arms/renew-report.out` — `renew --no-destroy`: rc=0 in 0.52 s, prints two
  rootless-docker-unit "stale-path hit(s)" (`Environment=PATH`, `ExecStart`)
  and exits without changing the agent.
- `arms/renew-full.out` / `.err` — completed renewal attempted on the SAME
  never-restarted box (spawned 19:05:53, renewal attempted ~19:06:35):
  drift report printed, then rc=1 in 0.96 s:
  `destroy refused (live_processes): user bunker-df-d3-renew (uid 1000) still
  owns live processes ... 1 live process(es) under uid 1000: pid ...: [systemd]`.
  Nothing was destroyed by the refused renewal.
- `arms/destroy.out` / `.time` — `destroy df-d3-renew --force`: rc=0 in
  12.27 s, home 248.0 MB archived before delete, local key removed.
- `arms/list-final.txt` — `No agents found.`
- `arms/info-after-destroy.txt` — `not_found: agent "df-d3-renew" not found`.

## What this establishes

1. The prior delivery's single-variable control pair is now closed on the
   never-restarted population too: renewal refuses on `[systemd]` **before any
   restart**, so the failure is not caused by `bunker restart`.
2. `renew --no-destroy` still works and is safe.
3. `destroy --force` on the same fresh state succeeds, so the operator can
   clean up; a completed in-place renewal has still never been observed on
   0.4.0.
4. Adjacent symptom, sub-evidence for `DF-BUNKER-134` (not a new row): the
   drift report labels the agent's own rootless-docker unit paths as
   "stale-path hit(s)" although a same-id renewal keeps that path valid.

No new board row: the finding is the acceptance-criterion-4 population of
pending `DF-BUNKER-134` (`never-restarted-box renew`), and a new sibling would
duplicate its owner. An audit event is attached to that row instead.

## Non-findings / values not filed

No PERF row: spawn 12.68 s, info 0.42 s, report-only renew 0.52 s, refused
renew 0.96 s, force destroy 12.27 s. The only felt cost is spawn, already
owned by `PERF-022`; the rest is under the threshold where a user notices.

The spawn bundle again printed the agent API key (`QA-BUNKER-112`); the
committed copy is redacted and the raw output stayed in the scratch tree.

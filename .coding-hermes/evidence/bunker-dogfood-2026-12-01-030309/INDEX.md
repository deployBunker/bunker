# Operator/RBAC dogfood — 2026-12-01 (tick bunker-dogfood-2026-12-01-03-03-09)

Source tree: `40c7eaa72bf98eb429bbeb63baf6e885850f1ae7` (== origin/main at start;
0/0 left-right; `git diff --name-only b9b73189..40c7eaa` has no product source,
so the install battery that delivery 2 of tick bunker-dogfood-2026-11-30-22-44-36
ran at source `b9b73189` still covers this tree and was NOT re-launched).

CLI under test: `.hermes/cache/scratch/bunker-dogfood-2026-12-01-030309/src/bunker`
(`bunker 0.4.0 / commit 40c7eaa / go1.26.11`), built directly from the target
tree without `make build`. The walk uses a scratch `BUNKER_HOME`; no repo config,
no key, no visibility or permission was touched.

## What is in here

| file | arm |
|---|---|
| `arms/01-operator-create.out|err` | `bunker operator create df-op-1201 --role operator --ttl-seconds 7200 --server bunker-drs-01` (token masked before staging; real token lived only in the scratch env file, now gone) |
| `arms/02-operator-connect-refusal.out|err` | `bunker connect https://100.79.98.66:10001 --tls self-signed --name drs-op --token <operator token>` → rc=1 `permission_denied` (ServerInfo) |
| `arms/03-master-operator-list.out` | `bunker operator list --server bunker-drs-01` under the master token: the identity exists, role=operator |
| `arms/04-operator-list.out` | same list verb now with the operator alias → `Total: 1 agents` (no stage-names: the spawn progress path is denied, see arm 9) |
| `arms/05-operator-status-serverinfo-denied.out|err` | `bunker status --server drs-op` on the operator alias → rc=0 with `Status: OFFLINE / Error: server info: permission_denied` |
| `arms/06-operator-audit-denied.out|err` | `bunker audit list --server drs-op` → rc=1 `permission_denied` (QueryAudit) |
| `arms/07-operator-operatorcreate-denied.out|err` | `bunker operator create df-op-neg --role agent:self --server drs-op` → rc=1 permission_denied (OperatorCreate) |
| `arms/08-operator-operatorlist-denied.out|err` | `bunker operator list --server drs-op` → rc=1 permission_denied (OperatorList) |
| `arms/09-operator-spawn.out|err` | `bunker spawn df-op-1201a --server drs-op --ttl 1h --preset open` → rc=0 in 9 s. NOTE: no stage names — exactly one `GetSpawnProgress permission_denied` sits in the audit chain before the spawn success (see 17/22). |
| `arms/10-operator-exec.out` | `bunker exec df-op-1201a --server drs-op -- uname -srm` |
| `arms/11-operator-info.out` | `bunker info` |
| `arms/12-operator-metrics.out` | `bunker metrics` (real cgroup numbers) |
| `arms/13-operator-heartbeat.out` | `bunker heartbeat` (extends TTL, never shortens) |
| `arms/14-operator-destroy.out` | `bunker destroy` |
| `arms/15-operator-list-after-destroy.out` | list now shows only the pre-existing foreign agent |
| `arms/16-operator-info-after-destroy.err` | `info` after destroy → `not_found` |
| `arms/17-master-audit-operator-window.out` | master seat `audit list --server bunker-drs-01 --limit 80` |
| `arms/18-master-operator-delete.out` | `operator delete df-op-1201` (immediate, no further validation) |
| `arms/19-op-list-after-token-revoked.out|err` | same alias after the deletion → `unauthenticated: invalid token`, rc=1 |
| `arms/20-op-status-after-token-revoked.out` | same server under the SAME dead token → rc=0, `Status: OFFLINE`, Error `unauthenticated: invalid token` |
| `arms/21-master-operator-list-after-delete.out` | `no operators configured` |
| `arms/22-audit-operator-window-extract.txt` | only the 21 audit lines that name the operator identity, kept because the raw 80-cell list is too long to review inline |
| `arms/23-operator-alias-hand-edit.txt` | the manual YAML clone the CLI leaves a real operator with (DF-BUNKER-136's workaround, tokens as placeholders) |

## What this proves, in one view

- The RBAC split itself is honest: operator role can spawn/exec/info/metrics/heartbeat/destroy (arms 4, 9–15) and is denied `ServerInfo`, `QueryAudit`, `OperatorCreate`, `OperatorList` (arms 5–8). The denials are hash-chained with the identity in the audit chain (arms 17/22).
- Two things the run could NOT work around cleanly:
  1. the operator cannot register its own alias with ` bunker connect` (arms 1–2, 23): `ServerInfo` denial kills the CLI's only registration verb, so the only real first-mile path left is a hand-written YAML clone (DF-BUNKER-136);
  2. the CLI's `status` command turns the denial and the dead token into `OFFLINE` with rc=0, while `list` exits 1 (arms 5, 20 vs 19) (DF-BUNKER-138).
- Every operator spawn also carries exactly one `GetSpawnProgress … permission_denied` in the audit chain beside the successful spawn (arms 9 + 22), so the spawn runs without the daemon's stage names (DF-BUNKER-137).

## Redaction

Spawn bundle / CLI config fields carry real API keys and agent SSH paths; before
staging, every token-like run of 30+ alphanumeric characters in any committed
file was replaced with `[REDACTED]`. The raw scratch arm files and the operator
token env file stayed OUTSIDE the repo and were deleted after the run.

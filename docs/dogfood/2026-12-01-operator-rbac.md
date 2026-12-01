# Operator / RBAC dogfood — 2026-12-01

**Target:** bunker (`deployBunker/bunker`), CLI built from HEAD
`40c7eaa72bf98eb429bbeb63baf6e885850f1ae7` (== origin/main at the walk's start;
0/0 left-right parity). Live daemon: `bunker-drs-01` v0.4.0
(`https://100.79.98.66:10001`), 1 foreign agent present and left untouched.

**Surface chosen:** the operator-identity / RBAC surface (README §“Operators and
RBAC”, GAP-130). Every prior dogfood run had walked agent lifecycle, deploy,
inspect, env, renewal, connect and the introspection verbs, but not yet the
scoped-identity story: create an operator, hand it to a second principal, and
let THAT credential drive a real agent lifecycle.

**Verdict:** 🟡 **PROMISING-BUT-ROUGH — the scoped identity is honest about its
powers, but two first-mile defects make the “operator” it creates unusable
without a hand-written config edit.**

- The RBAC split itself verified live end-to-end: the operator can
  spawn → exec → info → metrics → heartbeat → destroy, and is refused
  `ServerInfo`, `QueryAudit`, `OperatorCreate` and `OperatorList` with
  `permission_denied`; every denial is authenticated and hash-chained into the
  audit trail in the operator's own name (`op:df-op-1201`).
- What does not close the loop: the freshly minted operator cannot register
  itself with `bunker connect` (the CLI's ServerInfo call is admin-only), the
  spawn-progress RPC is outside the operator's allowlist so every spawn carries
  a confusing `GetSpawnProgress … permission_denied` beside a success, and
  `bunker status` renders the very same denial (or a dead token) as
  `Status: OFFLINE … rc=0`.

This report is the evidence pointer. The committed raw arm logs live in
`.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309/`,
each row is on the board as `DF-BUNKER-136`, `DF-BUNKER-137`, `DF-BUNKER-138`.

## How this walk was driven

The CLI was built directly from the tree (no `make build`, so no repo-root
artifact churn):

```bash
go build -o <scratch>/src/bunker ./cmd/bunker
<scratch>/src/bunker version
# bunker 0.4.0 / commit 40c7eaa / built 2026-12-01T00:48:12Z / go1.26.11
```

Every command then ran under a scratch `BUNKER_HOME` (a copy of the operator's
real CLI config, with NO new credential minted and no server entry written to
the host config). The token for the host was reused at runtime from the already
registered `bunker-drs-01` server entry; the operator token was created by the
product itself in the documented way and stored only inside the scratch tree
(until the identity was deleted at the end).

## The exact arms

| # | arm | result |
|---|-----|--------|
| 0 | `bunker operator list --server bunker-drs-01` (master token) | `no operators configured` — clean baseline |
| 1 | `bunker operator create df-op-1201 --role operator --ttl-seconds 7200 --server bunker-drs-01` | rc=0, token printed exactly once, `expires_at` +2h |
| 2 | `bunker connect https://… --tls self-signed --name drs-op --token <operator token>` | rc=1 `permission_denied: role "operator" is not permitted to call /bunker.v1.Bunkerd/ServerInfo` (DF-BUNKER-136) |
| 2b | manual YAML clone in the scratch config (same `cert_pin`, operator token) | alias works afterward — the workaround a teammate would have to reproduce by hand |
| 3 | `bunker list --server drs-op` | rc=0, live agents listed |
| 4 | `bunker status / audit list / operator list / operator create` under the operator token | status rc=0 “OFFLINE/permission_denied”, audit rc=1 QueryAudit denial, operator list rc=1 OperatorList denial, operator create rc=1 OperatorCreate denial (DF-BUNKER-138 for status) |
| 5 | `bunker spawn df-op-1201a --server drs-op --ttl 1h --preset open` | rc=0, 9 s warm. No stage names — audit shows one `GetSpawnProgress permission_denied` next to the success (DF-BUNKER-137) |
| 6 | `bunker exec / info / metrics / heartbeat` on that agent | all rc=0; metrics carries 330.5 MB / 8 GB real cgroup numbers |
| 7 | `bunker list` again | 2 agents (ours + pre-existing foreign `100b5cf9` untouched) |
| 8 | `bunker destroy df-op-1201a --server drs-op` | rc=0; home archived; local SSH key removed; `list` back to 1; `info` → `not_found` |
| 9 | master `audit list --server bunker-drs-01 --limit 80` | 21 lines carrying the operator identity: every spawn/exec/destroy plus every denial with outcome `permission_denied` |
| 10 | master `operator delete df-op-1201`, then `bunker list --server drs-op` | rc=1 `unauthenticated: invalid token`; deletion immediate; master `operator list` → `no operators configured` |
| 11 | same dead token on `bunker status --server drs-op` | rc=0 `Status: OFFLINE / Error: server info: unauthenticated: invalid token` — misread, not a real outage (DF-BUNKER-138) |

## What the RBAC contract got right (verified live)

- The role table is honest on the Bunkerd surface. `operator` did exactly the
  lifecycle verbs and nothing else; the “closed allow-list” semantics held —
  nothing outside the allowlist worked, and every attempt left a denial record
  in the audit chain naming the operator.
- The deletion is immediate and durable in one live observation (token stops
  validating on the very next command; `operator list` is empty afterwards).
- The audit trail is the right place to answer “who did what”: 21 records in
  one ~10-minute window covered the spawn, exec, destroy, and every denial.

## What to fix FIRST

1. **DF-BUNKER-136 — the operator cannot onboard through the CLI.** The
   token-create output says “put it in the operator's own env (BUNKER_TOKEN) or
   a server entry in `~/.bunker/config.yaml`”, but `bunker connect` (the only
   verb that writes that entry) makes a `ServerInfo` call that the operator
   role is refused. A real teammate with only the operator credential must
   hand-edit the YAML. Fix the ServerInfo subset or ship a documented
   operator-token registration path.
2. **DF-BUNKER-137 — operator spawn runs without the daemon's stage feed.**
   One `GetSpawnProgress permission_denied` per spawn in the audit chain, and
   the CLI's progress lines stay generic. Classify the progress RPC under the
   operator role, or have the CLI skip it deliberately.
3. **DF-BUNKER-138 — `bunker status` turns an auth/RBAC denial into
   `OFFLINE, rc=0`.** Shell/CI callers cannot tell a scoped-identity failure
   from a real outage; `bunker list` on the same server returns rc=1. This is
   the GAP-037 / DF-BUNKER-43 / DF-BUNKER-64 exit-code family with a new
   mechanism (RBAC / token death).

## What a NEW integrator needs to know (not obvious from the docs)

- `BUNKER_TOKEN` does NOT make `bunker connect` pass with an operator token;
  the CLI does not expose a token-less way to write the server entry.
- An operator alias needs its own server entry in the CLI config, not a
  per-command flag. On this build, clone the existing server block, rename it,
  set `token:` to the operator credential, keep the `cert_pin`.
- The spawn bundle prints `~/.bunker/keys/` as the save path, but on this build
  the XDG config dir is the real state root (`${XDG_CONFIG_HOME:-~/.config}/bunker/config.yaml`,
  `…/bunker/keys/`). Already tracked as DF-BUNKER-133; this run hit the same
  gap again on a scratch `BUNKER_HOME`.
- Use `bunker list --server <alias>` when `bunker status --server <alias>`
  answers “OFFLINE” — on this surface it did because the credential was not
  allowed to do the status call, not because the host was down.

## What this run did to the repo

- No source changed. No board row status changed (three net-new pending rows).
- No credential minted, no server entry changed on the real host config, no
  visibility/permission change, no foreign agent touched.
- Left behind: this report, the committed evidence dir, a diagnostics §35, a
  usage-skill section, the three pending board rows and the `dogfood-log.md`
  entry for tick `bunker-dogfood-2026-12-01-03-03-09`.

## What this run left UNVERIFIED

- Whether the operator role's `GetSpawnProgress` denial is a deliberate
  choice in the allowlist code, an accident, or a classification TODO — the
  run drove the surface, not the config code that classes it.
- Whether another daemon version serves the same denial pattern (one 0.4.0
  daemon measured).
- The `bunker status` “OFFLINE” rendering was verified for the
  `permission_denied` and `unauthenticated: invalid token` cases only, not for
  a genuinely unreachable host in the same window (the GAP-037/DF-BUNKER-43
  rows own that shape).

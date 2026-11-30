# Evidence — dogfood delivery 2, tick `bunker-dogfood-2026-11-30-22-44-36` (2026-11-30)

Raw-trail companion to the log entry "2026-11-30 delivery 2 (renewal surface) —
restart still kills Docker under the fixed lifecycle, and renew refuses where
destroy succeeds" in `.coding-hermes/dogfood-log.md`.

## Scope

Delivery 1 of this tick (run 36) drove the operator-introspection surface
(paths / registry list / audit status+verify). This delivery drives the ONE
documented surface delivery 1 did not touch and that a product commit (`c8fe7a0d`,
SURF-010) landed mid-day: the **renewal / kept-box surface**
(`heartbeat`, `renew`, restart-expiry semantics, TTL reaping) against the new
`docs/renewal.md` contract.

- CLI: built from HEAD `b9b73189` in a scratch archive tree
  (`bunker 0.4.0`, sha256 `1b3d5833…f174e5f`, commit unknown — plain `go build`,
  no ldflags); scratch root `~/.hermes/cache/scratch/bk-df-head`, product tree at
  repo HEAD unchanged.
- Daemon: `bunker-drs-01` (bunkerd 0.4.0, ONLINE, shared net + host /tmp —
  isolation state is separately owned by DF-BUNKER-117/GAP rows, not this run).
- Every agent was spawned by this lane and destroyed by this lane
  (`df-renew-1`, `df-renew-2`, `df-renew-3`; final `list --server bunker-drs-01`
  → "No agents found"). One foreign-adjacent agent (1366326d, sibling lane) was
  never touched. One consent-gated remediation compound (the pkill remedy the
  `renew` refusal itself prescribes) was NOT run and is reported as an
  unverified arm, not silently skipped.

## Install leg (run, not skipped)

Full ephemeral battery at HEAD `b9b73189`: `bunker-qa.sh launch/collect` on
`bunker-drs-02`... corrects itself: server **dedi-2** (0.2.1, 12% disk,
0 residue). Agent `0fcbbbbb`, spawned 23:30Z, collected 23:54Z, agent gone
afterwards (list empty). 28 ledger rows: **13 OK — `fresh-install` OK
(build of HEAD on the fresh agent) and `upgrade` OK (v0.2.0 tree → HEAD
reinstall clean)** — plus 5 FAIL, 3 INFO, 2 N/A, 2 UNVERIFIED, 2 SKIPPED, 1 WARN.
The FAIL cells are: `lint` (parallel-golangci collision, owned by QA-BUNKER-127),
`tests`/`ci-pass`/`chaos-disconnect` (one test — DF-BUNKER-129-R2),
`chaos-corruption` (the harness's own fixture, harness evidence). Durable copy:
`~/.hermes/qa/evidence/bunker/qa-20261130T235022Z`; the merged ledger is copied
to `arms/battery-evidence.jsonl` (28 rows, EVIDENCE-SHA256
a9913be9e1d2b9ede4c13096eb168ef8287fafb47386588b08063db09b6f31e6,
EVIDENCE-VERIFY=MATCH).

## Arms (renewal contract vs live behavior)

| file | what it proves |
|---|---|
| `spawn1-bundle.txt`, `info-before-heartbeat.txt` | contract 1 holds: `spawn --ttl 1d` stamps Expires exactly +24h; `info` shows "Expires At" |
| `heartbeat-1.txt` | contract 2 holds: heartbeat on a 1d box prints the UNCHANGED expiry plus the honest never-shortened message |
| `restart3.txt` → `docker-before-restart.txt` vs `docker-after-restart3.txt`, `renews` timing | the CONTROL PAIR: one variable (`bunker restart`) turns a working agent into a dead-Docker agent; expiry reset to now+6h also confirmed |
| `docker-remedy-journal.txt` | the mechanism the user can see: docker.service fails with "failed to lock /run/user/1000/dockerd-rootless/lock, another RootlessKit is running…", then systemd rate-limits ("Start request repeated too quickly") |
| `docker-resetattempt.txt`, `sock-path-after-restart.txt`, `runbunker-dir.txt` | even a manual `systemctl --user reset-failed docker.service && start` boots rootlesskit — but the socket appears ONLY at `/run/user/<uid>/docker.sock`, never at the `/run/bunker/<id>/docker.sock` path every product surface (exec wrapper, info tunnel, spawn bundle) prints; `DOCKER_HOST=unix:///run/user/1000/docker.sock docker ps` works |
| `renew-reportonly.txt` | `renew --no-destroy` drift pre-flight works and is honest (2 stale-path hits named, nothing destroyed) |
| `renew-full.txt`, `pkill-step.txt` | the renewal refusal itself, quoted verbatim: refuses on "1 live process(es) under uid 1000: pid: [systemd]" while claiming the destroy path stops the systemd user manager automatically |
| `destroy-renew1.txt`, `list-after-destroy.txt` | `bunker destroy` on THE SAME live state that renew refused — rc=0, agent gone |
| `spawn2-bundle.txt`, `list-reap-1.txt` | TTL reaping: 1m box reaped without any client action; observed gone 81s after expiry (poll-bounded, consistent with the ≤1-minute reaper claim) |
| `destroy-renew3.txt`, `list-final.txt` | teardown verified twice; no local key residue |

## Redactions applied to every committed copy

- `API Key: …` → `<REDACTED-agent-api-key>`
- `ssh-ed25519 …` payloads and PEM/OpenSSH blocks → `<REDACTED-ssh-key>` /
  `<REDACTED-KEY-BLOCK>`

Raw per-command captures stay in the lane scratch tree (`~/.hermes/cache/scratch/
bk-df-head/renews/`, 24h prune); each committed file quotes rc and wall times.

## Unverified arms

- A completed `bunker renew` (destroy + re-spawn on the same id) was NOT
  observed: the renewal destroy was refused by the live-process gate and the
  gate's own prescribed kill remedy is a consent-gated destructive compound on
  this surface. Whether a renewal completes on a box that was NEVER restarted
  remains unverified — the two prior runs of this surface (delivery-1's
  neighbors) did not drive it either.
- Whether expiry-destroy archives the home correctly is host-side state
  (`docs/renewal.md` step 0); not verifiable from the client here.

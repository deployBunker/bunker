# Evidence — bunker-dogfood-2026-12-01-030309-dup2 (records-only delivery 2)

Tick `bunker-dogfood-2026-12-01-03-03-09`, second recorded delivery. This directory
carries the two read-only arms that answered the clauses the operator/RBAC walk
(delivery 1, `../bunker-dogfood-2026-12-01-030309/`) left unverified. No board row
was minted; evidence appends to existing pending rows DF-BUNKER-137/138.

## Binary and tree

- Tree graded: `git archive HEAD` of `deployBunker/bunker` @ `77d4a49c` (== origin/main at fire time, 0/0 left-right parity).
- Binary: `bunker 0.4.0`, go1.26.11, build 9.82 s, MAXRSS 379272 KB.
- sha256(bunker) = `f9ccf2e77486f8a5893bcd65bf6dee0da05a2ddd88d50b6b61ee8262d95f632c`.

## Arms

| file | command | result |
|---|---|---|
| arms/status-deadbox-{cold,warm}.{out,err,time} | `BUNKER_HOME=<scratch> bunker status --server dead-box` (https://127.0.0.1:9, connection refused) | rc=0 BOTH samples; stdout renders "Status: OFFLINE / Error: server info: unavailable: dial tcp 127.0.0.1:9: connect: connection refused"; stderr empty. WALL 0.04s cold / 0.03s warm |
| arms/list-deadbox.{out,err,time} | `bunker list --server dead-box` | rc=1; stderr names the 3s connect bound and the real cause. WALL 0.01s |
| arms/status-timeoutbox-{cold,warm}.{out,err,time} | `bunker status --server timeout-box` (https://10.255.255.1:10001, unroutable) | rc=0 BOTH; "Status: OFFLINE / Error: server info: deadline_exceeded ... i/o timeout". WALL 5.04s / 5.01s |
| arms/list-timeoutbox.{out,err,time} | `bunker list --server timeout-box` | rc=1, bounded message. WALL 3.06s |
| arms/source-attribution.txt | read-only greps of internal/cli/status.go and internal/cli/list.go | the 5s status wait is `statusDialTimeout = 5 * time.Second` (status.go:156, dialer :186); list bounds at 3s (list.go:103) |
| arms/rbac-classification.txt | read-only greps of internal/auth/rbac.go | GetSpawnProgress is in neither allowlist table (default-DENY, comment rbac.go:50-55); falls to the :97 fallback string |

## Hygiene

- Scratch BUNKER_HOME was cloned from the operator's XDG config by a staged script that never prints a token; scratch config lives OUTSIDE the repo and is deleted after the run. Server-entry URLs and error banners are the only identifiers in these arm files (checked: no `token`/`Authorization`/key material in any staged file).
- No live daemon touched; no agent spawned or destroyed; no new credential minted.
- Scratch root: /home/kara/.hermes/cache/scratch/dogfood_bunker_1201 (rig scripts stage_a_build.sh, stage_b_config.py, stage_c_probe.sh).

# Dogfood integration report — 2026-11-30: deploying a directory to a live fleet agent

Run: tick `bunker-dogfood-2026-11-30-22-01-19`. Product HEAD `387667835b0eaac4e1fdea6bcb1705f6565de4a2`, `origin/main` at 0/0 at the start of the live leg. CLI built from that exact tree into scratch and driven against the deployed `bunker-drs-01` daemon (v0.4.0, online, 1 pre-existing foreign agent untouched). No source code changed; the only repo writes are this report, the dogfood-log entry, the diagnostics section, and two board rows for the findings (the board tree is already dirty from the sibling foreman wave, so the dogfood writes were intentionally left uncommitted rather than sweeping sibling state into a commit).

## Promise under test

A user can build a small project locally, `bunker deploy` that directory to an agent, rebuild from it there repeatedly as the source changes, and then clean the agent up. The README documents deploy as "Deploy a directory into an agent's environment", push-only, with a proportional copy budget after GAP-144.

## Real use

- Standard default spawn remains refused by the deployed fleet daemon: `bunker spawn df30deploy-170700 --server bunker-drs-01` fails in 12.53s at `slice-limits` with `containment landing did not converge within 40 reads: memory.swap.max = "max", want "0" (bar swap)`. This is fresh evidence for the already-open `DF-BUNKER-124`, not a new row.
- Open-preset spawn (`--preset open --ttl 20m`) succeeds in 11.18s on the same host and gives a usable agent `df30deploy-170800`. The spawn bundle still prints the agent API key and ssh key path as live data; that is the already-open `QA-BUNKER-112` hygiene defect. The key was used only in ephemeral scratch paths and the agent is destroyed below.
- Functional deploy path: a 37-file / 84,044-byte source tree (`deploy-src`) deployed to `/home/bunker-df30deploy-170800/deploy-test` in 15.13s, rc=0. Verified over `bunker exec`: 37 files present, `scripts/verify.sh` retained mode `755`, ownership corrected recursively to the agent user, and the source contents readable. Warm `bunker exec` checks took 0.43s.
- The update loop is wrong: the second identical deploy into the same destination also returned rc=0 (`Deployed ... to ...`) in 13.66s, but it did not update the deployed tree — it created `deploy-test/deploy-src/...` inside it, leaving 74 files at the destination. A third deploy after changing `config/app.json` from port `8080` to `9090` returned rc=0 again, and after that the top-level deployed tree still served `8080` while the nested copy served `9090`. This is the substantive finding, filed as `DF-BUNKER-127`.
- Performance of the same 37-file / 84KB transfer was user-noticeable: 15.13s cold right after the spawn and 13.66s / 14.01s on warm redeploys. A raw `scp -r` over the same key/host/port took 13.74s, so the CLI's own overhead above the transfer is ~1–2.7s; `ssh true` with the same connection options is 0.94s and the measured RTT is ~77ms. The same tree through a tar stream over SSH landed, was readable, and was chowned in 1.29s — 10.8× faster. That is filed as `PERF-026`; the hot path is the recursive scp at `internal/cli/deploy.go:174-180`, wait-bound rather than CPU-bound, so a tar pipe is the measured counterfactual instead of a flamegraph.
- One honest fixture note: the first `scripts/verify.sh` check failed because the fixture itself expected 20 files in `src` while the nested `src/lib` made it 25. The correct direct probe returned `src_files=25` and `VERIFY-PASS`. That was a test-fixture error, not a product failure, and is not filed.

## Performance

Warm/cold numbers above. The deployment path is slow enough that a developer with a normal node- or Go-shaped tree would feel it every update; a recursive per-file scp at ~77ms RTT plus the one-connection handshake is the mechanism, and the tar-pipe counterfactual removes ~87% of the wall time. Profile: not a flamegraph, because the path is network-wait-bound, not CPU-bound; the measured alternative transfer is the evidence of record.

## Judgement

Verdict for this surface: WORKS-BUT-ROUGH. Fresh open-preset deploy and read-back are honest, ownership and permissions are correct, and the agent tears down cleanly. The normal update loop silently loses the point of a re-deploy, and the transfer itself is ~14× slower than a simple tar pipe on a real link. Both are filed under their own ids; no code change was made.

## Findings / ownership

- `DF-BUNKER-127` (new, P2): deploy silently nests a re-deploy into an existing destination and reports success; the user's deployed tree stays stale.
- `PERF-026` (new, P2): deploy pays ~14s for 37 tiny files / 84KB at ~77ms RTT; tar pipe completes the same tree in 1.29s.
- Existing rows carrying fresh evidence, not re-filed: `DF-BUNKER-124` (standard preset still refused on drs-01), `QA-BUNKER-112` (spawn bundle still prints live credential and ssh key path), `DF-BUNKER-117` (host still reports `HOST-SHARED /tmp` before host provisioning), `PERF-020` (copy second-handshake family).

## Install leg

The required `bunker-qa.sh` ephemeral-agent install leg ran this tick against `bunker-las-03` (`BUNKER_QA_SERVER=bunker-las-03 BUNKER_QA_SPAWN_TIMEOUT=180 BUNKER_QA_TTL=3h BUNKER_QA_EVIDENCE=/tmp/bunker-qa-evidence-20261130T2240Z.jsonl bunker-qa.sh launch /home/kara/deployBunker/bunker --keep`). Target binding and launch were OK, the fresh agent `78d5f130` was created, the battery completed, and one collect pulled 29 evidence rows (25 agent-cell rows plus 4 controller rows) into `/home/kara/.hermes/qa/evidence/bunker/qa-20261130T225249Z/` with `manifest.json`. Ledger SHA256 `6918d6cbef416d7fd2ddab2cf1133ed8fb231bfdc31a238791e5abf9157a127f`; `bunker-qa.sh verify-evidence` against that dir returns MATCH. Grade of the 25 agent-cell rows: **16 OK / 4 FAIL / 4 N/A-or-SKIPPED / 5 INFO-WARN-UNVERIFIED**.

- OK cells that matter: `fresh-install` OK (Go 1.27.4 etc. bootstrapped; build leg OK), `upgrade` OK (previous v0.2.0 → HEAD reinstall clean), `chaos-disconnect` OK.
- The four reds are the same owned classes, now re-proven at HEAD `3876678`: `lint` FAIL rc=3 `parallel golangci-lint is running` (`QA-BUNKER-127`, with `QA-BUNKER-126`'s version-skew still present in the pinned install); `tests` FAIL rc=1 on the known default-registry/host-environment classes plus a `bunk-0582` process-ownership refusal; `ci-pass` FAIL native rc=1 with `internal/tunnel` and the spawn/concurrency/apparmor classes red; `chaos-corruption` FAIL on the append-log torn-line/malformed-line silent-accept control (`QA-BUNKER-121`).
- `chaos-errorpath` is NOT resolved here: the harness arm saw the application start and exit cleanly on a missing config (`rc=0`), which is exactly the `DF-BUNKER-122` class and not a pass.
- One harness finding: our hand-chosen evidence path was outside the checkout, so the collect emitted `evidence-outside-repo WARN` and the raw `/tmp` ledger alone verifies by SHA only, not manifest. The evidence dir + manifest at `/home/kara/.hermes/qa/evidence/bunker/qa-20261130T225249Z/` is the durable handle; no new row was filed because this is a lane mistake, not a product defect.

The final install verdict is **PARTIAL/FAILED, not PASS**: the fresh machine installs and upgrades, but the declared lint/test gates grade red for owned reasons and two chaos cells are unverified/skipped. Agent `78d5f130` was destroyed rc=0 in 112.53s after collect (6.5 GB home, local key removed, verified absent from `list`), so the leg left no container behind.

## Residue

Agent `df30deploy-170800` was destroyed rc=0 in 12.23s (home 248.4 MB, local SSH key removed, agent absent from `bunker list`); scratch fixture lives under `/home/kara/.hermes/cache/scratch/bunker-dogfood-20261130-220119/`. No local listener or local process was left running, no permission or visibility change was made, and no credential was minted. The deployed foreign agent on the same host was never touched.

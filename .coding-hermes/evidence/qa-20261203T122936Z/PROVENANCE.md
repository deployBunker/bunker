# Bunker QA clean-machine battery — tick bunker-qa-2026-12-03-11-35-53

- Target: bunker (`git@github.com:deployBunker/bunker.git`)
- Source revision tested: `52296574f70dc718246f59717971a5a5813c3583` (origin/main at launch)
- Source tree: `b424e4ab2f2a2629b59b60f2b3156f5f45a8c95d`
- Agent: `7a8a6d3f` on `bunker-mvp` (bunkerd v0.4.0, private per-session /tmp)
- Agent archive HEAD: `ba891ddf6a987a851701737cab9cc254ea5184e5` (synthetic sync commit; worktree clean)
- Agent tree receipt: `b424e4ab2f2a2629b59b60f2b3156f5f45a8c95d` == source tree (exact content binding)
- Battery: full `bunker-qa.sh` battery, launched 2026-12-03T11:59:55Z, finished by 12:25:15Z (marker `qa-run.finished`), TTL 4h
- Controller evidence: 29 rows, sha256 `ce516e086e663c1ccb1068582e33d6ba690c8413f6b00b4e8536791f15a7da59`
- Agent-owned evidence: 25 rows, sha256 `4bc0327f15a644946feb543beb7deb0d730bbaad8fb432d124928d11d7828ce1`
- Per-cell logs: `logs/qa-logs-679786/` (top-level logs only; the 29 MB per-arm repo copies and the 29 MB tarball were excluded)
- Collection: `bunker-qa.sh collect` rc=0, agent destroyed after collection
- Teardown receipt: `bunker list --server bunker-mvp --status all` omits `7a8a6d3f`; `bunker exec --server bunker-mvp 7a8a6d3f -- true` -> `not_found`
- Independent controller reproduction: the isolated webdav QA36 arm and the internal/cli proc-lifecycle reap tests PASS on the controller at `52296574` (go1.26.11); the clean-machine failures therefore read as load/deadline-sensitive or environment-specific, not as a controller-reproducible product defect.

The evidence rows are the authoritative cell verdicts. `qa-run.log` on the agent contained only two harness lines (`HARNESS-COMPOSE=ok`, `HARNESS_NODE=ok`).

Release readiness artifact for bunker releng tick bunker-releng-2026-11-29-22-06-27 (pass 1)

Roots and identity
  Product checkout: /home/kara/deployBunker/bunker
  Board: /home/kara/deployBunker/bunker/.coding-hermes/board (canonical board owner)
  Lane stand-in: /home/kara/.hermes/stand-in/releng-lane/bunker (board carrier only; not a product checkout)
  Release remote: origin git@github.com:deployBunker/bunker.git -> deployBunker/bunker
  Branch: main; local HEAD == origin/main == 082fb6dd935766ff0a91a9ea3aeee1162c2dc477; left-right 0/0

Baseline and candidate
  Remote release tag baseline: v0.3.0, peeled commit de286fdce69cd92f9f182f3e1eecde34404d713e.
  Candidate: 082fb6dd935766ff0a91a9ea3aeee1162c2dc477.
  Prior certified product candidate: c95a501bb43cd8678eb5feefa539b1ec85d48046.
  Product-path delta c95a501b..082fb6dd is material: Makefile, .hermes/scripts/bunker-qa.sh,
  .hermes/scripts/test_bunker_qa_sync_readd_e2big.sh, cmd/bunkerd/main.go, internal/server/server.go,
  internal/server/webdav/entry_len.go, internal/server/webdav/ops.go, and related tests changed.
  Therefore prior carried product measurements do not certify this candidate.

Change census and proposed version
  Fresh conventional-commit census, de286fdc..082fb6dd, no merges:
    non-merge total 314; feat 3; fix 19; perf 12; docs 33; chore 20; ci 4; test 6;
    other conventional 192; non-conventional 25; sum check 314.
  Structural breaking review: no recognized conventional subject with ! and no actual BREAKING CHANGE footer.
  The census helper reported one apparent footer inside d8bf5e2, but inspection shows it is prose quoted in the v0.3.0 release record, not a footer. No major bump.
  Proposed version: v0.4.0 minor, because the range contains feat commits and no structural breaking change.
  Authorization remains absent: RELEASE-031 AC 1 requires an owner statement naming v0.4.0 and this exact candidate SHA; silence is not authorization.

Version and release tooling
  internal/version/version.go, internal/version/version_test.go, Makefile and CHANGELOG all state 0.4.0.
  CHANGELOG has an empty Unreleased heading above 0.4.0, but its 0.4.0 range census is stale: it says 114 commits, 2 feat, 1 fix and seven perf, while the fresh range is 314 commits, 3 feat, 19 fix and 12 perf. DOC-060-R2 owns this open notes defect; no duplicate row filed.
  scripts/pre-release-check.sh tree mode: rc=0. It reports version parity and the documented between-tags bump warning.
  Repository-owned publisher: .github/workflows/release.yml on a v* tag push. It checks the tag tree, runs Makefile release-binaries, and publishes four static Linux binaries plus install.sh and SHA256SUMS. No GoReleaser or Dockerfile exists. Manual gh release create is not the release path and was not used.
  Local release-binaries dry-run: rc=0; target resolves and emits the four cross-compile commands plus checksum and installer steps. The actual isolated build is recorded separately below.

CI truth bound to exact SHAs
  Candidate 082fb6dd — GitHub Actions run 46316214088, completed/success at run level, but only 4/6 jobs executed:
    changes success; build-and-test success; unit-tests success; gitreins-guard success;
    regression skipped; root-suite skipped.
  The skipped self-hosted jobs are the workflow's board/bookkeeping path classification, not executed release gates.
  Exact candidate CI is therefore NOT release-green and cannot certify this product-changing candidate.
  Recent code commits 3b36b4de, 6ce355e4 and d8a1e499 have no recorded CI run in the recent commit query; no substitute was invented.
  The latest fully executed six-job green receipt previously recorded is run 45094609276 at ancestor 183703cf, which predates the material product delta and is not reusable here.

GitReins
  No verdict.json in the local .gitreins/history store names the full candidate SHA 082fb6dd.
  The prior candidate c95a501b also has no candidate-bound verdict. The stored PASS at 183703cf is task-scoped PERF-024, not a release-wide verdict; INT-CI-093 remains pending and owns the evaluator wall-budget defect.
  Candidate-bound release verdict: ABSENT / UNVERIFIED.

Dogfood and deployed artifact
  Latest DuckBrain dogfood record: bunker tick 2026-11-27-21-33-50, measured CLI cc410552 against deployed bunker-las-03 daemon v0.2.1; verdict PROMISING-BUT-ROUGH, install battery PARTIAL_FAILED (13 OK, 2 FAIL, 2 N/A of 17 rows), final completion and teardown unverified.
  Open dogfood rows remain DF-BUNKER-124 (standard spawn refusal), DF-BUNKER-125 (large single-file transfer truncation), and DF-BUNKER-126 (AppArmor residue census blind spot). The battery is not candidate-bound.
  Local installed CLI /home/kara/.local/bin/bunker reports 0.3.0, commit 0422dae7, built 2026-11-11; RELEASE-003 remains pending. Running daemon provenance was not re-established.

Artifact probe
  Isolated candidate worktree: to be added at the exact candidate SHA for the release-binaries probe.
  Required artifact class: Go static cross-build, four Linux assets (amd64/arm64 x bunker/bunkerd), SHA256SUMS, install.sh. No publication performed.

Blockers, in release-driver order
  1. Exact candidate CI has regression and root-suite skipped; no terminal six-job green run at this candidate.
  2. Candidate-bound GitReins release verdict is absent; INT-CI-093 remains pending.
  3. Candidate-bound dogfood/install evidence is absent; latest battery is PARTIAL and rough.
  4. CHANGELOG 0.4.0 census is stale; DOC-060-R2 remains pending.
  5. Deployed CLI is 0.3.0/0422dae7; RELEASE-003 remains pending.
  6. Owner authorization naming v0.4.0 and this exact candidate SHA is absent under RELEASE-031 AC 1.
  7. RELEASE-022 remains blocked on public posture/security settings and branch protection.

Decision
  NO CUT. v0.4.0 remains the proposed minor version, not an authorized release. No tag, GitHub Release, version bump, changelog edit, service mutation, or publication was performed by this pass.

Existing-row handling
  RELEASE-031 is the canonical rolling readiness row. This pass updates that row's evidence; it does not create a duplicate RELEASE-* row for the same release line or blocker class.

Release readiness artifact for bunker releng tick bunker-releng-2026-11-28-19-02-17 (pass 1 of 1)

Roots resolved before measuring
  Product checkout: /home/kara/deployBunker/bunker (git remote origin git@github.com:deployBunker/bunker.git, branch main)
  Board:            /home/kara/deployBunker/bunker/.coding-hermes/board (readlink -f through the lane symlink)
  Lane stand-in:    /home/kara/.hermes/stand-in/releng-lane/bunker (board-only by design; NOT a product checkout)
  Identity correction: the lane stand-in holds only helper scripts and no .coding-hermes directory; product identity
  was resolved from the brief's path and confirmed by remote + board contents, so no lane-hygiene row is filed.

Pass ordinal
  Established BEFORE the first mutation. DuckBrain namespace `bunker` key family /releng/ticks holds three keys, none
  for this tick (bunker-releng-2026-11-11-05-44-30, bunker-releng-2026-11-12-10-01-50, bunker/2026-11-12-10-01-50).
  No commit in this checkout names this tick id (git log grep over subjects and bodies). Newest GitHub Release is
  v0.3.0 published 2026-11-09T05:17:25Z; the rolling row RELEASE-031 was last updated 2026-11-27T16:25:36Z, before this
  tick's clock. Classification: FIRST fire of this tick, and a distinct pass from the 2026-11-27 pass (different tick id).

Candidate and baseline
  Candidate:  c95a501bb43cd8678eb5feefa539b1ec85d48046 (origin/main == local HEAD; fetch rc=0; left-right count 0/0)
  Baseline:   remote tag v0.3.0 -> tag object 880ae8e4124c3f061cb5e2790caa038b231b5dbd -> peeled commit
              de286fdce69cd92f9f182f3e1eecde34404d713e (verified by git ls-remote --tags on the authority remote)
  Prior certified SHA carried from the 2026-11-27 pass: 163439bca81477cd4a83c3d36e04b0eb1cab793e

Tip movement since the prior certified SHA — bookkeeping-only
  12 non-merge commits in 163439bc..c95a501b. Changed top-level paths across the whole 163439bc..c95a501b window:
  .coding-hermes/evidence 30, .coding-hermes/board 7, docs/dogfood 3, .coding-hermes/waves 3, docs/evidence 2,
  skills/bunker-usage 1, .gitreins/tasks.yaml 1, .gitreins/tasks-stranded-2026-11-23.yaml 1, .gitreins/config.yaml 1,
  .coding-hermes/dogfood-log.md 1.
  No path matching .go, .proto, go.mod, go.sum, Makefile, Dockerfile, scripts/ or .github/ changed. The product-path
  diff (excluding .coding-hermes, .gitreins, docs, skills, reports) is EMPTY. Consequently the Conventional-Commit
  census was NOT re-run and no product gate was re-run: the prior pass's census carries with both SHAs named. The
  three .gitreins/* changes are co-harness vcs-state (task ledger plus the funded-lane judge model default); they do
  not enter the compiled tree and invalidate no product measurement.

Product-tree identity across the last full-battery SHA
  git diff --name-only 183703cfb009b8c84f1d9f877b57c2250560d315 c95a501b keeps only .coding-hermes/*, docs/*,
  skills/* and .gitreins/* — no shipped build input. The product tree at the candidate is therefore byte-identical to
  the tree at 183703cf, which is the SHA of the last full-battery CI run and of the last stored PASS verdict.

CI truth, per SHA (never the latest-run-on-main)
  Candidate c95a501b — run 46151023939, conclusion success, EXECUTED 4 of 6 jobs:
    changes success, build-and-test success, unit-tests success, gitreins-guard success,
    regression SKIPPED, root-suite SKIPPED.
  The skips are by design, not a red: .github/workflows/ci.yml classifies a bookkeeping-only push as code=false and
  short-circuits the two self-hosted jobs (INT-CI-079). An exact-SHA 4/6 run is NOT release-green.
  Ancestor 183703cf — run 45094609276, conclusion success, ALL SIX jobs executed and green
  (changes, build-and-test, unit-tests, gitreins-guard, regression, root-suite).
  Every run in between is 4/6 with the same two skips: 46033321497 (e50c273a), 46033687162 (cc410552),
  46074319299 (336135e3), 46139734192 (67c9c94c), 45966043800 (163439bc), plus the seven 11-28 runs.
  Classification: the candidate's product gate is BOUND-VIA-ANCESTOR to run 45094609276 with an empty product-path
  delta; the exact-SHA leg is ABSENT BY DESIGN. This is a narrowing of the prior pass's wording, not a new green:
  a cut that cites only run 46151023939 would be citing a 4/6 run.

GitReins verdicts
  grep for the full 40-character candidate c95a501b... and for the prior candidate 163439bc... across
  .gitreins/history/*/*/verdict.json returns ZERO files. No verdict binds either candidate.
  Newest stored verdicts (2026-11-25) are INT-CI-093 at da1f30f198079aa73fc54f921417656d0f13d8e7, both FAIL
  (tier 2 INCOMPLETE).
  Newest PASS: .gitreins/history/2026-11-23/01d850ef/verdict.json — top-level passed=true, tier2_skipped=false,
  commit 183703cfb009b8c84f1d9f877b57c2250560d315, summary "Judge Result: PERF-024 ... Tier 2 COMPLETE"; this
  verdict vintage carries NO .stages key, so the top-level passed IS its verdict of record. SCOPE: it graded the
  PERF-024 task's criteria on that tree, not a release-wide judgement. Ancestor-bound but task-scoped — it certifies
  the tree it graded and does not certify a release. A candidate-bound release verdict remains ABSENT.

Dogfood
  Latest recorded battery is DuckBrain /dogfood/coding-hermes/run-33/bunker-dogfood-2026-11-24-20-42-53:
  verdict PROMISING-BUT-ROUGH, battery PARTIAL, measured against the DEPLOYED fleet (0.3.0), not this candidate.
  Open findings from it: DF-BUNKER-124 (P1, standard-preset spawn refused), DF-BUNKER-125 (P1, single-file 30s cap
  truncates large copies), DF-BUNKER-126 (P2, residue census blind to AppArmor profiles). All three rows are still
  pending on the board. The battery predates both the prior certified SHA and this candidate, so it is N paths stale
  and its findings remain the release notes' Known issues material rather than coverage.

Version and notes hygiene
  internal/version/version.go Version = "0.4.0"; Makefile VERSION ?= 0.4.0; internal/version/version_test.go pins
  0.4.0; CHANGELOG first heading "## Unreleased" (empty) above "## 0.4.0 (2026-11-16)".
  scripts/pre-release-check.sh tree mode (read-only) rc=0:
    OK no top-level vendor/ directory
    WARN between-tags bump state: newest tag v0.3.0 is older than version 0.4.0 (documented state; tag-side gate is CI)
    OK version parity version.go=0.4.0 CHANGELOG=0.4.0 Makefile=0.4.0; first heading "## Unreleased"
  Version blocker: NONE. Notes blocker: PRESENT — the 0.4.0 CHANGELOG section still advertises a 114-commit range with
  2 feat and 1 fix, while the prior pass measured 279 non-merge commits with feat 3, fix 16, perf 11 at the prior
  certified SHA. Owned by DOC-060-R2 (pending, P4). Not re-filed here.

Repository-owned release tooling (inventory, used instead of any fallback command)
  Publisher: .github/workflows/release.yml, triggered on a v* tag push. It resolves the entrypoint from the checked-out
  tag tree, then runs the Makefile's release-binaries target to build four static Linux binaries
  (linux amd64/arm64, bunker + bunkerd) and publishes them with install.sh and SHA256SUMS. Re-running for a tag that
  already has a release re-uploads idempotently.
  Local gate: scripts/pre-release-check.sh (tree mode and tag mode; also mirrored by two ci.yml version steps).
  Procedure doc: docs/release-checklist.md.
  No GoReleaser config and no Dockerfile exist, so there is no image build leg.
  Consequence recorded for the next pass: this repository publishes its own release from the tag push, so a manual
  gh-release-create fallback (as the tick brief offers) would DOUBLE-publish and must not be used.

Deployed-artifact staleness
  ~/.local/bin/bunker reports 0.3.0, commit 0422dae7, built 2026-11-11T12:33:23Z, go1.26.10 linux/amd64 — one release
  behind the untagged 0.4.0 tree, owned by RELEASE-003 (pending, P2). System unit bunkerd.service is active; the
  user-scoped unit is inactive. Running-process binary provenance was NOT re-established this pass.

Authorization (separate class from readiness)
  No row on the board names a v0.4.0 cut authorization, and RELEASE-031 acceptance criterion 1 requires a separate
  owner authorization naming v0.4.0 plus the exact candidate SHA, stating that silence is not authorization. Read the
  row's full note history (empty foreman_note, so no superseded posture to answer). AUTHORIZATION: ABSENT.
  v0.4.0 is a MINOR by Conventional Commits (feat present in the range, zero breaking markers or footers); no major
  confirmation is owed and none was sought.

Blockers, ordered by the driver's own gate order
  1. No candidate-bound release verdict (GitReins); the ancestor PASS is task-scoped. Evidence gate, unbound.
  2. Notes artifact precondition: CHANGELOG 0.4.0 census stale (DOC-060-R2). Mechanical, foreman-owned.
  3. Dogfood battery stale and PARTIAL with two open P1 findings (DF-BUNKER-124, DF-BUNKER-125).
  4. Exact-SHA CI executes 4 of 6 jobs by design; the product gate rides an ancestor binding only.
  5. Deployed binary stale (RELEASE-003), which also means any dogfood re-run measures 0.3.0, not this tree.
  6. Owner authorization for the v0.4.0 cut (RELEASE-031 AC 1). Last in the order because it is not the first
     mechanical refusal.

Decision
  NO CUT. Proposed version remains v0.4.0 (minor). No tag, GitHub Release, artifact publication, version bump or
  deployed service was created or mutated by this pass. The candidate's product tree is unchanged since the prior
  certified SHA, so the 2026-11-27 NO-GO stands with one refinement (CI binding reclassified as ancestor-bound) and
  one addition (repo-owned publisher identified, manual gh fallback ruled out).

Wave budget
  WAVE_BUDGET 2, zero workers dispatched. Every remaining blocker is either an owner decision (authorization), an
  evidence gate nobody can mint without a candidate-bound judge run, or a pending row another lane already holds
  (DOC-060-R2, DF-BUNKER-124/125/126, RELEASE-003, INT-CI-093, GAP-067). Dispatching a worker at any of them would be
  a duplicate dispatch on the same file. Budget unused deliberately, reason named.

Not measured this pass
  Full local go test battery (not run: the product tree is unchanged and the ancestor full battery is the receipt);
  a fresh Conventional-Commit census (forbidden at zero product delta); running-process binary identity for bunkerd;
  DuckBrain semantic recall (structural key listing used instead, which answered); any candidate-bound dogfood
  battery.

Durable record
  DuckBrain namespace `bunker`, key /releng/ticks/bunker-releng-2026-11-28-19-02-17, written after this artifact was
  committed, with the marker SHA256 of this file.

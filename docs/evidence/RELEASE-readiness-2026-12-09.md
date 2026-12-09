Release readiness artifact for bunker releng tick bunker-releng-2026-12-09-10-50-40 (pass 1)
Measured 2026-12-09T10:54Z. Lane: bunker-releng (release-engineering satellite, verify-only).

Roots and identity
  Product checkout: /home/kara/deployBunker/bunker (git root; git -C used for every probe)
  Board: /home/kara/deployBunker/bunker/.coding-hermes/board (canonical owner of tasks.jsonl/events.jsonl)
  Lane stand-in: /home/kara/.hermes/stand-in/releng-lane/bunker (board symlink only; not a product checkout)
  Release remote: origin git@github.com:deployBunker/bunker.git -> deployBunker/bunker
  Default branch: main. HEAD == origin/main == 986836411d560c758f80fc56c23021c94c5f1138.
  `git rev-list --left-right --count HEAD...origin/main` = 0 0 after `git fetch --no-tags origin main` (rc=0).
  Forge assumed by remote URL (github.com); every forge query used --repo deployBunker/bunker.

Baseline and candidate
  Remote release baseline: annotated tag v0.3.0, peeled commit de286fdce69cd92f9f182f3e1eecde34404d713e
  (ls-remote shows v0.3.0 object 880ae8e4... and ^{} de286fdc...). Published Release v0.3.0 is the forge
  "Latest" object, 2026-11-09T05:17:25Z. Remote tag list ends at v0.3.0 — there is NO v0.4.0 tag.
  Candidate for this pass: 986836411d560c758f80fc56c23021c94c5f1138.
  Prior certified candidate (pass of 2026-11-29): 082fb6dd935766ff0a91a9ea3aeee1162c2dc477.

Tip classification — product delta is MATERIAL (not a carry)
  `git diff --name-only 082fb6dd..98683641 -- . ':!releng' ':!.coding-hermes' ':!.gitreins' ':!docs' ':!skills'`
  returns ~120 product paths, including internal/agent/, internal/server/, internal/cli/, internal/config/,
  cmd/, proto/bunker/v1/*, Makefile, go.mod, go.sum, .github/workflows/ci.yml, systemd/user/, tools/.
  215 non-merge commits separate the two candidates. Therefore the prior pass's carried product
  measurements do not certify this candidate and a fresh census was run.

Change census (fresh, repository-independent helper)
  coding-hermes-releng/scripts/conventional-commit-census.py /home/kara/deployBunker/bunker \
    de286fdce69cd92f9f182f3e1eecde34404d713e 986836411d560c758f80fc56c23021c94c5f1138
  range=de286fdc..98683641  non_merge_total=520 (sum_check 520)
    feat=13  fix=50  perf=13  docs=39  chore=108  ci=4  test=13
    other_conventional=248  recognized_conventional=240  non_conventional=32
    unrecognized types among other_conventional: board=165, dogfood=34, qa=21, foreman=8, ops=7, pm=5,
    gitreins=2, releng=2 (fleet bookkeeping subjects, expected on this board).
  breaking_subjects=0. breaking_footers=1 (d8bf5e2b). INSPECTED, not a footer:
  `git show -s --format=%b d8bf5e2b` is the v0.3.0 cut decision record, and the matched text is prose —
  "the Decision-1 rule that fired (>=1 feat + green gates →". The helper's bump_rule=major is therefore a
  marker-scan artifact; there is no structural breaking change and no major bump.
  Proposed version: v0.4.0 MINOR (13 feat, 50 fix, 0 real breaking change) — unchanged from the 11-29 pass.
  Authorization to cut remains ABSENT (RELEASE-031 AC 1: an owner statement naming v0.4.0 and the exact
  candidate SHA; silence is not authorization).

Version and release tooling
  internal/version/version.go Version = "0.4.0"; CHANGELOG.md newest versioned heading 0.4.0 with
  "## Unreleased" first; Makefile `VERSION ?= 0.4.0`.
  `sh scripts/pre-release-check.sh` (tree mode, read-only) rc=0:
    OK no top-level vendor/; WARN between-tags bump state (newest tag v0.3.0 older than version 0.4.0);
    OK version parity version.go=0.4.0 CHANGELOG=0.4.0 Makefile=0.4.0; first CHANGELOG heading "## Unreleased".
  So version hygiene is GREEN, and the tree is in the documented between-tags bump state: the 0.4.0 bump
  landed 2026-11-16 without its tag, so every main build since then advertises an unreleased version.
  Still open: CHANGELOG 0.4.0 range census is stale (row DOC-060-R2, pending P4) — the live range is 520
  commits / 13 feat / 50 fix, the notes section states the 11-15 figures.
  Publisher (repository-owned, tag-triggered): .github/workflows/release.yml on `push: tags: v*`; it resolves
  the entrypoint from the tag's own tree, runs `make release-binaries`, verifies GOOS/GOARCH, version
  string, byte-identical install.sh, SHA256SUMS, and vcs.revision == tag commit, then creates/updates the
  Release with six assets (bunker/bunkerd x linux-amd64/arm64, SHA256SUMS, install.sh).
  Because the repo publishes its own release on tag push, `gh release create` is NOT the release path and
  was not used. No GoReleaser and no Dockerfile exist, so no image is part of the contract.

CI truth bound to the exact candidate SHA
  `gh api repos/deployBunker/bunker/commits/986836411d560c758f80fc56c23021c94c5f1138/check-runs`
  total_count=7:
    changes              success
    build-and-test       success
    update-pip-graph     success
    unit-tests           success
    gitreins-guard       success
    root-suite           success   (EXECUTED, not skipped — the root-gated suite ran and passed)
    regression           FAILURE
  Workflow run 48220335920 (workflow "CI", created 2026-12-09T03:22:06Z) = failure for the same reason.
  Failing step "Regression suite" (exit code 3), from `gh run view 48220335920 --log-failed`:
    ✗ connect succeeds (echo "$OUT" | grep -q "Connected")
    ✗ connect reports a numeric agent count ... (echo "$OUT" | grep -q "Agents: [0-9]*/")
    ✗ runner residue baseline: could not read a numeric agent count from 'bunker status'
      (first line: bunker: no servers configured; run 'bunker connect' first)
  Attribution: this is the SAME arm and step as pending row INT-CI-106 (run 47887161281 at 8cf91c0b,
  connect cell never verifies / operator config empty), now reproduced at the LIVE TIP — a second instance
  of one arm, not a new class. The exact-SHA gate for this candidate is therefore RED.
  Recent-run context: of the 12 newest CI runs, only run 48220335920 executed the regression job;
  runs at 3a5e5bf0, 708d42c6, 8d5a908f, 9b3d2ccc, 9e82306d, af18e2db and 218bc87f all SKIPPED
  regression and root-suite (ci.yml board/bookkeeping path classification), so they are 4/6 runs and
  cannot stand in as release-green. No green regression execution exists in this window to borrow.

GitReins
  Store: refs/gitreins/history exists (1 ref). Inventory read succeeded.
  `git grep -l 986836411d560c758f80fc56c23021c94c5f1138 refs/gitreins/history -- '*/verdict.json'`
  exit 1, no output => no verdict in the searched store names this candidate.
  Candidate-bound release verdict: ABSENT. (INT-CI-093 is closed; no substitution was invented.)

Dogfood and deployed artifact
  Not re-run this pass (verify-only lane; no candidate-bound battery exists to re-grade).
  Carried, labelled carried: last recorded battery 2026-11-27 (PROMISING-BUT-ROUGH / install PARTIAL) on
  the deployed fleet, plus in-tree dogfood records up to docs/dogfood/2026-12-01-operator-rbac.md.
  DF-BUNKER-124 (standard-preset spawn refusal) is still pending; DF-BUNKER-125 and DF-BUNKER-126 are
  complete. Candidate-bound dogfood coverage remains ABSENT.

Deployed binary staleness (measured on this host)
  ~/.local/bin/bunker --version -> bunker 0.3.0, commit 0422dae7, built 2026-11-11T12:33:23Z, go1.26.10.
  /opt/bunker/bunkerd --version -> bunkerd 0.2.1, commit bff29c84, built 2026-11-06T14:02:41Z, go1.26.10.
  Unit bunkerd: active, ActiveEnterTimestamp 2026-11-23 08:09:11 -05, NRestarts=4,
  ExecStart=/opt/bunker/bunkerd --config /etc/bunkerd/config.yaml. The file mtime (2026-11-06 09:05 -05)
  precedes the start timestamp, so the running daemon is that 0.2.1 binary; the process-level identity
  (/proc/1629077/exe) is UNVERIFIED — stat was refused with permission denied (root-owned process).
  Consequence: two releases behind the line (v0.3.0 shipped 2026-11-09), and both deployed binaries were
  built with go1.26.10 while go.mod pins `toolchain go1.26.11` (the RELEASE-024 fix), so the deployed
  stdlib set predates GO-2026-6859's fix.
  Owned by rows RELEASE-003 (pending) and RELEASE-008 (blocked); this lane does not install or restart
  live daemons, so the numbers are recorded rather than acted on.

Write-side census (shared checkout)
  `git status --porcelain` = three UNTRACKED wave manifests only:
    .coding-hermes/waves/bunker-foreman-2026-12-08-20-17-30.json
    .coding-hermes/waves/bunker-foreman-2026-12-08-20-45-40.json
    .coding-hermes/waves/bunker-foreman-2026-12-09-03-08-39.json
  The 03-08-39 manifest is `status: incomplete` and its own correction states that GAP-183 was
  fast-forwarded and pushed as 986836411d560c758f80fc56c23021c94c5f1138 before the required full
  `go test ./...` and gitreins guard ran (an ungated push), and that GAP-175's two product files remain
  modified in /home/kara/worktrees/bunker-GAP-175. That correction is CORROBORATED by this pass's CI
  reading: the tip's exact-SHA CI is red on the regression job. No live worker owned this checkout at
  probe time (the four repo-cwd PIDs seen at 05:56 had exited; two long-lived sleepers in
  internal/tunnel are the carried observation-only classification).

Blockers, in the release driver's own order
  1. Exact-candidate CI is RED: regression job fails at 98683641 (run 48220335920, connect cell).
  2. Candidate-bound GitReins release verdict ABSENT for 98683641.
  3. Candidate-bound dogfood / install evidence ABSENT (carried battery is 2026-11-27, PARTIAL).
  4. CHANGELOG 0.4.0 range census stale — DOC-060-R2 pending (P4).
  5. Deployed binaries stale: CLI 0.3.0/0422dae7, daemon 0.2.1/bff29c84, both go1.26.10 — RELEASE-003 /
     RELEASE-008.
  6. Owner authorization naming v0.4.0 and this exact candidate SHA is absent (RELEASE-031 AC 1).
  7. RELEASE-022 public posture: main branch protection decision still owner-gated; paid secret-protection
     switches unsettable on this plan.
  Gate that fires FIRST for a worker: none of 1-6 is a code change in flight for this lane; item 1 is owned
  by INT-CI-106 (pending) and item 4 by DOC-060-R2, so a dispatched release worker would duplicate work.

Decision
  NO CUT. v0.4.0 remains the proposed minor version, not an authorized release. This pass created no tag,
  no Release object, no version bump, no changelog edit, and mutated no service or host. The 0.4.0 bump
  already in the tree is the 2026-11-16 version-surface preparation, not this pass's write.

Existing-row handling
  RELEASE-031 is the canonical rolling readiness row; this pass appends its evidence to that row and files
  no duplicate RELEASE-* row for the same release line. The regression-arm recurrence is recorded as an
  audit event on the owning row INT-CI-106 rather than as a new row (the row's owner already holds the fix;
  its acceptance criteria cover this exact cell).

Rule-fired lines
  Releases §Readiness procedure 1 (re-fire/carry test): NOT a re-fire — first occurrence of tick
  bunker-releng-2026-12-09-10-50-40 (no prior commit or artifact names it), and the product delta is
  material, so a full census and fresh gates were owed.
  coding-hermes-releng §Evidence/census: census run from the released tag on the candidate's lineage, not a
  tip window; bucket sums reconciled to the printed total (520).
  coding-hermes-releng §CI truth is per-SHA: exact-SHA check-runs read individually; skipped jobs counted as
  skipped, never as green; a 4/6 run was refused as release-green.
  coding-hermes-releng §Closing a red the lane is permitted to fix: not exercised — the red sits on a row
  another owner holds and this lane is verify-only.

# Corrected tip disclosure — delivery 17

The tree evidence captures in this directory were taken at 04:00-04:02 EST against HEAD
`fc12c5ddb6085e2c9913421ec8d4f53253a394a8` (equal to `origin/main` after `git fetch origin main`).

Between the captures and the delivery-17 entry commit, a sibling foreman-direct writer landed two
record-only commits IN this shared checkout (the same co-writer class prior fires disclosed):

- `2bfb1902` — SURF-019 rework v2: correct work-item statuses to ledger truth (03:57:07)
- `84805e5a` — merge SURF-019 rework v2 (ledger-corrected spike) (03:57:14)

Diff verification at push time:

- `git diff --name-only 84805e5a^1..84805e5a` -> `docs/investigation/surf-019-persistent-container-spike.md`
  only (72 insertions / 50 deletions); no `.coding-hermes` path touched, so no blob fact in
  `INDEX.md` moves.
- This lane's entry commit `e5a1e901ac074e536676609f237e959e48f1a6be` has parent `84805e5a`
  (committed 04:06:58, 22 files, all record paths, 238 insertions / 0 deletions).
- Pushed `main -> main` as a plain fast-forward `84805e5a..e5a1e901`, push rc=0, then verified
  `origin/main == e5a1e901` and `rev-list --left-right --count HEAD...origin/main` = `0 0`.
- Product allowlist delta re-checked at the landed tip:
  `git diff --name-only 53399d7a0fc011174caf82d612453a602edfcbc0..e5a1e901 -- cmd internal proto go.mod
  go.sum e2e` -> empty.

The stale `HEAD fc12c5dd == origin/main` sentence inside the entry is corrected by the delta commit
that follows this receipt file, per the re-fire closeout rule (correct an unlanded draft in place;
a committed one in a NEW commit naming the wrong sentence).

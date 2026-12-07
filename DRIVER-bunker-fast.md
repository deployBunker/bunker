# DRIVER bunker fast rip (bunker board pending set) — owner green light 2026-12-07

## Mission
Rip the open rows on /home/kara/deployBunker/bunker's board. Rows are passed via
ROWS= to build-loop-rows.sh (the pending set spans many prefixes: GAP-/QA-/DF-/INT-/
DOC-/BFS-). Board rows are the authoritative spec. Priority law: P1 rows first,
then P2, then the rest — the foreman picks by boardctl order, not by file order.

## Bunker laws (BINDING)
- NO fresh-install verdict without a full battery: the 2026-12-06/07 lessons are
  MFP-042 (gateway lifecycle-guard scan-budget REFUSAL of bunker-qa.sh — never a
  skip, never reported as a pass) and MFP-061 (host spawn timeout / no-space — an
  infrastructure failure, never reported as a product defect). Any install cell that
  did not run is named as absent, with the refusal text quoted.
- Host status claims are measured: `bunker status --all` output decides which hosts
  are online. Never claim a host's availability from memory. hermes-fleet-01's
  malformed 62-char certificate pin is a CLIENT config failure — fixing it requires
  the operator-approved pin value; NEVER blind re-pin.
- Shared-network reality: status warns networking is shared (NOT tenant isolation);
  several online hosts share the host /tmp. Do not paper over this in any feature
  claim; GAP-067's containment-exposure flag exists because of exactly this.
- Live-owner co-existence: at staging time the checkout carried an UNRETRACTED
  in_progress claim (OPS-001, gateway 429 admission ceiling) with a live judge. That
  row belongs to whoever finishes it: verify landed work in the tree, never
  re-dispatch a claimed row, and NEVER commit another owner's staged claims
  (.gitreins/tasks.yaml / board dirt) with your own rows.
- Close order: gitreins judge -> FF merge -> boardctl update --status complete
  --evidence-run-id <bare-hex> --commit-hash <graded tip> -> gitreins task complete.
  REBASE BEFORE JUDGE, ALWAYS. Split board-only commits from code commits.
- Seats: workers on morph lanes (morph-kimik31 / morph-dsv41flash), foreman
  morph-kimik31; verify seats from state.db session_model_usage, never labels.
  go test on this repo is expensive — the judge's -short suite is the gate; full
  -race batteries are NOT in the per-row loop.

## Bounds
MAX_ITERS=14 (one armed pass; re-arm the SAME command per clause 6 of the loop skill).
LANES rotation: morph-kimik31@morph, morph-dsv41flash-1017@morph,
glm-5.3-flash@ollama-cloud, deepseek-v4-flash@deepseek (PAYG last).

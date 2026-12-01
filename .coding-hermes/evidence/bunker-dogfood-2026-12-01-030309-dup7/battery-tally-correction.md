# delivery-7 battery tally correction (re-counted in its own unit, from the manifest file)

Manifest: ~/.hermes/qa/evidence/bunker/qa-20261130T235022Z/manifest.json
  harness=bunker-qa.sh, evidence_rows=28, evidence_sha256=a9913be9e1d2b9ede4c13096eb168ef8287fafb47386588b08063db09b6f31e6
Target-binding row: head=be640713b57615dc1c5557d07d1d574952d42df8 (matches the tree all deliveries 5-7 cite).

Cell-level split (jq over evidence.jsonl):
  8 toolchain-bootstrap OK + 1 toolchain-bootstrap INFO
  1 fresh-install OK, 1 upgrade OK, 1 target-binding OK, 1 collect OK, 1 launch OK
  1 lint FAIL, 1 tests FAIL, 1 ci-pass FAIL, 1 chaos-corruption FAIL, 1 chaos-disconnect FAIL
  1 chaos-errorpath INFO, 1 ui-probe INFO
  1 chaos-shutdown SKIPPED, 1 docker-deploy SKIPPED
  1 ci-act UNVERIFIED, 1 chaos-resource UNVERIFIED
  1 evidence-outside-repo WARN, 1 docker_build N/A, 1 compose_config N/A
Token tally: 13 OK / 5 FAIL / 3 INFO / 2 N/A / 2 SKIPPED / 2 UNVERIFIED / 1 WARN = 28 rows.

Correction: run 37's entry (and the receipts that copied it) described the battery as
"13 OK, 5 FAIL, 2 UNVERIFIED, 2 SKIPPED, 1 WARN, 2 INFO" = 25 tokens for a 28-row manifest —
it omitted the 2 N/A cells and one INFO. The correct tally is above. Nothing else in the
battery claims changes: the FAIL/UNVERIFIED owners cited by run 37 (QA-BUNKER-127 lint
parallel-collision, QA-BUNKER-095 chaos-disconnect toolchain, chaos-corruption harness
fixture, ci-act/chaos-resource UNVERIFIED cells) stand as filed.

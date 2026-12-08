# DF-BUNKER-123: bunker-mvp capacity and destroy observation

Tick bunker-ops-2026-12-08-14-19-38; measured against origin/main 8d5a908f223247bb867adb8d044a54c13a2657b6. Row remains pending.

Read-only observation at approximately 14:25 UTC on 2026-12-08:

- `ssh -o ConnectTimeout=10 bunker-mvp "df -h / | tail -1"` returned `/dev/sda1 150G 131G 13G 92% /`. The row recorded 85% after recovery on November 22, and a prior battery requiring more than 14 GiB transient headroom. These are snapshots, not proof of a monotonic trend; 13 GiB is less than the previously recorded requirement.
- `bunker list --server bunker-mvp` displayed seven running agents: ci-e2e-01, a4253ddb, 93ff716b, fda6cd2f, 0b9e5453, df3094c2, and 656485bf. `ssh bunker-mvp "ls -d /home/bunker-* 2>/dev/null | wc -l"` returned 18 homes. Comparing the two snapshots gives 11 apparently unregistered homes; registry and filesystem were not sampled atomically.
- `ssh bunker-mvp "du -sk /home/bunker-* 2>/dev/null | sort -rn | head -40"` listed apparent unregistered home sizes totaling 32,583,248 KiB (31.07 GiB), and registered homes totaling 79,591,900 KiB (75.90 GiB). `du` errors were suppressed, so these are partial-access measurements, not a complete disk accounting. `getent passwd` found the users of all 11 apparent unregistered homes.
- `journalctl -u bunkerd --since '2026-12-05' --no-pager` filtered for the IDs showed archive-verified messages followed roughly five seconds after the rollback-anchor message by `destroy agent failed: agent not found` for 165d574f, 44f4685c, 1bdd0425 and a9f7d745; 0d40c9c5 showed the same error from the TTL reaper. The subsequent census found their homes and users present and their IDs absent from the list. These observations suggest failed teardown and merit investigation; they do not establish its internal cause or reproduce a second client destroy.
- Journal lines report size-cap pruning of the archives for the first four IDs; the listed 0d40c9c5 archive was still present when inspected. Archive contents, completeness, and alternative copies were not verified. Logs were filtered and access errors suppressed; absence of matching lines is not proof of absence.

The literal scratch-agent spawn, 10 MB write, double-destroy and post-destroy check were not performed. In-flight workload and safety on this shared, space-constrained host were not established. Nor were archive restore, per-home regenerability, a post-reclamation filesystem measurement, or the required home-removal regression guard verified. Existing journal evidence is not a substitute for these acceptance arms.

No agent, home, archive, service, or lane was modified. Do not delete homes based on registry absence or this observation; investigate ownership and recovery, prove regenerability and obtain any required authorization first. Keep DF-BUNKER-123 pending for a safe census, remediation, and the row's explicit acceptance checks.

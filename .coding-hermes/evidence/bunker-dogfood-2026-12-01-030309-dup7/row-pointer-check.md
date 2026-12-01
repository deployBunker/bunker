# delivery-7 row evidence-pointer re-derivation (HEAD 0b3d102e, origin/main == HEAD)

## DF-BUNKER-136
- Cited: `.coding-hermes/evidence/bunker-dogfood-2026-12-01-030309/INDEX.md` "arms 1-2".
- INDEX.md present at HEAD (git cat-file -e OK; dir has 32 files).
- "arms 1-2" resolves to `arms/01-operator-create.{out,err}` and `arms/02-operator-connect-refusal.{out,err}` — present. POINTER OK.

## DF-BUNKER-137
- Cited: "evidence: .coding-hermes/evidence/bunker-dogfood-2026-12-01-030309" plus "arm audit-operator-window.txt in the evidence dir".
- `arms/audit-operator-window.txt` is NOT in the committed tree (checked: missing). DEAD POINTER.
- The evidence exists under numbered names:
  - `arms/17-master-audit-operator-window.out` — 2 lines matching GetSpawnProgress.
  - `arms/22-audit-operator-window-extract.txt` — the exact record the row quotes: `2026-12-01T03:17:29.840690081Z op:df-op-1201 GetSpawnProgress permission_denied` immediately before `2026-12-01T03:17:36.875581946Z op:df-op-1201a SpawnAgent ok`.
- Verdict: row premise verbatim-confirmed; citation filename wrong. RECORD DEFECT for the owning foreman: point the row's evidence citation at `arms/17-master-audit-operator-window.out` and/or `arms/22-audit-operator-window-extract.txt`. Row text left as filed (records-only fire; no board-state writes permitted this tick).

## DF-BUNKER-138
- Cited: the delivery-1 evidence dir only. Present (32 files). POINTER OK.
- Unreachable-host arm evidence (delivery 2) also present in `...-030309-dup2/`.

## Source anchors (re-grepped at HEAD 0b3d102e)
- internal/auth/rbac.go:56 agentLifecycleProcedures, :76 adminOnlyProcedures, :97 fallback denial string — match.
- GetSpawnProgress in internal/auth/rbac.go: 0 hits — matches the row premise (not classified).
- internal/cli/status.go:156 statusDialTimeout = 5 * time.Second — match.
- internal/cli/list.go:31 listDialTimeout = 3 * time.Second — match.
- README.md:492 `#### Operators and RBAC (GAP-130)` — match.

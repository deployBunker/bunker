#!/bin/bash
# QA-BUNKER-118 — regression test: the mandatory lint cell must detect a ruff
# gate declared OUTSIDE pyproject.toml — in .github/workflows (a run step
# invoking `ruff check`/`ruff format`), in requirements*.txt, or in a
# ruff.toml/.ruff.toml config — and the harness must provision ruff itself
# (QA-ASCE-11 installer pattern) when it is the installer.
#
# The defect this pins: the ladder armed ruff only when pyproject.toml existed
# AND ruff was already on PATH, so such a repo graded
#   N/A "no supported lint trigger"
# and no linter ever ran.
#
# Shape follows test_bunker_qa_requirements_arm.sh: fixture repos under a
# scratch dir and the REAL battery surfaces extracted from bunker-qa.sh's
# single `cat <<EOF` fence (unescaped), then sourced with `cell` stubbed.
# `pass=N fail=M` line, non-zero exit on any failure.
set -uo pipefail

HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bunker-qa.sh}"
[ -f "$HARNESS" ] || { echo "FAIL: harness not found at $HARNESS"; exit 1; }

pass=0; fail=0
check() { # <desc> <expected> <actual>
  if [ "$2" = "$3" ]; then echo "  ok   $1 -> $3"; pass=$((pass+1))
  else echo "  FAIL $1: expected [$2] got [$3]"; fail=$((fail+1)); fi
}
check_contains() { # <desc> <needle> <haystack>
  case "$3" in
    *"$2"*) echo "  ok   $1 -> contains [$2]"; pass=$((pass+1)) ;;
    *) echo "  FAIL $1: [$3] does not contain [$2]"; fail=$((fail+1)) ;;
  esac
}

TMPD=$(mktemp -d "${TMPDIR:-/tmp}/qa_bunker_118.XXXXXX")
trap 'rm -rf "$TMPD"' EXIT

# ── extract the REAL surfaces from the generated battery fence ──────────────
awk '/^  cat <<EOF$/{i=1;next} i&&/^EOF$/{exit} i{print}' "$HARNESS" \
  | sed -e 's/\\\$/$/g' -e 's/\\`/`/g' > "$TMPD/battery.sh"
grep -q '^qa_declares_ruff_gate() {' "$TMPD/battery.sh" \
  || { echo "FAIL: qa_declares_ruff_gate not found in the battery fence of $HARNESS"; exit 1; }

awk '/^qa_declares_ruff_gate\(\) \{/{f=1} f{print} f&&/^\}$/{exit}' "$TMPD/battery.sh" > "$TMPD/gate.sh"
# the bootstrap block: QA_RUFF_V= .. the `fi` closing the outer provisioning if
awk '/^QA_RUFF_V=/{f=1} f&&/^if qa_declares_ruff_gate && ! command -v ruff/{d=1} f{print} d&&/^fi$/{exit}' "$TMPD/battery.sh" > "$TMPD/bootstrap.sh"
grep -q 'command -v ruff' "$TMPD/bootstrap.sh" || { echo "FAIL: ruff bootstrap block not extracted"; exit 1; }
# the detection ladder: LINT_CMD="" .. its closing fi
awk '/^LINT_CMD=""$/{f=1} f{print} f&&/^fi$/{exit}' "$TMPD/battery.sh" > "$TMPD/detect.sh"
grep -q 'qa_declares_ruff_gate' "$TMPD/detect.sh" || { echo "FAIL: ruff ladder arm not extracted"; exit 1; }
# the cell-emitting block: if [ -n "$LINT_CMD" ] .. the fi after the N/A cell
awk '/^if \[ -n "\$LINT_CMD" \]; then$/{f=1} f{print} f&&/cell lint N\/A/{n=1} f&&n&&/^fi$/{exit}' "$TMPD/battery.sh" > "$TMPD/emit.sh"
grep -q 'no supported lint trigger' "$TMPD/emit.sh" || { echo "FAIL: lint emit block not extracted"; exit 1; }

# probe wrapper: stubs + gate + bootstrap + ladder + emit, in battery order
cat > "$TMPD/harness.sh" <<STUBS
LOGD="$TMPD/logs"; mkdir -p "\$LOGD"
QA_GOLANGCI_V="0"
qa_lint_skipped_declared_golangci() { return 1; }
qa_golangci_lint_detail() { printf 'golangci rc=%s' "\$2"; }
fail_detail() { local rc="\$1" log="\$2"; shift 2; printf 'rc=%s last: %s' "\$rc" "\$* \$(tail -1 "\$log" 2>/dev/null | tr '\n' ' ')"; }
cell() { printf 'CELL %s|%s|%s\n' "\$1" "\$2" "\$3"; }
STUBS
cat "$TMPD/gate.sh" "$TMPD/bootstrap.sh" "$TMPD/detect.sh" >> "$TMPD/harness.sh"
printf 'printf "SELECTED=%%s\\n" "$LINT_CMD"\n' >> "$TMPD/harness.sh"
cat "$TMPD/emit.sh" >> "$TMPD/harness.sh"

run_lint() { # <repo> <path> — prints SELECTED=… and CELL lines, hermetic HOME
  ( cd "$1" && HOME="${3:-$TMPD/hermetic-home}" PATH="$2" bash "$TMPD/harness.sh" )
}

# ── fixtures ----------------------------------------------------------------
mk() { mkdir -p "$TMPD/repos/$1"; printf '%s' "$TMPD/repos/$1"; }
mk_workflow() { # <repo> — CI workflow whose run line invokes ruff check .
  mkdir -p "$1/.github/workflows"
  printf 'name: ci\non: [push]\njobs:\n  lint:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v4\n      - run: ruff check .\n' > "$1/.github/workflows/ci.yml"
}

# THE defect case: requirements.txt + CI-declared ruff gate, NOTHING else.
CI_RUFF=$(mk ci_ruff);      printf 'ruff==0.17.7\n' > "$CI_RUFF/requirements.txt";   mk_workflow "$CI_RUFF"
RUFF_TOML=$(mk ruff_toml);  printf 'line-length = 99\n' > "$RUFF_TOML/ruff.toml"
DOT_RUFF=$(mk dot_ruff);    printf 'line-length = 99\n' > "$DOT_RUFF/.ruff.toml"
REQ_RUFF=$(mk req_ruff);    printf 'ruff>=0.5\n' > "$REQ_RUFF/requirements.txt"
REQ_NO_RUFF=$(mk req_noruff); printf 'flask==3.0.0\n' > "$REQ_NO_RUFF/requirements.txt"
BARE=$(mk bare)
PYPROJECT_RUFF=$(mk pyproject_ruff); printf '[tool.ruff]\nline-length = 99\n' > "$PYPROJECT_RUFF/pyproject.toml"
GO_REPO=$(mk go_repo); printf 'module example.com/fixture\n\ngo 1.21\n' > "$GO_REPO/go.mod"; printf 'package main\n\nfunc main() {}\n' > "$GO_REPO/main.go"
GO_NOFILES=$(mk go_nofiles); printf 'module example.com/fixture\n\ngo 1.21\n' > "$GO_NOFILES/go.mod"

# stub ruff binaries: a passing one, a failing one
STUB_OK="$TMPD/bin-ok";   mkdir -p "$STUB_OK";   printf '#!/bin/sh\nexit 0\n' > "$STUB_OK/ruff";   chmod +x "$STUB_OK/ruff"
STUB_FAIL="$TMPD/bin-fail"; mkdir -p "$STUB_FAIL"; printf '#!/bin/sh\necho "F401 unused import" >&2\nexit 1\n' > "$STUB_FAIL/ruff"; chmod +x "$STUB_FAIL/ruff"
NO_RUFF_PATH="/usr/bin:/bin"

HERMETIC_HOME="$TMPD/hermetic-home"; mkdir -p "$HERMETIC_HOME"

# ── 1 · THE FIX: CI-declared ruff gate selects the ruff runner and grades ──
out=$(run_lint "$CI_RUFF" "$STUB_OK:$NO_RUFF_PATH")
check_contains "CI-declared ruff: runner selected"       "SELECTED=ruff check ." "$out"
check_contains "CI-declared ruff: lint cell grades OK"   "CELL lint|OK|ruff check . (rc=0)" "$out"
out=$(run_lint "$CI_RUFF" "$STUB_FAIL:$NO_RUFF_PATH")
check_contains "CI-declared ruff violation: lint cell grades FAIL" "CELL lint|FAIL|" "$out"
check_contains "…FAIL names the runner"                  "ruff check ." "$(printf '%s\n' "$out" | grep '^CELL lint|FAIL|')"

# ── 2 · the other new declaration arms --------------------------------------
for f in "$RUFF_TOML" "$DOT_RUFF" "$REQ_RUFF"; do
  out=$(run_lint "$f" "$STUB_OK:$NO_RUFF_PATH")
  check_contains "$(basename "$f"): runner selected" "SELECTED=ruff check ." "$out"
  check_contains "$(basename "$f"): lint cell grades OK" "CELL lint|OK|" "$out"
done
# pyproject-only ruff on PATH keeps its legacy arm (regression guard)
out=$(run_lint "$PYPROJECT_RUFF" "$STUB_OK:$NO_RUFF_PATH")
check_contains "pyproject [tool.ruff] + ruff on PATH: legacy arm intact" "SELECTED=ruff check ." "$out"

# ── 3 · over-trigger guards: no ruff declaration ⇒ NOT the ruff arm ────────
out=$(run_lint "$REQ_NO_RUFF" "$STUB_OK:$NO_RUFF_PATH")
check "requirements.txt without ruff: no invented lint runner" "" "$(printf '%s\n' "$out" | sed -n 's/^SELECTED=//p')"
check_contains "…still grades N/A no supported lint trigger" "CELL lint|N/A|no supported lint trigger" "$out"
out=$(run_lint "$BARE" "$STUB_OK:$NO_RUFF_PATH")
check_contains "bare repo: still grades N/A" "CELL lint|N/A|no supported lint trigger" "$out"

# ── 4 · Go regression: a Go repo is NEVER hijacked into the ruff arm ───────
out=$(run_lint "$GO_REPO" "$STUB_OK:$NO_RUFF_PATH")
check_contains "go.mod + .go files: still go vet, not ruff" "SELECTED=go vet ./..." "$out"
check_not=$(printf '%s\n' "$out" | grep -c 'SELECTED=ruff' || true)
check "go repo: ruff arm never fires" "0" "$check_not"
out=$(run_lint "$GO_NOFILES" "$STUB_OK:$NO_RUFF_PATH")
check_contains "go.mod with no .go files: still N/A no supported lint trigger" "CELL lint|N/A|no supported lint trigger" "$out"

# ── 5 · the harness IS the installer (QA-ASCE-11 pattern, exercised offline) ─
# A stub `curl` serves a real gzipped tarball laid out exactly like the pinned
# astral-sh release (ruff-x86_64-unknown-linux-gnu/ruff), so the bootstrap's
# download→tar→mv→chmod pipeline runs END-TO-END without the network.
FAKE_REL="$TMPD/fake-release"; mkdir -p "$FAKE_REL/ruff-x86_64-unknown-linux-gnu"
printf '#!/bin/sh\nexit 0\n' > "$FAKE_REL/ruff-x86_64-unknown-linux-gnu/ruff"; chmod +x "$FAKE_REL/ruff-x86_64-unknown-linux-gnu/ruff"
tar -C "$FAKE_REL" -czf "$FAKE_REL/ruff-x86_64-unknown-linux-gnu.tar.gz" ruff-x86_64-unknown-linux-gnu
FAKE_CURL="$TMPD/bin-curl"; mkdir -p "$FAKE_CURL"
cat > "$FAKE_CURL/curl" <<CURLSTUB
#!/bin/sh
# curl -sL -o <out> <url> — copy the prepared tarball over the output path
out=""; while [ \$# -gt 0 ]; do case "\$1" in -o) out="\$2"; shift 2;; *) shift;; esac; done
[ -n "\$out" ] && cp "$FAKE_REL/ruff-x86_64-unknown-linux-gnu.tar.gz" "\$out"
CURLSTUB
chmod +x "$FAKE_CURL/curl"
INST_HOME="$TMPD/inst-home"; mkdir -p "$INST_HOME"
out=$(run_lint "$CI_RUFF" "$FAKE_CURL:$NO_RUFF_PATH" "$INST_HOME")
check_contains "bootstrap installs ruff when ruff is absent" "CELL toolchain-bootstrap|OK|ruff v" "$out"
check_contains "…install cell names the QA-BUNKER-118 bootstrap" "QA-BUNKER-118" "$out"
check "…ruff binary landed at \$HOME/tools/bin/ruff, executable" ok \
  "$([ -x "$INST_HOME/tools/bin/ruff" ] && echo ok || echo missing)"
check_contains "…and the lint cell then RAN it" "CELL lint|OK|ruff check . (rc=0)" "$out"
# reuse run: ruff NOT on PATH but ~/tools/bin/ruff exists -> the INFO reuse cell
out=$(run_lint "$CI_RUFF" "$FAKE_CURL:$NO_RUFF_PATH" "$INST_HOME")
check_contains "…a kept agent REUSES the earlier install (no re-download)" \
  "CELL toolchain-bootstrap|INFO|ruff v" "$out"

# ── 6 · drift guards on the source ------------------------------------------
check "ladder arm carries a QA-BUNKER-118 comment" ok \
  "$([ "$(grep -c 'QA-BUNKER-118' "$HARNESS")" -ge 1 ] && echo ok || echo missing)"
check "bootstrap uses the astral-sh release installer (QA-ASCE-11 pattern)" ok \
  "$(grep -qF 'https://github.com/astral-sh/ruff/releases/download/' "$HARNESS" && echo ok || echo missing)"
check "bootstrap installs into ~/tools/bin (no new package manager)" ok \
  "$(grep -qF 'mv ~/tools/ruff-x86_64-unknown-linux-gnu/ruff ~/tools/bin/ruff' "$HARNESS" && echo ok || echo missing)"
RUFF_ARM=$(grep -n 'elif qa_declares_ruff_gate; then LINT_CMD="ruff check ."' "$HARNESS" | cut -d: -f1 | head -1)
GO_ARM=$(grep -n "LINT_CMD=\"go vet ./...\"" "$HARNESS" | cut -d: -f1 | head -1)
if [ -n "$RUFF_ARM" ] && [ -n "$GO_ARM" ] && [ "$RUFF_ARM" -lt "$GO_ARM" ]; then
  check "ruff arm sits BEFORE the Go arm in the ladder" ok ok
else
  check "ruff arm sits BEFORE the Go arm in the ladder" ok "MISSING (ruff=${RUFF_ARM:-none} go=${GO_ARM:-none})"
fi

echo
echo "pass=$pass fail=$fail"
[ "$fail" -eq 0 ]

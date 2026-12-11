#!/bin/bash
# Exercise the actual generated bootstrap and lint cell with controlled tools.
set -eu
ROOT=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d "${TMPDIR:?}/qa126.XXXXXX")
trap 'rm -rf "$T"' EXIT
awk '/^  cat <<EOF$/{i=1;next} i&&/^EOF$/{exit} i{print}' "$ROOT/bunker-qa.sh" | sed -e 's/\\\$/$/g' -e 's/\\`/`/g' > "$T/battery"
awk '/^ver_pad3\(\)/{f=1} f{print} f&&/^\}$/{n++; if(n==2)exit}' "$T/battery" > "$T/version"
awk '/^QA_GOLANGCI_V=/{f=1} f{print} f&&/^# ─── QA-BUNKER-118/{exit}' "$T/battery" > "$T/bootstrap"
awk '/^fail_detail\(\)/{f=1} f{print} f&&/^qa_golangci_lint_detail\(\)/{d=1} f&&d&&/^\}$/{exit}' "$T/battery" > "$T/detail"
awk '/^qa_lint_skipped_declared_golangci\(\)/{f=1} f{print} f&&/^\}$/{exit}' "$T/battery" > "$T/skip"
awk '/^if \[ -n "\$LINT_CMD" \]; then$/{f=1} f{print} f&&/cell lint N\/A/{n=1} f&&n&&/^fi$/{exit}' "$T/battery" > "$T/emit"
mkdir -p "$T/home/tools/bin" "$T/bin" "$T/repo" "$T/logs"
touch "$T/repo/.golangci.yml"
cat > "$T/bin/go" <<'EOF'
#!/bin/bash
if [ "$1" = version ]; then echo 'go version go1.27.4 linux/amd64'; exit; fi
[ "${BUILD_FAIL:-0}" = 0 ] || exit 1
cp "$NEW_LINTER" "$GOBIN/golangci-lint"
EOF
cat > "$T/linter" <<'EOF'
#!/bin/bash
if [ "$1" = version ]; then echo "golangci-lint has version 2.12.2 built with go${BUILT:-1.27.4}"; exit; fi
[ "${LINT_RC:-0}" != 1 ] || echo 'main.go:1:2: finding (errcheck)'
exit "${LINT_RC:-0}"
EOF
chmod +x "$T/bin/go" "$T/linter"
cp "$T/linter" "$T/home/tools/bin/golangci-lint"
export HOME="$T/home" PATH="$T/bin:$T/home/tools/bin:/usr/bin:/bin" NEW_LINTER="$T/linter" LOGD="$T/logs"
cd "$T/repo"
cell() { printf 'CELL %s|%s|%s\n' "$1" "$2" "$3"; }
. "$T/skip"
printf 'golangci-lint not installed, skipping\n' > "$T/skipped.log"
qa_lint_skipped_declared_golangci 'make lint' "$PWD" "$T/skipped.log"
printf 'main.go:1:2: finding (errcheck)\n' > "$T/findings.log"
if qa_lint_skipped_declared_golangci 'golangci-lint run' "$PWD" "$T/findings.log"; then
  echo 'findings incorrectly classified as missing linter'; exit 1
fi
. "$T/version"
# Old prebuilt is rejected; rebuild must be attempted and then rechecked.
export BUILT=1.26.0 BUILD_FAIL=1
out=$(. "$T/bootstrap")
case "$out" in *'incompatible golangci-lint'* ) ;; *) echo "missing incompatible refusal: $out"; exit 1;; esac
# Simulate the compiler producing a compatible binary on the build path.
cat > "$T/bin/go" <<'EOF'
#!/bin/bash
if [ "$1" = version ]; then echo 'go version go1.27.4 linux/amd64'; exit; fi
sed 's/${BUILT:-1.27.4}/1.27.4/' "$NEW_LINTER" > "$GOBIN/golangci-lint"
chmod +x "$GOBIN/golangci-lint"
EOF
unset BUILD_FAIL
. "$T/bootstrap"
[ "$QA_GOLANGCI_READY" = 1 ] && [ "$QA_LINT_BUILT" = 1.27.4 ]
. "$T/detail"
LINT_CMD='golangci-lint run'
for rc in 0 1 2; do
  export LINT_RC=$rc
  out=$(. "$T/emit")
  case "$rc:$out" in
    0:*'CELL lint|OK|'*'go 1.27.4 / golangci-lint v2.12.2 built with go1.27.4'*) ;;
    1:*'CELL lint|FAIL|'*'main.go:1:2: finding'*) ;;
    2:*'CELL lint|UNVERIFIED|'*'rc=2'*) ;;
    *) echo "incorrect rc=$rc: $out"; exit 1;;
  esac
done
QA_GOLANGCI_READY=0
out=$(. "$T/emit")
case "$out" in *'CELL lint|UNVERIFIED|'*'lint was not run'*) ;; *) echo "missing fail-closed cell: $out"; exit 1;; esac
echo 'QA-BUNKER-126 compatibility and lint verdict arms passed'

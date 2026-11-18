#!/bin/bash
# QA-BUNKER-117 — regression test: a requirements.txt-only Python repo gets a
# REAL install leg (venv + `pip install -r`) that fails CLOSED, and its detected
# native runner runs the suite through that venv's interpreter.
#
# The defect this pins: the detection ladder had NO requirements.txt arm, so such
# a repo fell to `echo no-standard-install-path`, fresh-install graded OK with
# ZERO deps installed, and every suite leg died 'No module named pytest' against
# the system interpreter.
#
# Shape follows test_bunker_qa_pytestini_arm.sh: tiny fixture repos under a
# scratch dir, the REAL detection surface (`bunker-qa.sh __detect-cmds`), and a
# `pass=N fail=M` line with a non-zero exit on any failure. The install command
# is additionally EXECUTED in a scratch $HOME (its ~/tools/venv is redirected
# there) so fail-closed rc propagation is proven, not asserted from source.
set -uo pipefail

HARNESS="${BUNKER_QA_SH:-$(cd "$(dirname "$0")" && pwd)/bunker-qa.sh}"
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
check_not_contains() { # <desc> <needle> <haystack>
  case "$3" in
    *"$2"*) echo "  FAIL $1: [$3] unexpectedly contains [$2]"; fail=$((fail+1)) ;;
    *) echo "  ok   $1 -> no [$2]"; pass=$((pass+1)) ;;
  esac
}

TMPD=$(mktemp -d "${TMPDIR:-/tmp}/qa_bunker_117.XXXXXX")
trap 'rm -rf "$TMPD"' EXIT

# Expected strings — the contract this arm ships to the agent.
REQ_INSTALL='{ [ -x ~/tools/venv/bin/python ] || python3 -m venv ~/tools/venv; } && ~/tools/venv/bin/python -m pip install -r requirements.txt'
# shellcheck disable=SC2088  # intentional: the contract carries a literal ~ (agent-relative)
REQ_NATIVE='~/tools/venv/bin/python -m pytest -q'
NO_INSTALL='echo no-standard-install-path'

# detect_field <repo> <DETECT_FIELD> [home] [path]
# Runs the REAL detection surface with a pinned HOME/PATH and the operator
# escape hatches cleared, so ambient state cannot mask a ladder change.
detect_field() {
  local repo="$1" field="$2" home="${3:-$HOME}" path="${4:-$PATH}"
  env -u BUNKER_QA_INSTALL_CMD -u BUNKER_QA_NATIVE_CMD \
      HOME="$home" PATH="$path" \
      "$HARNESS" __detect-cmds "$repo" test-agent-0000 2>/dev/null \
    | sed -n "s/^${field}=//p" | head -1
}

# --- fixtures --------------------------------------------------------------
mk() { mkdir -p "$TMPD/$1"; printf '%s' "$TMPD/$1"; }

REQ_ONLY=$(mk req_only);        printf 'flask==3.0.0\n' > "$REQ_ONLY/requirements.txt"
NO_MANIFEST=$(mk no_manifest)
REQ_PYTESTINI=$(mk req_pytestini); printf 'flask==3.0.0\n' > "$REQ_PYTESTINI/requirements.txt"; printf '[pytest]\n' > "$REQ_PYTESTINI/pytest.ini"
REQ_CONFTEST=$(mk req_conftest);   printf 'flask==3.0.0\n' > "$REQ_CONFTEST/requirements.txt";  printf 'import pytest\n' > "$REQ_CONFTEST/conftest.py"
REQ_PYPROJECT=$(mk req_pyproject); printf '[project]\nname = "x"\nversion = "0.1.0"\n' > "$REQ_PYPROJECT/pyproject.toml"; printf 'flask==3.0.0\n' > "$REQ_PYPROJECT/requirements.txt"
REQ_MAKE=$(mk req_make);           printf 'build:\n\t@echo build\n' > "$REQ_MAKE/Makefile"; printf 'flask==3.0.0\n' > "$REQ_MAKE/requirements.txt"

# A HOME without ~/tools/venv (proves detection does not consult THIS host's venv)
NOHOME="$TMPD/nohome"; mkdir -p "$NOHOME"

# --- 1 · the install arm ---------------------------------------------------
got=$(detect_field "$REQ_ONLY" DETECT_INSTALL "$NOHOME")
check "requirements.txt-only repo: real install leg" "$REQ_INSTALL" "$got"
check_not_contains "install leg is not the vacuous fallback" "$NO_INSTALL" "$got"
check_contains "install leg creates/starts the venv" "python3 -m venv ~/tools/venv" "$got"
# shellcheck disable=SC2088  # literal ~ on purpose (agent-relative path)
check_contains "install leg runs pip install -r requirements.txt" "~/tools/venv/bin/python -m pip install -r requirements.txt" "$got"
check_not_contains "install leg has no silent fallback (|| true)" "|| true" "$got"
check_not_contains "install leg is agent-relative, not this host's home" "$HOME/tools/venv" "$got"

# --- 2 · native runner goes through the venv interpreter -------------------
got=$(detect_field "$REQ_PYTESTINI" DETECT_NATIVE "$NOHOME")
check "requirements.txt + pytest.ini: suite runs in the venv" "$REQ_NATIVE" "$got"
check_not_contains "…never the system interpreter" "python3 -m pytest" "$got"
got=$(detect_field "$REQ_CONFTEST" DETECT_NATIVE "$NOHOME")
check "requirements.txt + conftest.py: suite runs in the venv" "$REQ_NATIVE" "$got"
# A PATH that HAS pytest must not change the answer either (the venv is the point)
got=$(detect_field "$REQ_PYTESTINI" DETECT_NATIVE "$NOHOME" "/usr/bin:/bin")
check "…even when PATH carries a pytest" "$REQ_NATIVE" "$got"

# --- 3 · no requirements.txt ⇒ NOTHING changes ----------------------------
got=$(detect_field "$NO_MANIFEST" DETECT_INSTALL "$NOHOME")
check "no-manifest repo: still no-standard-install-path" "$NO_INSTALL" "$got"
got=$(detect_field "$NO_MANIFEST" DETECT_NATIVE "$NOHOME")
check "no-manifest repo: still no-test-path" "echo no-test-path" "$got"
# The two legacy pytest.ini arms (QA-BUNKER-24) stay byte-identical: no
# requirements.txt means the new arm cannot be reached, and the source still
# carries the same $HOME-venv / python3 selection.
check "pytest.ini arm w/o requirements.txt: legacy venv selection untouched" ok \
  "$(grep -qF 'native_cmd="$HOME/tools/venv/bin/pytest -x -q"' "$HARNESS" && echo ok || echo missing)"
check "pytest.ini arm w/o requirements.txt: legacy python3 selection untouched" ok \
  "$(grep -qF 'native_cmd="python3 -m pytest -q"' "$HARNESS" && echo ok || echo missing)"
# The new venv-explicit arm must require a pytest marker: a requirements.txt
# repo with no marker keeps the honest "no suite detected" answer.
got=$(detect_field "$REQ_ONLY" DETECT_NATIVE "$NOHOME")
check "requirements.txt without a pytest marker: no invented suite" "echo no-test-path" "$got"

# --- 4 · ladder precedence: an existing install story still wins ----------
got=$(detect_field "$REQ_PYPROJECT" DETECT_INSTALL "$NOHOME")
check_contains "requirements.txt + pyproject.toml: pyproject arm wins" "pip install -e ." "$got"
got=$(detect_field "$REQ_MAKE" DETECT_INSTALL "$NOHOME")
check "requirements.txt + Makefile: make arm wins" "make build" "$got"

# --- 5 · drift guards on the source itself ---------------------------------
check "install arm carries a QA-BUNKER-117 comment" ok \
  "$([ "$(grep -c 'QA-BUNKER-117' "$HARNESS")" -ge 1 ] && echo ok || echo missing)"
REQ_LINE=$(grep -nF 'elif [ -f "$repo/requirements.txt" ]; then' "$HARNESS" | head -1 | cut -d: -f1)
MAKE_LINE=$(grep -nF 'elif [ -f "$repo/Makefile" ]; then' "$HARNESS" | head -1 | cut -d: -f1)
if [ -n "$REQ_LINE" ] && [ -n "$MAKE_LINE" ] && [ "$REQ_LINE" -gt "$MAKE_LINE" ]; then
  check "install arm sits LAST in the ladder (after the Makefile arm)" ok ok
else
  check "install arm sits LAST in the ladder (after the Makefile arm)" ok "MISSING (req=${REQ_LINE:-none} make=${MAKE_LINE:-none})"
fi
# The agent-side venv bootstrap and the pytest top-up must arm for
# requirements.txt too, else the runner the native arm names is never installed.
check "agent-side venv bootstrap arms for requirements.txt" ok \
  "$(grep -qF 'if { [ -f pyproject.toml ] || [ -f requirements.txt ]; }' "$HARNESS" && echo ok || echo missing)"
check "agent-side pytest top-up arms for requirements.txt" ok \
  "$(grep -qF '[ -f conftest.py ] || [ -f requirements.txt ]' "$HARNESS" && echo ok || echo missing)"

# --- 6 · the install command really runs, and its rc really propagates ----
# Scratch HOME redirects ~/tools/venv; a logging python3 wrapper proves the venv
# is created on the FIRST run and skipped afterwards (idempotent, like the
# toolchain bootstrap). `pip` as the only requirement is already satisfied in any
# fresh venv, so it proves pip RAN without needing the network for a download.
REAL_PY=$(command -v python3)
WRAP="$TMPD/wrap"; mkdir -p "$WRAP"
cat > "$WRAP/python3" <<EOF
#!/bin/sh
echo "\$*" >> "$TMPD/venv-calls.log"
exec "$REAL_PY" "\$@"
EOF
chmod +x "$WRAP/python3"
CALLS="$TMPD/venv-calls.log"; : > "$CALLS"

run_install() { # <repo> <home> — execute the DETECTED install command, pinned HOME
  local repo="$1" home="$2" cmd
  cmd=$(detect_field "$repo" DETECT_INSTALL "$home")
  ( cd "$repo" && HOME="$home" PATH="$WRAP:/usr/bin:/bin" eval "$cmd" )
}

OK_REPO=$(mk exec_ok); printf 'pip\n' > "$OK_REPO/requirements.txt"
OK_HOME="$TMPD/exec_ok_home"; mkdir -p "$OK_HOME"

run_install "$OK_REPO" "$OK_HOME" > "$TMPD/exec_ok1.log" 2>&1
check "install leg rc=0 on a satisfiable requirements.txt" 0 "$?"
check "…first run created the venv interpreter" ok \
  "$([ -x "$OK_HOME/tools/venv/bin/python" ] && echo ok || echo missing)"
check "…first run invoked python3 -m venv exactly once" 1 "$(grep -c 'venv' "$CALLS")"
check_contains "…first run's pip really installed the requirements" "Requirement already satisfied: pip" \
  "$(cat "$TMPD/exec_ok1.log")"

run_install "$OK_REPO" "$OK_HOME" > "$TMPD/exec_ok2.log" 2>&1
check "install leg rc=0 again (idempotent re-run)" 0 "$?"
check "…second run SKIPPED venv creation (still 1 invocation)" 1 "$(grep -c 'venv' "$CALLS")"
check_contains "…second run still ran pip install -r" "Requirement already satisfied: pip" \
  "$(cat "$TMPD/exec_ok2.log")"

BAD_REPO=$(mk exec_fail); printf '=== not a valid requirement (((\n' > "$BAD_REPO/requirements.txt"
BAD_HOME="$TMPD/exec_fail_home"; mkdir -p "$BAD_HOME"
BAD_CMD=$(detect_field "$BAD_REPO" DETECT_INSTALL "$BAD_HOME")
( cd "$BAD_REPO" && HOME="$BAD_HOME" PATH="$WRAP:/usr/bin:/bin" eval "$BAD_CMD" ) \
  > "$TMPD/exec_fail.log" 2>&1
BAD_RC=$?
if [ "$BAD_RC" -ne 0 ]; then
  check "pip failure propagates (fail-closed, rc=$BAD_RC)" ok ok
else
  check "pip failure propagates (fail-closed, rc=$BAD_RC)" ok "GRADED OK ON A BROKEN INSTALL"
fi
check_contains "…and the failure names the requirement" "not a valid requirement" \
  "$(cat "$TMPD/exec_fail.log")"
check "…broken install still created the venv (the leg really ran)" ok \
  "$([ -x "$BAD_HOME/tools/venv/bin/python" ] && echo ok || echo missing)"

echo
echo "pass=$pass fail=$fail"
[ "$fail" -eq 0 ]

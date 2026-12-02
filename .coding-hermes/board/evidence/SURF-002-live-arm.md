# SURF-002 — live arm record (socket transport + lifecycle)

ch:trace row=SURF-002 spec=docs/integration.md#socket-lifecycle wave=.coding-hermes/waves/bunker-foreman-2026-12-02-04-22-34.json#arms[0] test=internal/cli/surface_units_test.go::TestSurfaceLifecycleIsSystemdSocketActivation doc=systemd/user/toolsd.socket evidence=.coding-hermes/board/evidence/SURF-002-e2e-bunker-mvp-2026-12-02.log witness=http://127.0.0.1:28081 verdict=0283a34a commit=f97024709b8d1551b51483050e04d324005d557f memory=/handoff/bunker/foreman/2026-12-02T0640Z

Row: SURF-002 — "[P1] Socket transport + lifecycle: agent-local 0700 unix socket, and the
lifecycle must NOT be an SSH login hook".

Repo side landed earlier at f3ba0361 ("feat: SURF-002 socket lifecycle — agent-user units
in-tree, 0700 runtime-dir proof, no login hook"). This record closes the LIVE arm, which was
the only arm still open when tick bunker-foreman-2026-12-02-04-22-34 picked the block up.

## Acceptance arm, quoted

AC1 — units in tree (`git ls-files '*.socket' '*.service'`, count was 0 before SURF-002):

    systemd/user/toolsd.socket
    systemd/user/toolsd@.service

AC2 — `bunker cp --help` exits 0 with the socket lifecycle installed, and the battery on
bunker-mvp ends VERIFY-PASS:

    /opt/bunker/bunker cp --help      => rc=0
    /opt/bunker/bunker deploy --help  => rc=0
    /opt/bunker/bunker exec --help    => rc=0

AC3 — no SSH login-hook lifecycle was added (`git grep -l 'ForceCommand' -- ':!*.md' ':!*.html'`):

    internal/server/service.go         (code)
    internal/server/gap075_test.go     (code)
    .coding-hermes/board/tasks.jsonl   (board bookkeeping)
    .gitreins/tasks.yaml               (registry bookkeeping)
    (this wave manifest)               (tick bookkeeping)

Only the two code files are implementation; the rest are board/registry metadata.

## The battery run (host + build under test)

Host            : bunker-mvp (tailscale 100.115.67.116), 8 cores, 48G free
Checkout        : /opt/bunker at origin/main d4c23ec3a6a25c57a3bb97d9e0698012f604e228
Build           : made on the host (go1.26.11), `--bin-report` => "verdict: MATCH"
Battery mode    : BUNKERD_COEXIST=1, own daemon on :28081/:29091
Production daemon: systemd bunkerd, MainPID 3648637, up since 2026-11-14, NRestarts=0 —
                   never restarted, never swept by this run
Result          : RESULTS SUMMARY  Pass: 124  Fail: 0  Notes: 3
                  "STATUS: ALL CORE TESTS PASS"
                  "VERIFY-PASS (host: bunker-mvp)"  exit 0
Nested suite    : regression-tests.sh inside section 12 => PASS 37 / FAIL 0 (exit 0)
Exec path       : section 6 cells pass, including "exec whoami returns agent user"
Transcript      : .coding-hermes/board/evidence/SURF-002-e2e-bunker-mvp-2026-12-02.log
                  sha256 3aa6c553b9461187d0d5bcbbf333bd3e205e6c4d885bb2b389d119c65d3b2734

First attempt was refused by the battery's own port preflight (rc=42): :29091 was held by a
concurrent GitHub Actions job of this repo's self-hosted runner (run 46802735562, job
"regression", pid 4090162). It was not killed; the run was re-issued after that job finished.

## Note on scoring

The GitReins judge for SURF-002 initially FAILed a single process conjunct: the feature commit
f3ba0361 carries no `ch:trace row=SURF-002` trailer. That trailer is added here, in the tick
that closed the live arm, rather than by rewriting published history.

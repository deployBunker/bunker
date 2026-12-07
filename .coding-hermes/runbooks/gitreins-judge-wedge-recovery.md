# GitReins judge wedge recovery — tier-2 poller self-match

Owning row: INT-CI-087. Upstream fix: `_neutralize_pgrep_selfmatch` in
`engine/evaluator.py` (gitreins commits d8b50155 + faafb0fd), live in the
installed 0.23.0 pipx build; verified on the installed build 2026-11-29 and
re-verified 2026-12-03 (two judges wrote verdicts with no self-match signature).

## Symptom

`gitreins judge <ID>` never finishes. Only child is a poll loop like:

    /bin/sh -c 'sleep 29; tail -3 /tmp/x.log; pgrep -f "<pattern>" >/dev/null && echo STILL_RUNNING || echo FINISHED'

polling a 0-byte log, printing RUNNING forever, no `verdict.json` written.

## Root cause

`run_command` wraps every command in `/bin/sh -c '<cmd>'`, so the pgrep pattern
itself sits in the wrapper shell's argv; `pgrep -f` excludes only its own PID,
never its parent shell — the poll matches its own wrapper and never reports
DONE. A criterion that names a multi-minute suite forces the evaluator to
background the suite and poll, which is the wedge trigger. Pre-solve lab
classes: `2021` (four-link causal chain, incl. the hard 30s command timeout) and
`3111` (runbook form).

## Recovery procedure

1. Identify the wedged judge PID tree exactly: `pgrep -f 'gitreins judge'`,
   then its children (`sh -c` poller, `sleep`). Kill the exact PIDs — never a
   blanket pattern kill.
2. Locate any verdict that did land: `ls -lt .gitreins/history/` date dirs are
   UTC-dated (a judge crossing local midnight writes under the NEXT date).
   Match `task_id` inside `verdict.json`; the log's `Verdict saved: <id>` is a
   save id, NOT the history dir name.
3. Re-judge with an evidence-shaped criterion: a `<ROW>-V` verification task
   whose criteria forbid running the suite (`Do NOT run any test suite`) and
   assert greps, ancestry and file facts only. This completes in seconds and
   cannot wedge (no long-running child → no poll loop).
4. A criterion that needs a long suite should instead cite CI evidence by run
   id, or split: product facts via `-V`, suite result as a hosted-run arm.

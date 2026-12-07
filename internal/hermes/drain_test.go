package hermes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── geometry and report classes ─────────────────────────────────────────────

func TestNewDrainController_Defaults(t *testing.T) {
	dc := NewDrainController(DrainConfig{})
	if dc.cfg.DrainTimeout != defaultDrainTimeout {
		t.Fatalf("DrainTimeout = %s, want %s", dc.cfg.DrainTimeout, defaultDrainTimeout)
	}
	if dc.cfg.RequeueMarker != defaultRequeueMarker {
		t.Fatalf("RequeueMarker = %q, want %q", dc.cfg.RequeueMarker, defaultRequeueMarker)
	}
	if dc.now == nil {
		t.Fatal("clock seam is nil")
	}
}

func TestReportClass_String(t *testing.T) {
	tests := []struct {
		class ReportClass
		want  string
	}{
		{ReportDone, "done"},
		{ReportFailed, "failed"},
		{ReportRequeued, "requeued"},
		{ReportClass(99), "unknown"},
	}
	for _, tc := range tests {
		if got := tc.class.String(); got != tc.want {
			t.Errorf("ReportClass(%d).String() = %q, want %q", tc.class, got, tc.want)
		}
	}
}

func TestErrDrainRequeue_IsNamedDeferralNotFailure(t *testing.T) {
	const want = "in-flight work drained mid-flight — requeue, do not fail"
	if ErrDrainRequeue.Error() != want {
		t.Fatalf("ErrDrainRequeue text drifted: %q", ErrDrainRequeue.Error())
	}
	if errors.Is(ErrDrainRequeue, context.DeadlineExceeded) {
		t.Fatal("drain requeue must not masquerade as the item's context error")
	}
}

// ── item-owned outcomes ─────────────────────────────────────────────────────

func TestDrainController_CompletesBeforeDeadline(t *testing.T) {
	itemErr := errors.New("item exploded")
	tests := []struct {
		name      string
		id        string
		exitCode  int
		err       error
		wantClass ReportClass
	}{
		{"done", "done-id", 0, nil, ReportDone},
		{"item-error", "failed-id", 17, itemErr, ReportFailed},
		{"nonzero-exit-without-wrapped-error", "exit-only-id", 9, nil, ReportFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeClock()
			dc := NewDrainController(DrainConfig{DrainTimeout: time.Hour})
			dc.now = clk.Now
			dc.Track(tc.id)
			dc.Complete(tc.id, tc.exitCode, tc.err)

			outcome := dc.Drain(context.Background())
			if len(outcome.Requeued) != 0 {
				t.Fatalf("Requeued = %+v, want none before the deadline", outcome.Requeued)
			}
			if len(outcome.Completed) != 1 {
				t.Fatalf("Completed = %+v, want exactly one report", outcome.Completed)
			}
			report := outcome.Completed[0]
			if report.ID != tc.id || report.Class != tc.wantClass {
				t.Errorf("report = %+v, want id %q class %s", report, tc.id, tc.wantClass)
			}
			if report.ExitCode != tc.exitCode {
				t.Errorf("ExitCode = %d, want original %d", report.ExitCode, tc.exitCode)
			}
			if !errors.Is(report.Err, tc.err) {
				t.Errorf("Err = %v, want original %v", report.Err, tc.err)
			}
			if !report.ReportedAt.Equal(clk.Now()) {
				t.Errorf("ReportedAt = %s, want fake clock %s", report.ReportedAt, clk.Now())
			}
		})
	}
}

func TestDrainController_DoneUsesZeroExitSuccess(t *testing.T) {
	dc := NewDrainController(DrainConfig{DrainTimeout: time.Hour})
	dc.Track("clean")
	dc.Done("clean")
	outcome := dc.Drain(context.Background())
	if len(outcome.Completed) != 1 || outcome.Completed[0].Class != ReportDone {
		t.Fatalf("Completed = %+v, want one done report", outcome.Completed)
	}
	if outcome.Completed[0].ExitCode != 0 || outcome.Completed[0].Err != nil {
		t.Fatalf("Done report = %+v, want zero exit and nil error", outcome.Completed[0])
	}
}

// ── timeout means requeue, never failure ─────────────────────────────────────

func assertDrainRequeue(t *testing.T, report Report, wantID, wantMarker string) {
	t.Helper()
	if report.ID != wantID {
		t.Errorf("requeue ID = %q, want %q", report.ID, wantID)
	}
	if report.Class != ReportRequeued {
		t.Errorf("requeue class = %s, want requeued (never failed)", report.Class)
	}
	if !errors.Is(report.Err, ErrDrainRequeue) {
		t.Errorf("requeue Err = %v, want errors.Is(ErrDrainRequeue)", report.Err)
	}
	if report.ExitCode != 0 {
		t.Errorf("requeue ExitCode = %d, want 0 preserved; drain must not rewrite it to failure", report.ExitCode)
	}
	if report.RequeueMarker != wantMarker {
		t.Errorf("RequeueMarker = %q, want %q", report.RequeueMarker, wantMarker)
	}
}

func TestDrainController_TimeoutRequeuesInFlightWithoutRewritingExitCode(t *testing.T) {
	itemErr := errors.New("the finished item really failed")
	dc := NewDrainController(DrainConfig{DrainTimeout: 15 * time.Millisecond, RequeueMarker: "defer-after-restart"})
	dc.Track("finished")
	dc.Complete("finished", 23, itemErr)
	dc.Track("mid-flight")

	outcome := dc.Drain(context.Background())
	if len(outcome.Completed) != 1 {
		t.Fatalf("Completed = %+v, want the pre-deadline item outcome", outcome.Completed)
	}
	finished := outcome.Completed[0]
	if finished.Class != ReportFailed || finished.ExitCode != 23 || !errors.Is(finished.Err, itemErr) {
		t.Errorf("finished report = %+v, want original code 23/error %v", finished, itemErr)
	}
	if len(outcome.Requeued) != 1 {
		t.Fatalf("Requeued = %+v, want only mid-flight", outcome.Requeued)
	}
	assertDrainRequeue(t, outcome.Requeued[0], "mid-flight", "defer-after-restart")
	if !strings.Contains(outcome.Requeued[0].Err.Error(), "defer-after-restart") {
		t.Errorf("requeue error %q omits configured marker", outcome.Requeued[0].Err)
	}

	// A timeout does not leave an in-flight item that later Drains can fail.
	second := dc.Drain(context.Background())
	if len(second.Completed) != 1 || len(second.Requeued) != 1 {
		t.Fatalf("second Drain = %+v, want stable item/requeue ledgers", second)
	}
	assertDrainRequeue(t, second.Requeued[0], "mid-flight", "defer-after-restart")
}

func TestDrainController_DoneAfterTimeoutCannotRevokeRequeue(t *testing.T) {
	dc := NewDrainController(DrainConfig{DrainTimeout: 10 * time.Millisecond})
	dc.Track("late")
	outcome := dc.Drain(context.Background())
	if len(outcome.Requeued) != 1 {
		t.Fatalf("Requeued = %+v, want one", outcome.Requeued)
	}
	original := outcome.Requeued[0]

	// Neither successful nor failed late delivery may turn shutdown deferral
	// into a different item outcome.
	dc.Done("late")
	dc.Complete("late", 42, errors.New("late item failure"))
	reconciled := dc.Reconcile([]string{"late"})
	if len(reconciled) != 1 {
		t.Fatalf("Reconcile = %+v, want the retained requeue", reconciled)
	}
	assertDrainRequeue(t, reconciled[0], "late", defaultRequeueMarker)
	if reconciled[0].ExitCode != original.ExitCode || reconciled[0].ReportedAt != original.ReportedAt {
		t.Errorf("late Done rewrote report: before %+v after %+v", original, reconciled[0])
	}

	after := dc.Drain(context.Background())
	if len(after.Completed) != 0 || len(after.Requeued) != 1 {
		t.Fatalf("Drain after late Done = %+v, requeue must remain visible", after)
	}
}

func TestDrainController_PostRestartReconcileAndRetrack(t *testing.T) {
	cfg := DrainConfig{DrainTimeout: 10 * time.Millisecond, RequeueMarker: "persisted-defer"}
	old := NewDrainController(cfg)
	old.Track("recover-me")
	outcome := old.Drain(context.Background())
	if len(outcome.Requeued) != 1 {
		t.Fatalf("old Requeued = %+v, want one", outcome.Requeued)
	}

	// Reconcile does not depend on the old process's memory: the owner passes
	// the persisted requeue ids to a fresh controller after restart.
	fresh := NewDrainController(cfg)
	reports := fresh.Reconcile([]string{outcome.Requeued[0].ID, outcome.Requeued[0].ID})
	if len(reports) != 1 {
		t.Fatalf("fresh Reconcile = %+v, want one idempotent report", reports)
	}
	assertDrainRequeue(t, reports[0], "recover-me", "persisted-defer")

	// Requeue is a handoff, not a permanent tombstone: Track is the new owner's
	// explicit new attempt, and its own successful report replaces the marker.
	fresh.Track("recover-me")
	fresh.Done("recover-me")
	final := fresh.Drain(context.Background())
	if len(final.Requeued) != 0 || len(final.Completed) != 1 {
		t.Fatalf("final = %+v, want the retracked item completed", final)
	}
	if final.Completed[0].Class != ReportDone || final.Completed[0].ExitCode != 0 {
		t.Errorf("final completed report = %+v, want done/0", final.Completed[0])
	}
}

// ── race wave (run under -race) ──────────────────────────────────────────────

func TestDrainController_RaceWave(t *testing.T) {
	const items = 24
	dc := NewDrainController(DrainConfig{DrainTimeout: 30 * time.Millisecond})
	for i := 0; i < items; i++ {
		dc.Track(fmt.Sprintf("item-%02d", i))
	}

	var wg sync.WaitGroup
	lateErr := errors.New("racing item failure")
	for i := 0; i < items; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i == 0 {
				// Hold one item past the deadline to make the requeue arm
				// non-vacuous while every other item races completion/drain.
				time.Sleep(75 * time.Millisecond)
			}
			if i%7 == 0 {
				dc.Complete(fmt.Sprintf("item-%02d", i), i, lateErr)
				return
			}
			dc.Done(fmt.Sprintf("item-%02d", i))
		}(i)
	}

	outcome := dc.Drain(context.Background())
	if len(outcome.Completed)+len(outcome.Requeued) != items {
		t.Fatalf("reports = %d completed + %d requeued, want %d unique items",
			len(outcome.Completed), len(outcome.Requeued), items)
	}
	if len(outcome.Requeued) == 0 {
		t.Fatal("requeue arm is vacuous: no item remained in flight past the deadline")
	}
	seen := make(map[string]ReportClass, items)
	for _, report := range outcome.Completed {
		if report.Class == ReportRequeued || errors.Is(report.Err, ErrDrainRequeue) {
			t.Errorf("completed report contaminated by drain deferral: %+v", report)
		}
		if report.Class == ReportFailed && report.ExitCode == 0 && report.Err == nil {
			t.Errorf("failure not attributable to the item itself: %+v", report)
		}
		seen[report.ID] = report.Class
	}
	for _, report := range outcome.Requeued {
		assertDrainRequeue(t, report, report.ID, defaultRequeueMarker)
		seen[report.ID] = report.Class
	}
	if len(seen) != items {
		t.Fatalf("unique ids = %d, want %d; duplicate/lost terminal reports", len(seen), items)
	}

	// The held item completes after requeue. Its late result cannot mutate the
	// deferral or introduce a duplicate completion under the race detector.
	wg.Wait()
	final := dc.Drain(context.Background())
	if len(final.Completed) != len(outcome.Completed) || len(final.Requeued) != len(outcome.Requeued) {
		t.Fatalf("late completions changed ledgers: before %+v after %+v", outcome, final)
	}
}

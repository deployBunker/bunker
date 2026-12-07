// Graceful-shutdown drain control for the hermes integration (OPS-003).
//
// OPS-003 (bunker board, P2): "graceful-shutdown drain timeout marks in-flight
// ticks failed (exit_code 0) — in-flight work should be requeued." A shutdown
// deadline says nothing about the health of work that was still running: it
// classifies the drain, not the work item. This controller therefore keeps
// ordinary item outcomes separate from drain deferrals. Items that finish are
// reported with their own exit code and error; items interrupted by the drain
// deadline are marked ErrDrainRequeue and retained for post-restart
// reconciliation, never rewritten into failures.
//
// Concurrency discipline: all item-state transitions and outcome snapshots are
// serialized by mu. Completion closes the current changed channel to wake a
// draining owner without holding the lock while it waits. There is no useful
// lock-free fast path: every read must see a coherent item ledger.
package hermes

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// ErrDrainRequeue classifies work whose drain was interrupted by shutdown.
// It is a deferral sentinel in the same family as ErrOpen: the owner must
// requeue the item after restart, not record an item failure or retry it as
// though the item itself had errored.
var ErrDrainRequeue = errors.New("in-flight work drained mid-flight — requeue, do not fail")

const (
	defaultDrainTimeout  = 30 * time.Second
	defaultRequeueMarker = "drain-requeue"
)

// DrainConfig shapes the drain controller. Zero fields fall back to defaults.
// It is deliberately distinct from the circuit breaker's Config, whose
// failure-success-cooldown geometry has no meaning for a shutdown drain.
type DrainConfig struct {
	// DrainTimeout bounds one graceful-drain attempt when the caller's context
	// has no earlier deadline. Expiry requeues remaining work; it never fails it.
	DrainTimeout time.Duration

	// RequeueMarker is copied onto drain-deferred reports so an owner can
	// persist its own queue/defer marker alongside ErrDrainRequeue.
	RequeueMarker string
}

// ReportClass distinguishes an item's outcome from the drain's outcome.
type ReportClass uint8

const (
	// ReportDone means the item finished without an item error and with exit
	// code zero. Its original report is preserved by Outcome.Completed.
	ReportDone ReportClass = iota
	// ReportFailed means the item itself errored (or returned a non-zero exit
	// code) before drain classification. A drain deadline can never set this.
	ReportFailed
	// ReportRequeued means the item was still owned by the drain at shutdown or
	// was recovered as pending by Reconcile. It is not an item failure.
	ReportRequeued
)

func (c ReportClass) String() string {
	switch c {
	case ReportDone:
		return "done"
	case ReportFailed:
		return "failed"
	case ReportRequeued:
		return "requeued"
	default:
		return "unknown"
	}
}

// Report is the outcome of one work item. ExitCode and Err come from the item
// for completed reports. A requeued report has no item result to invent: its
// ExitCode remains zero, Err matches ErrDrainRequeue, and Class is
// ReportRequeued rather than ReportFailed.
type Report struct {
	ID            string
	ExitCode      int
	Err           error
	Class         ReportClass
	RequeueMarker string
	ReportedAt    time.Time
}

// Outcome is one drain observation. Completed contains only the items' own
// terminal reports; Requeued contains only drain deferrals. Keeping the lists
// separate prevents a consumer from translating a shutdown into failed work.
type Outcome struct {
	Completed []Report
	Requeued  []Report
}

// DrainController tracks in-flight work through one graceful-drain lifecycle.
// Construct with NewDrainController. IDs identify active attempts; Track after
// a terminal report explicitly starts a new attempt and clears that old report.
// A late Done after requeue does not start a new attempt and cannot revoke the
// deferral.
type DrainController struct {
	cfg DrainConfig

	// now is the clock seam. Production constructs with time.Now and never
	// mutates it; tests may inject a fake clock before spawning callers.
	now func() time.Time

	mu        sync.Mutex
	inFlight  map[string]struct{}
	completed map[string]Report
	requeued  map[string]Report
	changed   chan struct{}
}

// NewDrainController builds a drain controller with defaults applied.
func NewDrainController(cfg DrainConfig) *DrainController {
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = defaultDrainTimeout
	}
	if cfg.RequeueMarker == "" {
		cfg.RequeueMarker = defaultRequeueMarker
	}
	return &DrainController{
		cfg:       cfg,
		now:       time.Now,
		inFlight:  make(map[string]struct{}),
		completed: make(map[string]Report),
		requeued:  make(map[string]Report),
		changed:   make(chan struct{}),
	}
}

// Track marks id in flight. A repeated Track for an active id is idempotent.
// Tracking an id that already has a terminal report denotes a new attempt;
// reconciliation thus hands work to a fresh owner without permanently pinning
// its old requeue marker.
func (dc *DrainController) Track(id string) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if _, active := dc.inFlight[id]; active {
		return
	}
	delete(dc.completed, id)
	delete(dc.requeued, id)
	dc.inFlight[id] = struct{}{}
}

// Done records a successful, zero-exit completion for id. Unknown and late
// completions are ignored; in particular Done cannot clear a requeue report.
func (dc *DrainController) Done(id string) {
	dc.Complete(id, 0, nil)
}

// Complete records the item's own result before any drain classification.
// ExitCode and err are preserved verbatim. A non-zero exit code or non-nil err
// is an item failure, never a drain requeue. Once id is requeued, a late
// completion is ignored so racing shutdown cleanup cannot rewrite history.
func (dc *DrainController) Complete(id string, exitCode int, err error) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if _, active := dc.inFlight[id]; !active {
		return
	}
	class := ReportDone
	if exitCode != 0 || err != nil {
		class = ReportFailed
	}
	delete(dc.inFlight, id)
	dc.completed[id] = Report{
		ID:         id,
		ExitCode:   exitCode,
		Err:        err,
		Class:      class,
		ReportedAt: dc.now(),
	}
	close(dc.changed)
	dc.changed = make(chan struct{})
}

// Drain waits until every tracked item completes, the context ends, or
// DrainTimeout expires, whichever comes first. On timeout, every item still in
// flight is atomically moved to the requeue ledger with ErrDrainRequeue. The
// drain error itself is deliberately absent from Completed: it is not evidence
// that any item failed. The requeue ledger remains visible in later Drain and
// Reconcile observations until Track explicitly starts a new attempt.
func (dc *DrainController) Drain(ctx context.Context) Outcome {
	if ctx == nil {
		ctx = context.Background()
	}
	drainCtx, cancel := context.WithTimeout(ctx, dc.cfg.DrainTimeout)
	defer cancel()

	for {
		dc.mu.Lock()
		if len(dc.inFlight) == 0 {
			outcome := dc.snapshotLocked()
			dc.mu.Unlock()
			return outcome
		}
		changed := dc.changed
		dc.mu.Unlock()

		select {
		case <-changed:
			// Observe the new ledger; an empty in-flight set reports normally
			// even if completion and cancellation woke us together.
		case <-drainCtx.Done():
			dc.mu.Lock()
			for id := range dc.inFlight {
				dc.requeued[id] = Report{
					ID:            id,
					ExitCode:      0,
					Err:           fmt.Errorf("%s: %s: %w", dc.cfg.RequeueMarker, id, ErrDrainRequeue),
					Class:         ReportRequeued,
					RequeueMarker: dc.cfg.RequeueMarker,
					ReportedAt:    dc.now(),
				}
				delete(dc.inFlight, id)
			}
			outcome := dc.snapshotLocked()
			dc.mu.Unlock()
			return outcome
		}
	}
}

// Reconcile classifies recovered pending ids as requeued work, including on a
// fresh controller after restart. It returns only those ids' requeue reports,
// sorted by id for a stable handoff to the owner loop. A late completion cannot
// erase them; a subsequent Track starts their next attempt.
func (dc *DrainController) Reconcile(ids []string) []Report {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	reports := make([]Report, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		if _, done := dc.completed[id]; done {
			continue
		}
		report, exists := dc.requeued[id]
		if !exists {
			report = Report{
				ID:            id,
				ExitCode:      0,
				Err:           fmt.Errorf("%s: %s: %w", dc.cfg.RequeueMarker, id, ErrDrainRequeue),
				Class:         ReportRequeued,
				RequeueMarker: dc.cfg.RequeueMarker,
				ReportedAt:    dc.now(),
			}
		}
		delete(dc.inFlight, id)
		dc.requeued[id] = report
		reports = append(reports, report)
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].ID < reports[j].ID })
	return reports
}

// snapshotLocked returns deterministic, independent report slices. Caller
// holds mu; report errors are immutable sentinels/caller-owned values.
func (dc *DrainController) snapshotLocked() Outcome {
	outcome := Outcome{
		Completed: make([]Report, 0, len(dc.completed)),
		Requeued:  make([]Report, 0, len(dc.requeued)),
	}
	for _, report := range dc.completed {
		outcome.Completed = append(outcome.Completed, report)
	}
	for _, report := range dc.requeued {
		outcome.Requeued = append(outcome.Requeued, report)
	}
	sort.Slice(outcome.Completed, func(i, j int) bool { return outcome.Completed[i].ID < outcome.Completed[j].ID })
	sort.Slice(outcome.Requeued, func(i, j int) bool { return outcome.Requeued[i].ID < outcome.Requeued[j].ID })
	return outcome
}

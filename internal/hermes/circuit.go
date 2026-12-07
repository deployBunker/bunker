// Gateway circuit breaker for the hermes integration (OPS-002).
//
// OPS-002 (bunker board, P2): "gateway 502 timeout storm fails 7 bunker lane
// ticks in 3 days — should circuit-open and defer, not fail." Over three days
// the Hermes gateway answered every call with HTTP 502s and request timeouts;
// admission.go's backoff ladder was the wrong tool for that failure class —
// retries do not unsaturate a gateway that is down, they just multiply the
// load and burn every lane tick's budget into the storm. This file adds the
// missing control-plane piece: a three-state circuit breaker sitting beside
// admission control on the same gateway-facing seam.
//
// States:
//
//	CLOSED: calls go through. Consecutive failures at/above
//	  Config.FailureThreshold open the circuit. EVERY error counts as a
//	  failure — but isStormFailure classifies the outcome, and the breaker
//	  keeps storm-class and unrelated-class counts apart, so the operator can
//	  tell "the gateway is 502-ing" from "our own code is failing".
//	OPEN: Execute returns ErrOpen immediately, without invoking the
//	  caller's op. Callers DEFER (fail fast with a named sentinel) instead of
//	  burning retries into the storm. After Config.Cooldown without traffic,
//	  the next arrival flips the circuit HALF-OPEN — exactly one winner under
//	  double-checked locking; racing arrivals see ErrOpen.
//	HALF-OPEN: a single probe (semaphore of one) runs the caller's op while
//	  every other caller defers. Config.SuccessThreshold consecutive probe
//	  successes re-close the circuit; ANY probe failure reopens it and
//	  restarts the cooldown.
//
// Concurrency discipline: transitions happen under mu with double-checked
// locking (state AND elapsed cooldown re-verified under the lock, so only one
// goroutine can win the OPEN→HALF-OPEN handoff); the fast-path state read and
// the open-since timestamp are lock-free atomics.
package hermes

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// circuitState is the breaker FSM state. The zero value is CLOSED so a zero
// CircuitBreaker cannot accidentally defer everything.
type circuitState int32

const (
	stateClosed   circuitState = 0
	stateOpen     circuitState = 1
	stateHalfOpen circuitState = 2
)

func (s circuitState) String() string {
	switch s {
	case stateClosed:
		return "closed"
	case stateOpen:
		return "open"
	case stateHalfOpen:
		return "half-open"
	default:
		return "unknown"
	}
}

// ErrOpen is returned by Execute while the circuit is open (or while the
// half-open probe slot is taken). It is the named defer signal: callers must
// treat it as "defer work, do not retry into the storm", not as an ordinary
// failure to be retried by a backoff ladder.
var ErrOpen = errors.New("gateway circuit open; defer work, do not retry into storm")

// Breaker geometry defaults. A zero Config gets these rather than a degenerate
// breaker that opens on its first blip and never recovers.
const (
	defaultFailureThreshold = 5
	defaultSuccessThreshold = 2
	defaultBreakerCooldown  = 30 * time.Second
)

// Config shapes the breaker. Zero/negative fields fall back to the defaults.
type Config struct {
	// FailureThreshold is the number of consecutive failed calls (OPEN's
	// trigger) that must be observed while CLOSED before the circuit opens.
	FailureThreshold int

	// SuccessThreshold is the number of consecutive successful half-open
	// probes required to re-close the circuit.
	SuccessThreshold int

	// Cooldown is how long the circuit stays OPEN (deferring every caller)
	// before the next arrival may probe it half-open.
	Cooldown time.Duration
}

// CircuitBreaker is the three-state gateway circuit breaker. Its fast-path
// state reads are lock-free atomics; every transition happens under mu with
// double-checked locking. The zero value is NOT usable — construct with
// NewCircuitBreaker so geometry defaults and the probe semaphore exist.
type CircuitBreaker struct {
	cfg Config

	stateVal      int32         // atomic: circuitState
	openedNano    int64         // atomic: when the circuit went OPEN (UnixNano)
	stormFailures atomic.Uint64 // cumulative storm-class failures (502/timeout/429 saturation)
	otherFailures atomic.Uint64 // cumulative unrelated failures — kept apart on purpose

	// probes is the half-open probe semaphore (capacity 1): exactly one
	// caller's op runs while HALF-OPEN; every other caller defers.
	probes chan struct{}

	mu                   sync.Mutex
	consecutiveFailures  int
	consecutiveSuccesses int

	// now is the clock seam. Production constructs with time.Now and never
	// mutates it; tests may inject a fake clock before spawning callers.
	now func() time.Time
}

// NewCircuitBreaker builds a breaker with defaults applied to any zero or
// negative Config field, in the state machine's CLOSED state.
func NewCircuitBreaker(cfg Config) *CircuitBreaker {
	if cfg.FailureThreshold <= 0 {
		cfg.FailureThreshold = defaultFailureThreshold
	}
	if cfg.SuccessThreshold <= 0 {
		cfg.SuccessThreshold = defaultSuccessThreshold
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = defaultBreakerCooldown
	}
	return &CircuitBreaker{
		cfg:      cfg,
		stateVal: int32(stateClosed),
		probes:   make(chan struct{}, 1),
		now:      time.Now,
	}
}

// state reads the FSM state lock-free. It is a fast path: callers must not
// act on it without the double-checked transition under Execute.
func (cb *CircuitBreaker) state() circuitState {
	return circuitState(atomic.LoadInt32(&cb.stateVal))
}

// Execute runs op through the breaker:
//
//   - CLOSED: op runs; its error (or nil) is returned to the caller
//     unchanged, and the outcome is recorded against the breaker.
//   - OPEN with the cooldown not elapsed: ErrOpen is returned immediately
//     and op is NEVER invoked.
//   - OPEN with the cooldown elapsed: this arrival (exactly one, by
//     double-checked locking) flips the circuit HALF-OPEN and runs the first
//     probe; racing arrivals get ErrOpen.
//   - HALF-OPEN: if the probe slot is free, op runs as a probe; otherwise
//     ErrOpen is returned without invoking op.
//
// A nil op is refused rather than counted as either outcome.
func (cb *CircuitBreaker) Execute(op func() error) error {
	if op == nil {
		return errors.New("hermes: CircuitBreaker.Execute: nil op")
	}

	switch cb.state() {
	case stateClosed:
		return cb.executeClosed(op)
	case stateHalfOpen:
		return cb.executeHalfOpen(op)
	default: // stateOpen — the only remaining value
		if !cb.cooldownElapsed() {
			return ErrOpen
		}
	}

	// Raced arrivals after the cooldown: re-check BOTH the state and the
	// elapsed cooldown under the lock so exactly one goroutine wins the
	// OPEN→HALF-OPEN handoff. Every loser defers instead of probing.
	cb.mu.Lock()
	if cb.state() != stateOpen || !cb.cooldownElapsed() {
		cb.mu.Unlock()
		return ErrOpen
	}
	cb.enterHalfOpenLocked()
	cb.mu.Unlock()

	return cb.executeHalfOpen(op)
}

// executeClosed runs op through the CLOSED state and records the outcome.
// Cumulative class counters are atomic (incremented outside the lock and
// always kept); the consecutive streak only accrues while the circuit is
// still CLOSED when the outcome lands — a racing sibling that already opened
// the circuit owns that transition, and a late failure must not poison a
// freshly rebuilt probe ladder.
func (cb *CircuitBreaker) executeClosed(op func() error) error {
	err := op()
	cb.recordFailureClass(err)

	cb.mu.Lock()
	defer cb.mu.Unlock()
	if cb.state() != stateClosed {
		return err
	}
	if err == nil {
		cb.consecutiveFailures = 0
		return nil
	}
	cb.consecutiveSuccesses = 0
	cb.consecutiveFailures++
	if cb.consecutiveFailures >= cb.cfg.FailureThreshold {
		cb.openLocked()
	}
	return err
}

// executeHalfOpen runs op as the single half-open probe. The semaphore
// guarantees at most one probe in flight; every other caller defers with
// ErrOpen without invoking their op. Any probe failure reopens the circuit
// and restarts the cooldown; the configured consecutive successes re-close it.
func (cb *CircuitBreaker) executeHalfOpen(op func() error) error {
	select {
	case cb.probes <- struct{}{}:
	default:
		return ErrOpen
	}
	defer func() { <-cb.probes }()

	err := op()
	cb.recordFailureClass(err)

	cb.mu.Lock()
	defer cb.mu.Unlock()
	if cb.state() != stateHalfOpen {
		// Defensive: only the probe holder can transition HALF-OPEN, and
		// we hold the probe. Keep the caller's outcome either way.
		return err
	}
	if err == nil {
		cb.consecutiveSuccesses++
		if cb.consecutiveSuccesses >= cb.cfg.SuccessThreshold {
			cb.closeLocked()
		}
		return nil
	}
	// Any HALF-OPEN failure reopens the circuit: the storm is not over.
	cb.openLocked()
	return err
}

// recordFailureClass keeps the cumulative storm/unrelated counters apart.
// Every non-nil error is a failure; isStormFailure says WHICH KIND, so a
// 502/timeout storm is distinguishable from unrelated breakage in the
// metrics without excusing either class from the streak.
func (cb *CircuitBreaker) recordFailureClass(err error) {
	if err == nil {
		return
	}
	if isStormFailure(err) {
		cb.stormFailures.Add(1)
	} else {
		cb.otherFailures.Add(1)
	}
}

// cooldownElapsed reports whether the OPEN cooldown has run its course.
func (cb *CircuitBreaker) cooldownElapsed() bool {
	opened := time.Unix(0, atomic.LoadInt64(&cb.openedNano))
	return cb.now().Sub(opened) >= cb.cfg.Cooldown
}

// enterHalfOpenLocked flips OPEN→HALF-OPEN. Caller holds mu.
func (cb *CircuitBreaker) enterHalfOpenLocked() {
	atomic.StoreInt32(&cb.stateVal, int32(stateHalfOpen))
	cb.consecutiveFailures = 0
	cb.consecutiveSuccesses = 0
}

// openLocked flips any state → OPEN, stamping the cooldown clock from now.
// Caller holds mu.
func (cb *CircuitBreaker) openLocked() {
	atomic.StoreInt32(&cb.stateVal, int32(stateOpen))
	atomic.StoreInt64(&cb.openedNano, cb.now().UnixNano())
	cb.consecutiveFailures = 0
	cb.consecutiveSuccesses = 0
}

// closeLocked flips HALF-OPEN→CLOSED after a clean probe ladder. Caller
// holds mu.
func (cb *CircuitBreaker) closeLocked() {
	atomic.StoreInt32(&cb.stateVal, int32(stateClosed))
	cb.consecutiveFailures = 0
	cb.consecutiveSuccesses = 0
}

// isStormFailure reports whether err belongs to the OPS-002 storm class: the
// gateway answering HTTP 502, or the call timing out. It is written with
// admission.go's marker-style honesty — only genuinely storm-shaped signals
// classify as storm:
//
//   - context/network deadline exceeded (errors.Is and Timeout() interfaces);
//   - the status token "502" as a standalone token in the message ("HTTP 502
//     Bad Gateway" yes; "returned 5023 rows" no);
//   - "timeout" / "deadline exceeded" text (wrapped gateway errors that lose
//     their error identity still classify);
//   - the gateway's 429 admission saturation rejection — wired as an OPTIONAL
//     feeder for the breaker's counters (saturation and 502 storms are the
//     same "gateway is melting" family); admission.go's own behavior and API
//     are untouched.
//
// Everything else — including unrelated failures that still count toward the
// breaker's streak via recordFailureClass — is NOT storm: the classifier
// exists to distinguish the storm class, never to excuse other errors.
func isStormFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var timedOut interface{ Timeout() bool }
	if errors.As(err, &timedOut) && timedOut.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") {
		return true
	}
	if isGatewaySaturation(err, err.Error()) {
		return true
	}
	return hasStatusToken(msg, "502")
}

// hasStatusToken reports whether s contains token as a standalone alphanumeric
// token (non-word characters are separators). This keeps the 502 match honest:
// "HTTP/502" matches; "5023" or "f502" do not.
func hasStatusToken(s, token string) bool {
	for _, w := range strings.FieldsFunc(s, func(r rune) bool {
		isLower := r >= 'a' && r <= 'z'
		isDigit := r >= '0' && r <= '9'
		return !isLower && !isDigit
	}) {
		if w == token {
			return true
		}
	}
	return false
}

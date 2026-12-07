package hermes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// ── storm classification ────────────────────────────────────────────────────

// timeoutErr satisfies the net-style Timeout() contract without inheriting any
// stdlib error identity — the interface arm of isStormFailure must catch it.
type timeoutErr struct{}

func (timeoutErr) Error() string { return "i/o timeout" }
func (timeoutErr) Timeout() bool { return true }

func TestIsStormFailure(t *testing.T) {
	saturation := fmt.Errorf("gateway run %q: gateway admission saturated (Too many concurrent runs, max %d) after %d attempts: boom",
		"tick", MaxConcurrentGatewayRuns, 1+defaultSaturationRetries)
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"prefix-502", errors.New("HTTP 502: Bad Gateway"), true},
		{"bare-502-token", errors.New("502 Bad Gateway"), true},
		{"slashed-502", errors.New("GET /health -> 502"), true},
		{"near-miss-5023", errors.New("gateway returned 5023 rows"), false},
		{"f502", errors.New("code f502 unknown"), false},
		{"context-deadline", context.DeadlineExceeded, true},
		{"wrapped-deadline", fmt.Errorf("gateway call: %w", context.DeadlineExceeded), true},
		{"os-deadline", os.ErrDeadlineExceeded, true},
		{"net-timeout-interface", timeoutErr{}, true},
		{"plain-i-o-timeout-text", errors.New("i/o timeout"), true},
		{"connection-refused", errors.New("connection refused"), false},
		{"unrelated-429", errors.New("429 rate limit: token throughput"), false},
		{"disk-full", errors.New("disk full"), false},
		{"admission-saturation-feeder", saturation, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isStormFailure(tc.err); got != tc.want {
				t.Errorf("isStormFailure(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// ── breaker geometry ────────────────────────────────────────────────────────

func TestNewCircuitBreaker_Defaults(t *testing.T) {
	cb := NewCircuitBreaker(Config{})
	if cb.cfg.FailureThreshold != defaultFailureThreshold {
		t.Fatalf("FailureThreshold = %d, want %d", cb.cfg.FailureThreshold, defaultFailureThreshold)
	}
	if cb.cfg.SuccessThreshold != defaultSuccessThreshold {
		t.Fatalf("SuccessThreshold = %d, want %d", cb.cfg.SuccessThreshold, defaultSuccessThreshold)
	}
	if cb.cfg.Cooldown != defaultBreakerCooldown {
		t.Fatalf("Cooldown = %s, want %s", cb.cfg.Cooldown, defaultBreakerCooldown)
	}
	if cb.state() != stateClosed {
		t.Fatalf("fresh breaker state = %s, want closed", cb.state())
	}
	if cap(cb.probes) != 1 {
		t.Fatalf("probe semaphore capacity = %d, want 1", cap(cb.probes))
	}
}

// ── fake clock ──────────────────────────────────────────────────────────────

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newTimedBreaker builds a breaker on a fake clock and returns both.
func newTimedBreaker(cfg Config) (*CircuitBreaker, *fakeClock) {
	clk := newFakeClock()
	cb := NewCircuitBreaker(cfg)
	cb.now = clk.Now
	return cb, clk
}

// failN drives n failing probes through cb, asserting each returns the
// underlying error (deferral must not start before the threshold).
func failN(t *testing.T, cb *CircuitBreaker, n int, cause error) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := cb.Execute(func() error { return cause }); !errors.Is(err, cause) {
			t.Fatalf("failure %d/%d: err = %v, want the underlying cause %v", i+1, n, err, cause)
		}
	}
}

// ── OPEN on threshold, defer while OPEN ─────────────────────────────────────

func TestCircuitBreaker_OpensOnConsecutiveFailuresThenDefers(t *testing.T) {
	cb := NewCircuitBreaker(Config{FailureThreshold: 3, SuccessThreshold: 1, Cooldown: time.Hour})
	cause := errors.New("HTTP 502 Bad Gateway")

	failN(t, cb, 3, cause)

	if cb.state() != stateOpen {
		t.Fatalf("state = %s, want open after %d consecutive 502s", cb.state(), 3)
	}

	// OPEN must defer fast: op is NEVER invoked, ErrOpen is the named signal.
	calls := 0
	err := cb.Execute(func() error {
		calls++
		return nil
	})
	if !errors.Is(err, ErrOpen) {
		t.Fatalf("err = %v, want ErrOpen while the circuit is open", err)
	}
	if calls != 0 {
		t.Fatalf("op invoked %d times while OPEN; deferral must not invoke op", calls)
	}
}

func TestCircuitBreaker_SuccessResetsStreak(t *testing.T) {
	cb := NewCircuitBreaker(Config{FailureThreshold: 3, SuccessThreshold: 1, Cooldown: time.Hour})
	cause := errors.New("HTTP 502 Bad Gateway")

	failN(t, cb, 2, cause)
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("clean call failed: %v", err)
	}
	// Two more failures: streak is 2, still under the threshold of 3.
	failN(t, cb, 2, cause)
	if cb.state() != stateClosed {
		t.Fatalf("state = %s, want closed — success must reset the failure streak", cb.state())
	}
	// Third consecutive failure opens it.
	if err := cb.Execute(func() error { return cause }); !errors.Is(err, cause) {
		t.Fatalf("err = %v, want %v", err, cause)
	}
	if cb.state() != stateOpen {
		t.Fatalf("state = %s, want open after 3 more consecutive failures", cb.state())
	}
}

// ── OPEN → HALF_OPEN after cooldown ─────────────────────────────────────────

func TestCircuitBreaker_OpenToHalfOpenAfterCooldown(t *testing.T) {
	cb, clk := newTimedBreaker(Config{FailureThreshold: 2, SuccessThreshold: 1, Cooldown: time.Minute})
	cause := errors.New("HTTP 502 Bad Gateway")

	failN(t, cb, 2, cause)
	if cb.state() != stateOpen {
		t.Fatalf("state = %s, want open", cb.state())
	}

	// Cooldown NOT elapsed: still defers without probing.
	calls := 0
	if err := cb.Execute(func() error { calls++; return nil }); !errors.Is(err, ErrOpen) {
		t.Fatalf("pre-cooldown err = %v, want ErrOpen", err)
	}
	if calls != 0 {
		t.Fatalf("op invoked before cooldown elapsed: %d times", calls)
	}

	clk.Advance(time.Minute)
	if err := cb.Execute(func() error { calls++; return nil }); err != nil {
		t.Fatalf("post-cooldown probe failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("op calls = %d, want exactly 1 (single probe)", calls)
	}
	if cb.state() != stateClosed {
		t.Fatalf("state = %s, want closed after a successful probe (SuccessThreshold=1)", cb.state())
	}
}

// ── HALF_OPEN ladders ───────────────────────────────────────────────────────

func TestCircuitBreaker_HalfOpenClosesOnConsecutiveSuccesses(t *testing.T) {
	cb, clk := newTimedBreaker(Config{FailureThreshold: 2, SuccessThreshold: 2, Cooldown: time.Minute})
	cause := errors.New("HTTP 502 Bad Gateway")

	failN(t, cb, 2, cause)
	clk.Advance(time.Minute)

	// First probe success: still half-open (need 2 consecutive).
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("probe 1 failed: %v", err)
	}
	if cb.state() != stateHalfOpen {
		t.Fatalf("state = %s, want half-open after 1/%d probe successes", cb.state(), 2)
	}
	// Second probe success closes it.
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("probe 2 failed: %v", err)
	}
	if cb.state() != stateClosed {
		t.Fatalf("state = %s, want closed after 2 consecutive probe successes", cb.state())
	}
	// The ladder is rebuilt from scratch: one failure post-close must NOT reopen.
	if err := cb.Execute(func() error { return cause }); !errors.Is(err, cause) {
		t.Fatalf("err = %v, want %v", err, cause)
	}
	if cb.state() != stateClosed {
		t.Fatalf("state = %s, want closed — streak must rebuild after re-close", cb.state())
	}
}

func TestCircuitBreaker_HalfOpenReopensOnFailure(t *testing.T) {
	cb, clk := newTimedBreaker(Config{FailureThreshold: 2, SuccessThreshold: 2, Cooldown: time.Minute})
	cause := errors.New("HTTP 502 Bad Gateway")

	failN(t, cb, 2, cause)
	clk.Advance(time.Minute)

	probeErr := errors.New("connection reset while probing")
	if err := cb.Execute(func() error { return probeErr }); !errors.Is(err, probeErr) {
		t.Fatalf("probe err = %v, want %v", err, probeErr)
	}
	if cb.state() != stateOpen {
		t.Fatalf("state = %s, want open — ANY half-open failure reopens", cb.state())
	}

	// Cooldown restarted from the reopen: immediate success attempt defers.
	if err := cb.Execute(func() error { return nil }); !errors.Is(err, ErrOpen) {
		t.Fatalf("err = %v, want ErrOpen while the reopened cooldown runs", err)
	}
	// ... and the breaker does recover after the restarted cooldown. With
	// SuccessThreshold=2 the ladder needs TWO consecutive clean probes.
	clk.Advance(time.Minute)
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("probe after restarted cooldown failed: %v", err)
	}
	if cb.state() != stateHalfOpen {
		t.Fatalf("state = %s, want half-open after 1/2 probe successes", cb.state())
	}
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("second probe failed: %v", err)
	}
	if cb.state() != stateClosed {
		t.Fatalf("state = %s, want closed after probe ladder restart", cb.state())
	}
}

func TestCircuitBreaker_HalfOpenSingleProbe(t *testing.T) {
	// Real clock: tiny cooldown, sleep past it, then a 4-goroutine race for
	// the single probe slot. Exactly one op may run; the other three must
	// defer with ErrOpen.
	cb := NewCircuitBreaker(Config{FailureThreshold: 1, SuccessThreshold: 1, Cooldown: 25 * time.Millisecond})
	if err := cb.Execute(func() error { return errors.New("HTTP 502 Bad Gateway") }); err == nil {
		t.Fatal("failed to open the circuit")
	}
	time.Sleep(50 * time.Millisecond) // cooldown elapses

	const wave = 4
	start := make(chan struct{})
	release := make(chan struct{})
	results := make(chan string, wave)
	for i := 0; i < wave; i++ {
		go func() {
			<-start
			err := cb.Execute(func() error {
				<-release // hold the probe slot until the racers all bounced
				return nil
			})
			switch {
			case err == nil:
				results <- "ok"
			case errors.Is(err, ErrOpen):
				results <- "deferred"
			default:
				results <- "unexpected:" + err.Error()
			}
		}()
	}
	close(start)

	deferred := 0
	deadline := time.After(2 * time.Second)
	for deferred < wave-1 {
		select {
		case r := <-results:
			if r != "deferred" {
				t.Fatalf("race result %q while the probe slot is held, want deferred", r)
			}
			deferred++
		case <-deadline:
			t.Fatalf("timed out waiting for racers to defer: collected %d/%d", deferred, wave-1)
		}
	}
	close(release) // winner's probe completes and re-closes (SuccessThreshold=1)

	remaining := <-results
	if remaining != "ok" {
		t.Fatalf("final result = %q, want the single winning probe to succeed", remaining)
	}
	if cb.state() != stateClosed {
		t.Fatalf("state = %s, want closed after the probe succeeded", cb.state())
	}
}

// ── classification wiring ───────────────────────────────────────────────────

func TestCircuitBreaker_SaturationFeederCountsAsStormFailure(t *testing.T) {
	cb, clk := newTimedBreaker(Config{FailureThreshold: 2, SuccessThreshold: 1, Cooldown: time.Minute})
	saturation := fmt.Errorf("gateway run %q: gateway admission saturated (Too many concurrent runs, max %d) after %d attempts: boom",
		"tick", MaxConcurrentGatewayRuns, 1+defaultSaturationRetries)

	failN(t, cb, 2, saturation)

	if cb.state() != stateOpen {
		t.Fatalf("state = %s, want open — admission saturation feeds the breaker", cb.state())
	}
	if got := cb.stormFailures.Load(); got != 2 {
		t.Errorf("stormFailures = %d, want 2", got)
	}
	if got := cb.otherFailures.Load(); got != 0 {
		t.Errorf("otherFailures = %d, want 0", got)
	}
	clk.Advance(time.Minute) // leave the temp state clean: probe recloses
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("cleanup probe failed: %v", err)
	}
}

func TestCircuitBreaker_UnrelatedFailureDistinguishable(t *testing.T) {
	cb, clk := newTimedBreaker(Config{FailureThreshold: 2, SuccessThreshold: 1, Cooldown: time.Minute})
	storm := errors.New("HTTP 502 Bad Gateway")
	unrelated := errors.New("disk full")

	failN(t, cb, 1, storm)
	failN(t, cb, 1, unrelated) // still counts toward the streak...

	if cb.state() != stateOpen {
		t.Fatalf("state = %s, want open — unrelated failures also count as failures", cb.state())
	}
	// ...but the classes stay distinguishable in the counters.
	if got := cb.stormFailures.Load(); got != 1 {
		t.Errorf("stormFailures = %d, want 1", got)
	}
	if got := cb.otherFailures.Load(); got != 1 {
		t.Errorf("otherFailures = %d, want 1", got)
	}
	clk.Advance(time.Minute)
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("cleanup probe failed: %v", err)
	}
}

// ── sentinel matching ───────────────────────────────────────────────────────

func TestErrOpen_IsErrorsIsMatched(t *testing.T) {
	if ErrOpen.Error() != "gateway circuit open; defer work, do not retry into storm" {
		t.Fatalf("ErrOpen text drifted: %q", ErrOpen.Error())
	}
	cb := NewCircuitBreaker(Config{FailureThreshold: 1, SuccessThreshold: 1, Cooldown: time.Hour})
	if err := cb.Execute(func() error { return errors.New("HTTP 502 Bad Gateway") }); err == nil {
		t.Fatal("failed to open the circuit")
	}
	err := cb.Execute(func() error { t.Fatal("op must not run while OPEN"); return nil })
	if !errors.Is(err, ErrOpen) {
		t.Fatalf("errors.Is(err, ErrOpen) = false for %v", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("ErrOpen must not masquerade as a context error")
	}
}

func TestExecute_NilOpRefused(t *testing.T) {
	cb := NewCircuitBreaker(Config{})
	if err := cb.Execute(nil); err == nil {
		t.Fatal("nil op accepted")
	}
	if cb.state() != stateClosed {
		t.Fatalf("state = %s, want closed — nil op is not an outcome", cb.state())
	}
}

// ── race wave (run under -race) ─────────────────────────────────────────────

func TestCircuitBreaker_RaceWave(t *testing.T) {
	// Small thresholds and a tiny cooldown force constant FSM churn: callers
	// open, defer, race for the half-open handoff, and re-close, all
	// concurrently. The -race detector plus the outcome assertion below are
	// the point; the final state must be one of the three FSM states.
	cb := NewCircuitBreaker(Config{FailureThreshold: 3, SuccessThreshold: 2, Cooldown: 3 * time.Millisecond})
	storm := errors.New("HTTP 502 Bad Gateway")

	const callers = 8
	const rounds = 25
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			for j := 0; j < rounds; j++ {
				var opErr error
				if (seed+j)%3 == 0 {
					opErr = storm
				}
				err := cb.Execute(func() error { return opErr })
				switch {
				case err == nil, errors.Is(err, ErrOpen), errors.Is(err, storm):
					// all legitimate outcomes
				default:
					t.Errorf("unexpected Execute outcome: %v", err)
				}
				time.Sleep(time.Duration(j%3) * time.Millisecond) // churn cooldowns
			}
		}(i)
	}
	wg.Wait()

	switch st := cb.state(); st {
	case stateClosed, stateOpen, stateHalfOpen:
		// FSM remains sane under the storm.
	default:
		t.Fatalf("final state = %s, not a valid FSM state", st)
	}
}

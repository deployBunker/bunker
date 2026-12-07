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

// ── ceiling naming ──────────────────────────────────────────────────────────

func TestMaxConcurrentGatewayRuns_Is44(t *testing.T) {
	if MaxConcurrentGatewayRuns != 44 {
		t.Fatalf("MaxConcurrentGatewayRuns = %d, want 44 (gateway body: \"Too many concurrent runs (max 44)\")",
			MaxConcurrentGatewayRuns)
	}
	a := newGatewayAdmission()
	if cap(a.slots) != MaxConcurrentGatewayRuns {
		t.Fatalf("admission ceiling not wired: slot capacity = %d, want %d", cap(a.slots), MaxConcurrentGatewayRuns)
	}
}

// ── saturation classification ───────────────────────────────────────────────

func TestIsGatewaySaturation(t *testing.T) {
	tests := []struct {
		name string
		err  error
		out  string
		want bool
	}{
		{"nil-error", nil, "Too many concurrent runs (max 44)", false},
		{"verbatim-body", errors.New("429 Too Many Requests: Too many concurrent runs (max 44)"), "", true},
		{"marker-in-output", errors.New("gateway call failed"), "<html>Too many concurrent runs (max 44)</html>", true},
		{"numeric-form-only", errors.New("gateway call failed"), "Too many concurrent runs (max 44)", true},
		{"unrelated-429", errors.New("429 rate limit: token throughput"), "", false},
		{"unrelated-500", errors.New("500 internal server error"), "", false},
		{"context-canceled", context.Canceled, "Too many concurrent runs (max 44)", false},
		{"context-deadline", context.DeadlineExceeded, "Too many concurrent runs (max 44)", false},
		{"normal-error", errors.New("connection refused"), "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isGatewaySaturation(tc.err, tc.out); got != tc.want {
				t.Errorf("isGatewaySaturation(%v, %q) = %v, want %v", tc.err, tc.out, got, tc.want)
			}
		})
	}
}

// ── Run behavior ────────────────────────────────────────────────────────────

// fakeRetrySleep records the backoff schedule without wall-clock waiting.
func fakeRetrySleep(sle *[]time.Duration) func(ctx context.Context, d time.Duration) error {
	return func(ctx context.Context, d time.Duration) error {
		*sle = append(*sle, d)
		return nil
	}
}

func TestGatewayAdmissionRun_SaturationRetried(t *testing.T) {
	tests := []struct {
		name      string
		failures  int // attempts that return the saturation error before success
		wantCalls int
	}{
		{"first-attempt-succeeds", 0, 1},
		{"one-saturation-then-ok", 1, 2},
		{"two-saturations-then-ok", 2, 3},
		{"budget-exhausted", 4, 4}, // maxAttempts = 1 + defaultSaturationRetries
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var sleeps []time.Duration
			a := newGatewayAdmission()
			a.retrySleep = fakeRetrySleep(&sleeps)
			calls := 0
			_, err := a.Run(context.Background(), "saturate", func(ctx context.Context) (string, error) {
				calls++
				if calls <= tc.failures {
					return "", errors.New("Too many concurrent runs (max 44)")
				}
				return "ok", nil
			})
			if tc.failures < a.maxAttempts-1 {
				if err != nil {
					t.Fatalf("Run failed: %v (want success after %d retries)", err, tc.failures)
				}
				if calls != tc.wantCalls {
					t.Fatalf("calls = %d, want %d", calls, tc.wantCalls)
				}
				// Backoff schedule must be the capped exponential ladder.
				for i, d := range sleeps {
					if want := saturationBackoff(i); d != want {
						t.Errorf("backoff[%d] = %s, want %s", i, d, want)
					}
				}
			} else {
				// Budget exhausted: fails LOUDLY, naming the admission ceiling.
				if err == nil {
					t.Fatal("budget exhausted: error swallowed")
				}
				if !strings.Contains(err.Error(), fmt.Sprintf("max %d", MaxConcurrentGatewayRuns)) {
					t.Errorf("exhaustion error does not name the ceiling: %v", err)
				}
				if strings.Contains(err.Error(), fmt.Sprintf("Too many concurrent runs, max %d) after %d attempts", MaxConcurrentGatewayRuns, a.maxAttempts)) == false {
					t.Errorf("exhaustion error does not name attempts: %v", err)
				}
			}
		})
	}
}

func TestGatewayAdmissionRun_NormalErrorNotSwallowed(t *testing.T) {
	tests := []struct {
		name string
		terr error
		out  string
	}{
		{"conn-refused", errors.New("connection refused"), ""},
		{"non-saturation-429", errors.New("429 rate limit: throughput"), ""},
		{"500", errors.New("500 internal"), "server boom"},
		{"canceled", context.Canceled, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var sleeps []time.Duration
			a := newGatewayAdmission()
			a.retrySleep = fakeRetrySleep(&sleeps)
			calls := 0
			out, err := a.Run(context.Background(), "normal", func(ctx context.Context) (string, error) {
				calls++
				return tc.out, tc.terr
			})
			if !errors.Is(err, tc.terr) && err == nil {
				t.Fatal("error swallowed")
			}
			if calls != 1 {
				t.Fatalf("calls = %d, want 1 (non-saturation errors must not be retried)", calls)
			}
			if len(sleeps) != 0 {
				t.Fatalf("backoffs = %v, want none for a non-saturation failure", sleeps)
			}
			if tc.out != "" && out != tc.out {
				t.Errorf("out = %q, want %q", out, tc.out)
			}
			if !strings.Contains(err.Error(), tc.terr.Error()) {
				t.Errorf("error does not carry the original cause: %v", err)
			}
		})
	}
}

func TestGatewayAdmissionRun_ConcurrencyCappedAtCeiling(t *testing.T) {
	// A ceiling of 44 cannot be exercised by 44 goroutines in a bounded test;
	// instead prove the SEMAPHORE cap against the SAME structure by shrinking
	// the slot pool to 2 — the invariant (concurrent launches never exceed
	// slot capacity, and the pool must actually contend) is the same math, and
	// the real 44-sized controller is covered by the capacity pin above.
	a := newGatewayAdmission()
	a.slots = make(chan struct{}, 2) // shrink to make the cap observable
	a.maxAttempts = 1

	const wave = 4
	var mu sync.Mutex
	concurrent, maxSeen := 0, 0
	ready := make(chan struct{}, wave)

	var wg sync.WaitGroup
	for i := 0; i < wave; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := a.Run(context.Background(), "wave", func(ctx context.Context) (string, error) {
				mu.Lock()
				concurrent++
				if concurrent > maxSeen {
					maxSeen = concurrent
				}
				mu.Unlock()
				ready <- struct{}{}
				time.Sleep(20 * time.Millisecond)
				mu.Lock()
				concurrent--
				mu.Unlock()
				return "ok", nil
			})
			if err != nil {
				t.Errorf("wave run failed: %v", err)
			}
		}()
	}
	wg.Wait()

	// The wave must have actually overlapped (otherwise this test is vacuous —
	// a ceiling of 2 proves nothing when nothing contends).
	if maxSeen < 2 {
		t.Fatalf("maxSeen concurrency = %d; the wave did not contend (test is vacuous)", maxSeen)
	}
	if maxSeen > 2 {
		t.Fatalf("maxSeen concurrency = %d, want <= 2 (slot capacity): admission ceiling not honored", maxSeen)
	}
}

func TestGatewayAdmissionRun_CtxCancelDuringSlotWait(t *testing.T) {
	a := newGatewayAdmission()
	a.slots = make(chan struct{}, 1)
	a.slots <- struct{}{} // hold the only slot: the second caller must wait

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	_, err := a.Run(ctx, "waiter", func(ctx context.Context) (string, error) {
		t.Error("fn ran despite no slot — admission leak")
		return "", errors.New("unreachable")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled while waiting for a slot", err)
	}
}

func TestSaturationBackoff_Capped(t *testing.T) {
	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 250 * time.Millisecond},
		{1, 500 * time.Millisecond},
		{2, time.Second},
		{3, 2 * time.Second}, // cap
		{4, 2 * time.Second}, // still capped
	}
	for _, tc := range tests {
		if got := saturationBackoff(tc.attempt); got != tc.want {
			t.Errorf("saturationBackoff(%d) = %s, want %s", tc.attempt, got, tc.want)
		}
	}
}

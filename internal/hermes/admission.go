// Gateway admission control for the hermes integration.
//
// The Hermes gateway rejects concurrent session/agent runs fleet-wide with an
// HTTP 429 whose body carries "Too many concurrent runs (max 44)". Bunker lane
// ticks that hit the ceiling used to fail outright; this package now names the
// fleet-wide admission ceiling and honors it: gateway-facing launches are
// bounded locally by a semaphore of that size, and a 429 saturation error is
// retried with exponential backoff (capped) instead of failing the tick.
package hermes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// MaxConcurrentGatewayRuns is the Hermes gateway's fleet-wide admission
// ceiling, named verbatim from the rejection body "Too many concurrent runs
// (max 44)". It is not a per-process limit: the gateway enforces it across
// every fleet tenant, so locally we (a) never launch more than this many
// gateway-facing runs concurrently and (b) back off and retry when the shared
// fleet pool is saturated by other tenants.
const MaxConcurrentGatewayRuns = 44

// gatewaySaturationMarker is the load-bearing substring the gateway emits on
// admission rejection. Matching the phrase (not just "429") keeps the
// classifier honest: an unrelated 429 from another layer must NOT be retried
// as a saturation backoff.
const gatewaySaturationMarker = "Too many concurrent runs"

// defaultSaturationRetries bounds how long a saturated tick keeps backing off
// before giving up. Enough to ride out a burst; small enough that a tick never
// burns its whole budget in a retry ladder nobody will unsaturate.
const defaultSaturationRetries = 3

// saturationBackoff returns the capped exponential backoff before attempt n
// (0-based) is retried: 250ms, 500ms, 1s, ... capped at 2s.
func saturationBackoff(attempt int) time.Duration {
	d := 250 * time.Millisecond << uint(attempt)
	if d > 2*time.Second {
		d = 2 * time.Second
	}
	return d
}

// isGatewaySaturation reports whether err (or the gateway response text in
// output) is the concurrent-runs saturation rejection. Normal errors are never
// classified as saturation, and nil is never classified at all.
func isGatewaySaturation(err error, output string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	combined := output
	if err != nil {
		combined = strings.Join([]string{err.Error(), output}, " ")
	}
	return strings.Contains(combined, gatewaySaturationMarker) || strings.Contains(combined, fmt.Sprintf("(max %d)", MaxConcurrentGatewayRuns))
}

// gatewayAdmission bounds concurrent gateway-facing runs to
// MaxConcurrentGatewayRuns and turns 429 saturation rejections into a bounded
// backoff/retry ladder instead of a failed tick.
type gatewayAdmission struct {
	// slots caps the number of concurrent launches. Initialized from
	// MaxConcurrentGatewayRuns.
	slots chan struct{}

	// maxAttempts is the retry budget per launch (initial call + retries).
	maxAttempts int

	// retrySleep drains the saturation backoff, cancellable via ctx.
	retrySleep func(ctx context.Context, d time.Duration) error

	once sync.Once
}

// newGatewayAdmission builds the admission controller for the package's
// gateway-facing seam. The ceiling comes from MaxConcurrentGatewayRuns — never
// a hand-argued second number.
func newGatewayAdmission() *gatewayAdmission {
	return &gatewayAdmission{
		slots:       make(chan struct{}, MaxConcurrentGatewayRuns),
		maxAttempts: 1 + defaultSaturationRetries,
		retrySleep:  sleepBackoff,
	}
}

// sleepBackoff waits d or until ctx is done; ctx wins.
func sleepBackoff(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *gatewayAdmission) acquire(ctx context.Context) error {
	select {
	case a.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *gatewayAdmission) release() { <-a.slots }

// Run executes one gateway-facing run (fn yields a response body string and an
// error) under the admission ceiling:
//
//   - at most MaxConcurrentGatewayRuns launches run concurrently;
//   - a "Too many concurrent runs (max 44)" rejection is retried up to
//     maxAttempts with capped exponential backoff (admission defer), NOT
//     returned to the caller while budget remains;
//   - a retry budget exhausted or a cancellation fails LOUDLY with the
//     saturation cause named;
//   - every other error is returned immediately — a normal failure must never
//     be swallowed by the saturation path.
func (a *gatewayAdmission) Run(ctx context.Context, label string, fn func(ctx context.Context) (string, error)) (string, error) {
	a.once.Do(func() {}) // reserved: no lazy init needed today (fixed geometry)

	if err := a.acquire(ctx); err != nil {
		return "", fmt.Errorf("gateway run %q: acquire admission slot: %w", label, err)
	}
	defer a.release()

	var lastOut, lastErr string
	for attempt := 0; attempt < a.maxAttempts; attempt++ {
		out, err := fn(ctx)
		if err == nil {
			return out, nil
		}
		lastOut, lastErr = out, err.Error()
		if !isGatewaySaturation(err, out) {
			return out, fmt.Errorf("gateway run %q: %w", label, err)
		}
		if attempt == a.maxAttempts-1 {
			break
		}
		if serr := a.retrySleep(ctx, saturationBackoff(attempt)); serr != nil {
			return out, fmt.Errorf("gateway run %q: saturation backoff cancelled: %w (last error: %v)", label, serr, err)
		}
	}
	return lastOut, fmt.Errorf("gateway run %q: gateway admission saturated (Too many concurrent runs, max %d) after %d attempts: %v",
		label, MaxConcurrentGatewayRuns, a.maxAttempts, lastErr)
}

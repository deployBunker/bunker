package agent

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/deployBunker/bunker/internal/resource"
)

// TestTTLReaper_PersistMarking is the SURF-020 (SURF-010 AC3) table-driven
// proof of the no-expiry marking: the expiry sweep must SKIP a persist-marked
// agent no matter what expiry its record carries, and must STILL destroy an
// unmarked agent whose expiry has lapsed — the marking must not mask the
// normal reaping path.
//
// The persist-marked + lapsed-expiry rows are the decisive ones: the record's
// ExpiresAt is in the past and non-zero, so the ONLY reason the agent survives
// is the Persist marking branch in reapExpiredAgents.
func TestTTLReaper_PersistMarking(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name        string
		persistent  bool
		expiresAt   time.Time
		wantTracked bool
	}{
		{
			name:        "persist-marked agent with a lapsed expiry survives the sweep",
			persistent:  true,
			expiresAt:   now.Add(-2 * time.Hour),
			wantTracked: true,
		},
		{
			name:        "unmarked agent with a lapsed expiry is destroyed",
			persistent:  false,
			expiresAt:   now.Add(-2 * time.Hour),
			wantTracked: false,
		},
		{
			name:        "persist-marked agent with zero expiry survives",
			persistent:  true,
			expiresAt:   time.Time{},
			wantTracked: true,
		},
		{
			name:        "unmarked agent with zero expiry survives (adopted-record path)",
			persistent:  false,
			expiresAt:   time.Time{},
			wantTracked: true,
		},
		{
			name:        "persist-marked agent with a future expiry survives",
			persistent:  true,
			expiresAt:   now.Add(time.Hour),
			wantTracked: true,
		},
		{
			name:        "unmarked agent with a future expiry survives",
			persistent:  false,
			expiresAt:   now.Add(time.Hour),
			wantTracked: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := df63Manager(t, nil)

			id := "surf020-" + strings.ReplaceAll(tc.name, " ", "-")
			rec := &resource.AgentRecord{
				AgentID:    id,
				Status:     "running",
				CreatedAt:  now.Add(-6 * time.Hour),
				ExpiresAt:  tc.expiresAt,
				Persistent: tc.persistent,
			}
			if err := m.tracker.Register(rec); err != nil {
				t.Fatalf("register agent: %v", err)
			}

			m.reapExpiredAgents()

			stillTracked := m.tracker.Get(id) != nil
			if stillTracked != tc.wantTracked {
				t.Fatalf("after the sweep the agent is tracked=%v, want %v (persistent=%v, expires_at=%v)",
					stillTracked, tc.wantTracked, tc.persistent, tc.expiresAt)
			}
		})
	}
}

// TestTTLReaper_PersistSkipIsLogged pins that the skip is OBSERVABLE: the
// reaper logs the persist-marked skip, so an operator reading daemon logs can
// tell a kept box from a box that merely has not expired yet.
func TestTTLReaper_PersistSkipIsLogged(t *testing.T) {
	var buf bytes.Buffer
	m, _ := df63Manager(t, &buf)

	rec := &resource.AgentRecord{
		AgentID:    "surf020-logged",
		Status:     "running",
		CreatedAt:  time.Now().Add(-6 * time.Hour),
		ExpiresAt:  time.Now().Add(-time.Minute),
		Persistent: true,
	}
	if err := m.tracker.Register(rec); err != nil {
		t.Fatalf("register agent: %v", err)
	}

	m.reapExpiredAgents()

	if m.tracker.Get("surf020-logged") == nil {
		t.Fatal("persist-marked agent was destroyed by the sweep")
	}
	if !strings.Contains(buf.String(), "persist-marked") {
		t.Fatalf("the persist skip is not on the record; log:\n%s", buf.String())
	}
}

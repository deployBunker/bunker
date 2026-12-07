package agent

// ── BUNKER-001: runtime-apply slice knobs via set-property (systemd-257) ────
//
// Live-instrumented root cause (bunker-las-03, systemd 257.13, 2026-12-06):
// after applyUserSliceLimits writes the drop-in and daemon-reload returns,
// `systemctl show` reports the drop-in values while the LIVE cgroup files
// (memory.swap.max / memory.high) still read "max" on every read of the
// convergence window — the reload-only path never materializes slice
// properties for an already-active slice on systemd-257 hosts. A/B on the
// same host: `systemctl set-property <slice> Name=Value …` lands the cgroup
// files IMMEDIATELY. (bunker-mvp, systemd 255, converges from the drop-in
// alone — DF-BUNKER-67's budget was measured there.)
//
// The tests here pin the additive fix at three levels — all hermetic, no
// root, no real systemd:
//
//  1. TestBUNKER001_ApplyIssuesSetPropertyAfterReload — the apply path
//     issues `systemctl set-property <slice> <knob pairs…>` through the
//     sliceApplySystemctl seam, with the EXACT argv built from the SAME
//     sliceKnobs the drop-in content was rendered from, AFTER the
//     daemon-reload leg.
//
//  2. TestBUNKER001_SetPropertyFailureIsWarningOnly — a non-zero
//     set-property exit does NOT fail the stage: content is still returned,
//     error is nil (reload failure semantics unchanged: still
//     errSliceApplyWrite-wrapped, content riding along).
//
//  3. TestBUNKER001_RevertInRollbackCleanup — removeUserSliceLimits issues
//     `systemctl revert <slice>` through the same seam (set-property
//     persists system.control, which the RemoveAll of the drop-in dir never
//     touches), best-effort: a non-zero revert exit never fails the cleanup.

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// bunker001FakeCtl is the recording fake the BUNKER-001 tests drive. It
// accepts every verb, records the full argv of each call, and can refuse
// set-property / revert on demand.
type bunker001FakeCtl struct {
	mu           sync.Mutex
	calls        []string
	failSetProp  bool
	failRevert   bool
	reloadsSeen  int
	setPropsSeen int
}

func (f *bunker001FakeCtl) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.TrimSpace(name + " " + strings.Join(args, " "))
	f.calls = append(f.calls, line)
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "daemon-reload":
		f.reloadsSeen++
	case "set-property":
		f.setPropsSeen++
		if f.failSetProp {
			return []byte("systemctl: set-property refused by test"), errors.New("exit status 1")
		}
	case "revert":
		if f.failRevert {
			return []byte("systemctl: revert refused by test"), errors.New("exit status 1")
		}
	}
	return []byte(""), nil
}

func (f *bunker001FakeCtl) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// bunker001StubSlice applies the knob set BUNKER-001 asserts on: the
// containment pair the landing check verifies (swap barred + a memory.high
// cushion), exactly as a live host would carry them.
var bunker001Knobs = []SystemdKnob{
	{Name: "MemorySwapMax", Value: "0"},
	{Name: "MemoryHigh", Value: "8388608"},
}

// bunker001SliceFixture isolates the systemd unit dir and returns the user
// the apply path drives.
func bunker001SliceFixture(t *testing.T) *user.User {
	t.Helper()
	prevDir := systemdUnitDirRoot
	systemdUnitDirRoot = t.TempDir()
	t.Cleanup(func() { systemdUnitDirRoot = prevDir })
	return &user.User{Username: "bunker-b001", Uid: "4242", Gid: "4242", HomeDir: "/home/bunker-b001"}
}

// bunker001StubCtl installs run (typically fake.run) on the seam. The
// parameter is the run function itself so the INT-CI-37 fake can be reused
// for the reload-failure arm.
func bunker001StubCtl(t *testing.T, run func(ctx context.Context, name string, args ...string) ([]byte, error)) {
	t.Helper()
	prev := sliceApplySystemctl
	sliceApplySystemctl = run
	t.Cleanup(func() { sliceApplySystemctl = prev })
}

// 1. the exact argv, after the reload leg, from the SAME knob slice
func TestBUNKER001_ApplyIssuesSetPropertyAfterReload(t *testing.T) {
	u := bunker001SliceFixture(t)
	fake := &bunker001FakeCtl{}
	bunker001StubCtl(t, fake.run)

	content, err := applyUserSliceLimits(context.Background(), u, 2.0, 4<<30, 0, 0, 0, bunker001Knobs, testLogger())
	if err != nil {
		t.Fatalf("a healthy apply failed: %v", err)
	}

	calls := fake.snapshot()
	if len(calls) != 2 {
		t.Fatalf("the apply issued %d seam calls, want exactly 2 (daemon-reload then set-property): %v", len(calls), calls)
	}
	wantReload := "systemctl daemon-reload"
	wantSetProp := "systemctl set-property user-4242.slice MemorySwapMax=0 MemoryHigh=8388608"
	if calls[0] != wantReload {
		t.Fatalf("call 1 = %q, want %q (the reload leg must run first)", calls[0], wantReload)
	}
	if calls[1] != wantSetProp {
		t.Fatalf("call 2 = %q, want %q (one arg per knob pair, from the SAME sliceKnobs)", calls[1], wantSetProp)
	}

	// The drop-in content is what was written to disk AND returned — the
	// set-property argv must be built from the same knob pairs.
	conf, err := os.ReadFile(filepath.Join(userSliceDropinDir(u.Uid), "50-bunker.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range bunker001Knobs {
		pair := k.Name + "=" + k.Value
		if !strings.Contains(content, pair) || !strings.Contains(string(conf), pair) {
			t.Fatalf("knob pair %s missing from the returned content/drop-in: content=%q conf=%q", pair, content, string(conf))
		}
	}
	if !strings.Contains(content, "MemorySwapMax=0") {
		t.Fatalf("content lost the containment knob: %q", content)
	}
}

// 2. a non-zero set-property exit does not fail the stage; reload failure
// semantics stay untouched
func TestBUNKER001_SetPropertyFailureIsWarningOnly(t *testing.T) {
	u := bunker001SliceFixture(t)

	t.Run("set-property failure: nil error, content returned", func(t *testing.T) {
		fake := &bunker001FakeCtl{failSetProp: true}
		bunker001StubCtl(t, fake.run)

		content, err := applyUserSliceLimits(context.Background(), u, 2.0, 4<<30, 0, 0, 0, bunker001Knobs, testLogger())
		if err == nil && !strings.Contains(content, "MemorySwapMax=0") {
			t.Fatalf("degradable write leg lost its content return: %q", content)
		}
		if err != nil {
			t.Fatalf("a failed set-property must not fail the stage: %v", err)
		}
		if fake.setPropsSeen != 1 {
			t.Fatalf("the set-property leg ran %d times, want 1: %v", fake.setPropsSeen, fake.snapshot())
		}
	})

	t.Run("reload failure is still the loud degradable write error", func(t *testing.T) {
		fake := &intci37FakeCtl{denyNext: 1}
		bunker001StubCtl(t, fake.run)

		content, err := applyUserSliceLimits(context.Background(), u, 2.0, 4<<30, 0, 0, 0, bunker001Knobs, testLogger())
		if err == nil {
			t.Fatal("a failed daemon-reload passed the apply (enforcement weakened)")
		}
		if !errors.Is(err, errSliceApplyWrite) {
			t.Fatalf("reload failure is not marked degradable: %v", err)
		}
		if !strings.Contains(content, "MemorySwapMax=0") {
			t.Fatalf("the reload failure return lost the content: %q", content)
		}
		// The set-property leg must NOT have run behind a failed reload.
		if fake.reloads < 1 || strings.Contains(strings.Join(fake.calls, "|"), "set-property") {
			t.Fatalf("a set-property call followed a failed reload — the legs are mis-ordered: %v", fake.calls)
		}
	})
}

// 3. the rollback cleanup issues revert, best-effort
func TestBUNKER001_RevertInRollbackCleanup(t *testing.T) {
	prevDir := systemdUnitDirRoot
	root := t.TempDir()
	systemdUnitDirRoot = root
	t.Cleanup(func() { systemdUnitDirRoot = prevDir })

	prevLookup := lookupAgentUser
	lookupAgentUser = func(username string) (*user.User, error) {
		return &user.User{Username: username, Uid: "1001", Gid: "1001", HomeDir: "/home/" + username}, nil
	}
	t.Cleanup(func() { lookupAgentUser = prevLookup })

	dropinDir := userSliceDropinDir("1001")

	t.Run("revert argv is issued through the seam, before the dir removal", func(t *testing.T) {
		if err := os.MkdirAll(dropinDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dropinDir, "50-bunker.conf"), []byte("[Slice]\nMemorySwapMax=0\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		fake := &bunker001FakeCtl{}
		bunker001StubCtl(t, fake.run)

		if err := removeUserSliceLimits(context.Background(), "b001", testLogger()); err != nil {
			t.Fatalf("a clean cleanup failed: %v", err)
		}
		calls := fake.snapshot()
		if len(calls) != 1 || calls[0] != "systemctl revert user-1001.slice" {
			t.Fatalf("cleanup issued %v, want exactly [systemctl revert user-1001.slice]", calls)
		}
		if _, err := os.Stat(dropinDir); !os.IsNotExist(err) {
			t.Fatalf("the drop-in dir survived cleanup (err %v)", err)
		}
	})

	t.Run("a non-zero revert exit never fails the cleanup", func(t *testing.T) {
		if err := os.MkdirAll(dropinDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dropinDir, "50-bunker.conf"), []byte("[Slice]\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		fake := &bunker001FakeCtl{failRevert: true}
		bunker001StubCtl(t, fake.run)

		if err := removeUserSliceLimits(context.Background(), "b001", testLogger()); err != nil {
			t.Fatalf("a failed revert must not fail the rollback cleanup: %v", err)
		}
		if _, err := os.Stat(dropinDir); !os.IsNotExist(err) {
			t.Fatalf("the drop-in dir survived the cleanup with a failed revert (err %v)", err)
		}
	})
}

package agent

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// TestRemoveUserSliceLimitsDoesNotDaemonReload is the INT-CI-100 regression:
// teardown used to remove the drop-in and then immediately run a full
// `systemctl daemon-reload`. On bunker-mvp that reload took 15s and expired
// the rollback step every single destroy (the log line was
// `daemon-reload after slice cleanup failed`), adding ~345s to the root suite
// for a unit that the following userdel / cgroup teardown removes anyway.
//
// This test drives the real function through a PATH stub and asserts the
// subprocess is never launched. It is non-root: lookupAgentUser and
// systemdUnitDirRoot are the existing package seams.
func TestRemoveUserSliceLimitsDoesNotDaemonReload(t *testing.T) {
	const uid = "61337"

	prevLookup := lookupAgentUser
	lookupAgentUser = func(username string) (*user.User, error) {
		return &user.User{Uid: uid, Username: username}, nil
	}
	t.Cleanup(func() { lookupAgentUser = prevLookup })

	prevRoot := systemdUnitDirRoot
	systemdUnitDirRoot = t.TempDir()
	t.Cleanup(func() { systemdUnitDirRoot = prevRoot })

	dropinDir := userSliceDropinDir(uid)
	if err := os.MkdirAll(dropinDir, 0o755); err != nil {
		t.Fatalf("create drop-in dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "50-bunker.conf"), []byte("[Slice]\nCPUQuota=200%\n"), 0o644); err != nil {
		t.Fatalf("write drop-in: %v", err)
	}

	// Record every systemctl invocation; the pre-fix code runs
	// `systemctl daemon-reload` here and the stub logs that exact call.
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "systemctl.log")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$SYSTEMCTL_LOG\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "systemctl"), []byte(stub), 0o755); err != nil {
		t.Fatalf("write systemctl stub: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SYSTEMCTL_LOG", logPath)

	if err := removeUserSliceLimits(context.Background(), "intci100", testLogger()); err != nil {
		t.Fatalf("removeUserSliceLimits: %v", err)
	}
	if _, err := os.Stat(dropinDir); !os.IsNotExist(err) {
		t.Errorf("drop-in dir survived cleanup: %v", err)
	}
	out, err := os.ReadFile(logPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read systemctl log: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "" {
		t.Errorf("teardown must not run systemctl (daemon-reload is 15s of pure destroy cost on bunker-mvp); invoked: %q", got)
	}
}

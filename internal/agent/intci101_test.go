package agent

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// intci101SystemdRunScript returns a shell script for the systemd-run stub:
// the first invocation exits 1 with the exact transient timeout phrase;
// subsequent invocations succeed.
func intci101SystemdRunScript(record, attemptFile string) string {
	return "#!/bin/sh\n" +
		"printf '%s\\n' \"$(basename \"$0\") $*\" >> " + record + "\n" +
		"attempt=0\n" +
		"if [ -f \"" + attemptFile + "\" ]; then\n" +
		"    attempt=$(cat \"" + attemptFile + "\")\n" +
		"fi\n" +
		"attempt=$((attempt + 1))\n" +
		"echo \"$attempt\" > \"" + attemptFile + "\"\n" +
		"case \"$attempt\" in\n" +
		"    1) echo \"Failed to start transient service unit: Connection timed out\" >&2; exit 1;;\n" +
		"    *) exit 0;;\n" +
		"esac\n"
}

// intci101StubBinary writes a shell stub to binDir/<name> that records every
// argv line to <record> and exits with the supplied status code.
func intci101StubBinary(t *testing.T, binDir, record, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// intci101DefaultStubs installs systemd-run, systemctl, and pgrep stubs in
// binDir. systemd-run uses the supplied script; systemctl and pgrep succeed /
// report no match so resetStaleDockerdUnit runs cleanly and quickly.
func intci101DefaultStubs(t *testing.T, binDir, record, systemdRunBody string) {
	t.Helper()
	intci101StubBinary(t, binDir, record, "systemd-run", systemdRunBody)
	intci101StubBinary(t, binDir, record, "systemctl",
		"printf '%s\\n' \"$(basename \"$0\") $*\" >> "+record+"\n"+
			"case \"$(basename \"$0\")\" in pgrep) exit 1;; esac\nexit 0\n")
	intci101StubBinary(t, binDir, record, "pgrep",
		"printf '%s\\n' \"$(basename \"$0\") $*\" >> "+record+"\nexit 1\n")
}

func TestStartRootlessDockerd_RetriesTransientTimeout(t *testing.T) {
	stateDir := t.TempDir()
	record := filepath.Join(stateDir, "calls")
	attemptFile := filepath.Join(stateDir, "systemd-run-attempt")

	binDir := t.TempDir()
	intci101DefaultStubs(t, binDir, record, intci101SystemdRunScript(record, attemptFile))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

	out, err := startRootlessDockerd(
		context.Background(),
		"bunker-docker-agent-a",
		"bunker-agent-a",
		[]string{"--unit=bunker-docker-agent-a", "dockerd-rootless.sh"},
		nil,
		logger,
	)
	if err != nil {
		t.Fatalf("expected transient timeout to be retried and succeed; got error: %v (output: %s)", err, string(out))
	}

	raw, readErr := os.ReadFile(record)
	if readErr != nil {
		t.Fatalf("no commands were issued: %v", readErr)
	}
	got := string(raw)

	// Two systemd-run invocations: first fails with transient timeout,
	// second succeeds.
	if strings.Count(got, "systemd-run") != 2 {
		t.Errorf("expected 2 systemd-run attempts for transient retry, got:\n%s", got)
	}

	// A stale-unit reset (systemctl stop/disable/reset-failed + pgrep) must
	// have been issued before the second attempt.
	for _, want := range []string{
		"systemctl stop bunker-docker-agent-a",
		"systemctl disable bunker-docker-agent-a",
		"systemctl reset-failed bunker-docker-agent-a",
		"pgrep -u bunker-agent-a -f dockerd",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("stale-unit reset missing %q in calls:\n%s", want, got)
		}
	}
}

func TestStartRootlessDockerd_NonTransientFailure(t *testing.T) {
	binDir := t.TempDir()
	record := filepath.Join(t.TempDir(), "calls")
	intci101DefaultStubs(t, binDir, record,
		"printf '%s\\n' \"$(basename \"$0\") $*\" >> "+record+"\n"+
			"echo 'some other failure' >&2\nexit 1\n")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

	out, err := startRootlessDockerd(
		context.Background(),
		"bunker-docker-agent-a",
		"bunker-agent-a",
		[]string{"--unit=bunker-docker-agent-a", "dockerd-rootless.sh"},
		nil,
		logger,
	)
	if err == nil {
		t.Fatal("expected non-transient failure to be returned immediately")
	}
	if !strings.Contains(string(out), "some other failure") {
		t.Errorf("expected preserved output, got: %s", string(out))
	}

	raw, readErr := os.ReadFile(record)
	if readErr != nil {
		t.Fatalf("no commands were issued: %v", readErr)
	}
	if strings.Count(string(raw), "systemd-run") != 1 {
		t.Errorf("expected exactly 1 systemd-run attempt for non-transient failure, got:\n%s", string(raw))
	}
}

func TestStartRootlessDockerd_ExhaustedTransientFailures(t *testing.T) {
	binDir := t.TempDir()
	record := filepath.Join(t.TempDir(), "calls")
	intci101DefaultStubs(t, binDir, record,
		"printf '%s\\n' \"$(basename \"$0\") $*\" >> "+record+"\n"+
			"echo 'Failed to start transient service unit: Connection timed out' >&2\nexit 1\n")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

	out, err := startRootlessDockerd(
		context.Background(),
		"bunker-docker-agent-a",
		"bunker-agent-a",
		[]string{"--unit=bunker-docker-agent-a", "dockerd-rootless.sh"},
		nil,
		logger,
	)
	if err == nil {
		t.Fatal("expected exhausted transient failures to return error")
	}
	if !strings.Contains(string(out), "Failed to start transient service unit: Connection timed out") {
		t.Errorf("expected preserved output from exhausting attempt, got: %s", string(out))
	}

	raw, readErr := os.ReadFile(record)
	if readErr != nil {
		t.Fatalf("no commands were issued: %v", readErr)
	}
	if strings.Count(string(raw), "systemd-run") != 3 {
		t.Errorf("expected 3 systemd-run attempts after exhaustion, got:\n%s", string(raw))
	}
}

func TestStartRootlessDockerd_SucceedsOnFirstAttempt(t *testing.T) {
	binDir := t.TempDir()
	record := filepath.Join(t.TempDir(), "calls")
	intci101DefaultStubs(t, binDir, record,
		"printf '%s\\n' \"$(basename \"$0\") $*\" >> "+record+"\nexit 0\n")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

	out, err := startRootlessDockerd(
		context.Background(),
		"bunker-docker-agent-a",
		"bunker-agent-a",
		[]string{"--unit=bunker-docker-agent-a", "dockerd-rootless.sh"},
		nil,
		logger,
	)
	if err != nil {
		t.Fatalf("expected success on first attempt; got error: %v (output: %s)", err, string(out))
	}

	raw, readErr := os.ReadFile(record)
	if readErr != nil {
		t.Fatalf("no commands were issued: %v", readErr)
	}
	if strings.Count(string(raw), "systemd-run") != 1 {
		t.Errorf("expected 1 systemd-run attempt for immediate success, got:\n%s", string(raw))
	}
}

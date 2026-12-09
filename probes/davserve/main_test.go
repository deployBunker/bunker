package main

import (
	"bufio"
	"flag"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// helperEnv marks the child process the main() tests spawn (the classic Go
// os/exec helper-process pattern): the child is the SAME coverage-instrumented
// test binary re-executed, so main()'s statements — flag parsing, option
// resolution, the WATCH line, the signal wait — land in the package profile
// alongside every other test's counters.
const helperEnv = "DAVSERVE_RUN_MAIN"

// TestHelperProcess is the child side: it rebuilds main's flag set from the
// process arguments carried in via the environment (testing's own flags would
// otherwise be re-parsed and rejected) and then calls the REAL main, so the
// exit code, printed URL/ROOT/WATCH lines and coverage all come from the
// genuine entry point.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) == "" {
		t.Skip("helper process for the main() tests only")
	}
	if args := os.Getenv("DAVSERVE_MAIN_ARGS"); args != "" {
		os.Args = strings.Split(args, "\x1f")
		flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	}
	main()
	os.Exit(0)
}

// helperProc is one live child running the real main().
type helperProc struct {
	stdout io.Reader        // the child's stdout (URL=/ROOT=/WATCH= lines)
	stderr *strings.Builder // the child's stderr (refusal messages)
	wait   chan error       // receives the child's wait result
	cmd    *exec.Cmd        // for signalling a serving child
}

// runMainHelper re-executes this test binary as a child that runs main() with
// the given flag arguments. A child killed by the test's cleanup (one that
// never exited on its own) is SIGKILLed rather than left serving.
func runMainHelper(t *testing.T, args ...string) *helperProc {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		helperEnv+"=1",
		"DAVSERVE_MAIN_ARGS="+os.Args[0]+"\x1f"+strings.Join(args, "\x1f"),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	h := &helperProc{stdout: stdout, stderr: stderr, wait: wait, cmd: cmd}
	// A child that never exited on its own (a serving child whose test
	// failed mid-flight) is killed rather than left serving. ProcessState
	// is set exactly once Wait has returned, which also tells us the wait
	// channel has been drained by whoever consumed it.
	t.Cleanup(func() {
		if cmd.ProcessState != nil {
			return
		}
		_ = cmd.Process.Kill()
		if err := <-wait; err != nil {
			// The child was killed by this cleanup, so a non-nil error
			// (typically "signal: killed") is expected; log, don't fail.
			t.Logf("helper killed by cleanup: %v", err)
		}
	})
	return h
}

// waitExit waits for the child to exit on its own and asserts the exit code.
func (h *helperProc) waitExit(t *testing.T, want int) {
	t.Helper()
	if err := <-h.wait; err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("helper did not run: %v\nstderr:\n%s", err, h.stderr.String())
		}
		if ee.ExitCode() != want {
			t.Fatalf("helper exited %d, want %d\nstdout+stderr:\n%s", ee.ExitCode(), want, h.stderr.String())
		}
		return
	}
	if want != 0 {
		t.Fatalf("helper exited 0, want %d", want)
	}
}

// readLines reads the next n stdout lines with a deadline: a serving main()
// prints URL=, ROOT= and WATCH= synchronously before blocking on the signal
// channel, so any hang here is a bug, not a slow server.
func (h *helperProc) readLines(t *testing.T, n int) []string {
	t.Helper()
	lines := make(chan string, n)
	go func() {
		sc := bufio.NewScanner(h.stdout)
		for i := 0; i < n && sc.Scan(); i++ {
			lines <- sc.Text()
		}
	}()
	got := make([]string, 0, n)
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for i := 0; i < n; i++ {
		select {
		case line := <-lines:
			got = append(got, line)
		case <-timer.C:
			t.Fatalf("helper printed only %d of %d expected lines; got %v", len(got), n, got)
		}
	}
	return got
}

// signalInterrupt sends SIGINT, the signal an operator's Ctrl-C produces. No
// settle delay is needed: main() registers its signal.Notify BEFORE printing
// the URL=/ROOT=/WATCH= lines, so once readLines has consumed the WATCH line
// the handler is guaranteed to be in place and the signal cannot fall through
// to the unhandled-signal default.
func (h *helperProc) signalInterrupt(t *testing.T) {
	t.Helper()
	if err := h.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal: %v", err)
	}
}

// TestMainServesTheTree drives the genuine main() with no invalidation flags:
// it must print URL=/ROOT=/WATCH=false, actually serve a file from the tree
// over HTTP, and exit 0 on SIGINT. This is the row that proves the endpoint
// exists on the wire, not just in flags.
func TestMainServesTheTree(t *testing.T) {
	tree := t.TempDir()
	body := "davserve probe body\n"
	if err := os.WriteFile(filepath.Join(tree, "README.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	h := runMainHelper(t, "--root", tree, "--addr", "127.0.0.1:0")

	lines := h.readLines(t, 3)
	if !strings.HasPrefix(lines[0], "URL=") {
		t.Errorf("first line = %q, want URL=<surface>", lines[0])
	}
	if got := lines[1]; got != "ROOT="+tree {
		t.Errorf("ROOT line = %q, want ROOT=%s", got, tree)
	}
	if !strings.Contains(lines[2], "WATCH=false") {
		t.Errorf("WATCH line = %q, want the no-watcher form", lines[2])
	}

	url := strings.TrimPrefix(lines[0], "URL=")
	resp, err := http.Get(url + "/README.md") //nolint:gosec,noctx // probe of a loopback test endpoint
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	served, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(served) != body {
		t.Errorf("GET = status %d body %q, want 200 %q", resp.StatusCode, served, body)
	}

	h.signalInterrupt(t)
	h.waitExit(t, 0)
}

// TestMainWatchOverridesResolve drives the override arm: every invalidation
// flag resolves the surface explicitly and the WATCH line must print exactly
// the values the endpoint obeys — the property that lets a measurement say
// which channel shape it was aimed at.
func TestMainWatchOverridesResolve(t *testing.T) {
	tree := t.TempDir()
	h := runMainHelper(t, "--root", tree, "--addr", "127.0.0.1:0",
		"--watch", "--heartbeat-ms", "1000", "--write-deadline-ms", "500",
		"--max-subscribers", "4", "--subscriber-buffer-events", "8")

	lines := h.readLines(t, 3)
	wantWatch := "WATCH=true heartbeat_ms=1000 write_deadline_ms=500 max_subscribers=4 subscriber_buffer_events=8"
	if lines[2] != wantWatch {
		t.Errorf("WATCH line =\n  %q\nwant\n  %q", lines[2], wantWatch)
	}

	h.signalInterrupt(t)
	h.waitExit(t, 0)
}

// TestMainRefusals is the table of startup refusals: a missing --root, an
// invalidation pair the table does not allow, and an unusable listen address.
// Each must stop the endpoint with the named exit code and say why on stderr,
// rather than silently serving something other than what was asked for.
func TestMainRefusals(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantExit   int
		wantStderr string
	}{
		{
			name:       "a missing --root refuses with exit 2",
			args:       nil,
			wantExit:   2,
			wantStderr: "--root is required",
		},
		{
			name: "an invalidation pair the table refuses stops the endpoint with exit 2",
			// write-deadline must be strictly BELOW the heartbeat.
			args:       []string{"--root", t.TempDir(), "--watch", "--heartbeat-ms", "100", "--write-deadline-ms", "200"},
			wantExit:   2,
			wantStderr: "refusing to start",
		},
		{
			name:       "an unusable listen address exits 1",
			args:       []string{"--root", t.TempDir(), "--addr", "999.0.0.1:0"},
			wantExit:   1,
			wantStderr: "davserve:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := runMainHelper(t, tc.args...)
			h.waitExit(t, tc.wantExit)
			if got := h.stderr.String(); !strings.Contains(got, tc.wantStderr) {
				t.Errorf("stderr = %q, want it to name %q", got, tc.wantStderr)
			}
		})
	}
}

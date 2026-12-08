//go:build linux

package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// captureStdout redirects os.Stdout for the duration of fn and returns what it
// printed. The probe's ok()/fail() report through fmt.Printf, so the assertion
// is on the printed line, not on a return value.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	saved := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = saved }()
	fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rerr := r.Read(buf)
		sb.Write(buf[:n])
		if rerr != nil {
			break
		}
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}
	return sb.String()
}

// TestSpliceRead covers the probe's reader instrument itself: the full bytes of
// a small file, the full bytes of a file larger than one splice/pipe buffer
// (so the drain loop turns more than once), and a loud error for a missing
// path. The clamp defect it exists to measure is asserted by the run() arms,
// not here — this only pins the instrument on healthy inputs.
func TestSpliceRead(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("abcdefgh", 48*1024) // 384 KiB: > the 64 KiB drain buffer
	cases := []struct {
		name    string
		content string
		wantErr bool
	}{
		{name: "small file returns every byte", content: shortBody},
		{name: "multi-chunk file returns every byte", content: big},
		{name: "empty file returns zero and EOF", content: ""},
		{name: "a missing path fails loudly", content: "", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, "splice.txt")
			if tc.wantErr {
				path = filepath.Join(dir, "does-not-exist.txt")
			} else if err := os.WriteFile(path, []byte(tc.content), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			n, err := spliceRead(path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("spliceRead of a missing path = %d bytes, nil error; want an error", n)
				}
				return
			}
			if err != nil {
				t.Fatalf("spliceRead: %v", err)
			}
			if n != int64(len(tc.content)) {
				t.Errorf("spliceRead = %d bytes, want %d", n, len(tc.content))
			}
		})
	}
}

// TestIsMount pins the /proc/mounts check against a REAL mount the test
// environment always has (/proc itself) rather than a fixture, and against
// paths that are not mounts. The space-escaped path documents WHY the escape
// exists (mounts encode spaces as \040 in /proc/mounts) even though this host
// cannot mount a path with a space to assert the positive arm.
func TestIsMount(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		want bool
	}{
		{name: "the /proc mount itself is reported", dir: "/proc", want: true},
		{name: "a plain unmounted temp path is not", dir: t.TempDir(), want: false},
		{name: "an absent path is not", dir: "/nonexistent/bfs025-probe", want: false},
		{name: "a space-bearing path is escaped before matching", dir: "/tmp/has space in it", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := isMount(tc.dir)
			if err != nil {
				t.Fatalf("isMount(%q): %v", tc.dir, err)
			}
			if got != tc.want {
				t.Errorf("isMount(%q) = %v, want %v", tc.dir, got, tc.want)
			}
		})
	}
}

// TestStatusReadBound is the parser table for the owner-facing read_bound
// block: present, malformed, absent, null, and full. The reported=false rows
// are the pre-fix tree's honest shape — absence is a reading, never an error.
func TestStatusReadBound(t *testing.T) {
	writeCache := func(t *testing.T, status string) string {
		t.Helper()
		dir := t.TempDir()
		if status != "" {
			if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(status), 0o644); err != nil {
				t.Fatalf("write status.json: %v", err)
			}
		}
		return dir
	}
	cases := []struct {
		name   string
		status string
		want   bool
		wantB  boundState
	}{
		{
			name:   "a full read_bound block parses with every figure",
			status: `{"read_bound":{"refusals_total":2,"corrections_total":1,"last":"target.txt"}}`,
			want:   true,
			wantB:  boundState{reported: true, refusalsTotal: 2, correctionsTotal: 1, last: "target.txt"},
		},
		{
			name:   "malformed JSON is absent, not an error",
			status: `{"read_bound": {`,
			want:   false,
		},
		{
			name:   "a status document without read_bound is absent",
			status: `{"requests":11}`,
			want:   false,
		},
		{
			name:   "an explicit null read_bound is absent",
			status: `{"read_bound":null}`,
			want:   false,
		},
		{
			name: "a missing status document is absent",
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reported := statusReadBound(writeCache(t, tc.status))
			if reported != tc.want {
				t.Fatalf("reported = %v, want %v", reported, tc.want)
			}
			if got != tc.wantB {
				t.Errorf("boundState = %+v, want %+v", got, tc.wantB)
			}
		})
	}
}

func TestTruncate(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"", 4, ""},
		{"short", 10, "short"},
		{"exactly10!", 10, "exactly10!"},
		{"longer-than-n", 6, "longer"},
	}
	for _, tc := range cases {
		if got := truncate(tc.in, tc.n); got != tc.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

func TestErrnoOf(t *testing.T) {
	if got := errnoOf(nil); got != nil {
		t.Errorf("errnoOf(nil) = %v, want nil", got)
	}
	sentinel := errors.New("EIO")
	if got := errnoOf(sentinel); got != any(sentinel) {
		t.Errorf("errnoOf(err) = %v, want the error itself", got)
	}
}

// TestFailRecordsAndPrints pins the check-failure channel: every fail() appends
// to the shared failures slice (which run() turns into the exit-1 report) AND
// prints a *** FAIL line, while ok() prints without touching failures.
func TestFailRecordsAndPrints(t *testing.T) {
	saved := failures
	defer func() { failures = saved }()
	failures = nil

	out := captureStdout(t, func() {
		fail("a fragment: %d of %d bytes", 5, 82)
		ok("the control read all %d bytes", 82)
	})
	if len(failures) != 1 {
		t.Fatalf("failures = %v after one fail(), want exactly one entry", failures)
	}
	if failures[0] != "a fragment: 5 of 82 bytes" {
		t.Errorf("failure entry = %q, want the formatted message", failures[0])
	}
	for _, want := range []string{"*** FAIL: a fragment: 5 of 82 bytes", "  ok: the control read all 82 bytes"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// helperEnv marks the child process the main() tests spawn (the classic Go
// os/exec helper-process pattern, as used by TestGrantProbeAgainstRealBinary's
// real-binary exec in internal/hostsetup): the child is the SAME test binary
// re-executed, so it re-runs every Test* until it reaches the helper gate.
const helperEnv = "BFS025_RUN_MAIN"

// TestHelperProcess is the child side: it rebuilds main's flag set from the
// process arguments carried in via the environment (testing's own flags would
// otherwise be re-parsed and rejected) and then calls the REAL main, so the
// child's exit code, stdout and coverage all come from the genuine entry
// point.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) == "" {
		t.Skip("helper process for TestMainRunsTheProbe only")
	}
	if args := os.Getenv("BFS025_MAIN_ARGS"); args != "" {
		os.Args = strings.Split(args, "\x1f")
		flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	}
	main()
	os.Exit(0)
}

// runMainHelper re-executes this test binary as a child that runs main() with
// the given flag arguments, and returns its exit code and combined output. The
// child inherits this process's environment, so its own FUSE mount and cache
// live under the caller's temp tree, like any probe run.
func runMainHelper(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		helperEnv+"=1",
		"BFS025_MAIN_ARGS="+os.Args[0]+"\x1f"+strings.Join(args, "\x1f"),
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), string(out)
	}
	t.Fatalf("helper did not run: %v\n%s", err, out)
	return -1, string(out)
}

// skipWithoutFuse gates the arms tests the way the probe itself is gated:
// without /dev/fuse and fusermount(3) there is no arm filesystem to mount.
func skipWithoutFuse(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skipf("/dev/fuse unavailable: %v", err)
	}
	if _, err := exec.LookPath("fusermount3"); err != nil {
		if _, err := exec.LookPath("fusermount"); err != nil {
			t.Skip("no fusermount(3) in PATH: cannot mount the probe's arm filesystem")
		}
	}
}

// TestMainRunsTheProbe drives the genuine main() in a child process: flag
// parsing, the work-dir setup, the full arm sweep on a fixed tree, and the PASS
// banner with exit 0. The child is the same coverage-instrumented test binary,
// so main()'s statements land in the package profile. The exit-2 setup refusals
// (mktemp/work-dir failure) are environment-failure paths a test cannot reach
// without a broken os.
func TestMainRunsTheProbe(t *testing.T) {
	skipWithoutFuse(t)

	code, out := runMainHelper(t, "--work", t.TempDir())
	if code != 0 {
		t.Fatalf("main() exited %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "BFS-025 ARMS: PASS") {
		t.Errorf("main() output missing the PASS banner:\n%s", out)
	}
}

// TestMainRunsTheProbeDefaultWorkDir covers main's other work-dir branch: with
// no --work it must mktemp a fresh directory of its own.
func TestMainRunsTheProbeDefaultWorkDir(t *testing.T) {
	skipWithoutFuse(t)

	code, out := runMainHelper(t) // no --work: main must mktemp its own
	if code != 0 {
		t.Fatalf("main() exited %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "BFS-025 ARMS: PASS") {
		t.Errorf("main() output missing the PASS banner:\n%s", out)
	}
}

// TestMainSetupRefusals covers the exit-2 setup branches: an unusable TMPDIR
// breaks the default mktemp, and a --work that cannot become a directory breaks
// the MkdirAll. Both must refuse with exit 2 before any arm runs.
func TestMainSetupRefusals(t *testing.T) {
	t.Run("unusable TMPDIR refuses the mktemp with exit 2", func(t *testing.T) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(),
			helperEnv+"=1",
			"BFS025_MAIN_ARGS="+os.Args[0],
			"TMPDIR=/nonexistent-bfs025-tmpdir",
		)
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 {
			t.Fatalf("main() with a broken TMPDIR = %v, want exit 2:\n%s", err, out)
		}
		if !strings.Contains(string(out), "mktemp:") {
			t.Errorf("refusal does not name mktemp:\n%s", out)
		}
	})

	t.Run("--work on an existing regular file refuses with exit 2", func(t *testing.T) {
		// MkdirAll happily creates missing parents, so the refusal needs a
		// path that genuinely cannot become a directory: a regular file.
		file := filepath.Join(t.TempDir(), "ordinary-file")
		if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		code, out := runMainHelper(t, "--work", file)
		if code != 2 {
			t.Fatalf("main() with a file as --work exited %d, want 2:\n%s", code, out)
		}
		if !strings.Contains(out, "work dir:") {
			t.Errorf("refusal does not name the work dir:\n%s", out)
		}
	})
}

// TestWriteFailureReport pins the diagnostic report main() prints before its
// exit 1: the ARMS FAIL banner plus one line per recorded check failure.
func TestWriteFailureReport(t *testing.T) {
	saved := failures
	defer func() { failures = saved }()
	failures = []string{"SILENT TRUNCATION: the splice reader received 5 of 82 bytes with rc=0"}

	var buf bytes.Buffer
	writeFailureReport(&buf)
	for _, want := range []string{
		"\nBFS-025 ARMS: FAIL\n",
		"  - SILENT TRUNCATION: the splice reader received 5 of 82 bytes with rc=0\n",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("report missing %q:\n%q", want, buf.String())
		}
	}
}

// overrideProcMounts swaps in a /proc/mounts source for the duration of fn,
// restoring the production read afterwards.
func overrideProcMounts(t *testing.T, content []byte, err error) {
	t.Helper()
	saved := readProcMounts
	readProcMounts = func() ([]byte, error) { return content, err }
	t.Cleanup(func() { readProcMounts = saved })
}

// TestIsMountSourceFailures covers the injection-seam paths a real host cannot
// produce: a mount table that cannot be read claims nothing (no guess), and a
// table that names the directory is reported as a mount.
func TestIsMountSourceFailures(t *testing.T) {
	t.Run("an unreadable mount table claims nothing", func(t *testing.T) {
		overrideProcMounts(t, nil, errors.New("/proc unavailable"))
		got, err := isMount("/any/bfs025/path")
		if err != nil {
			t.Fatalf("isMount: %v", err)
		}
		if got {
			t.Errorf("isMount = true on a failed read, want false")
		}
	})
	t.Run("a table naming the directory is reported", func(t *testing.T) {
		overrideProcMounts(t, []byte("/dev/fuse /mnt/bfs025-leftover fuse rw,nosuid 0 0\n"), nil)
		got, err := isMount("/mnt/bfs025-leftover")
		if err != nil {
			t.Fatalf("isMount: %v", err)
		}
		if !got {
			t.Errorf("isMount = false for a listed mountpoint, want true")
		}
	})
}

// TestRunSetupRefusals drives run()'s pre-mount refusal paths without /dev/fuse:
// every one must stop before any arm runs, with the named reason, and must not
// leave a check failure behind (a refusal is an environment error, not a
// measured defect).
func TestRunSetupRefusals(t *testing.T) {
	setup := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "tree"), 0o755); err != nil {
			t.Fatalf("mkdir tree: %v", err)
		}
		return dir
	}

	t.Run("a tree whose target path is a directory refuses", func(t *testing.T) {
		dir := setup(t)
		// The probe writes tree/target.txt as its first file; a directory
		// already at that path makes the WriteFile refuse.
		if err := os.MkdirAll(filepath.Join(dir, "tree", "target.txt"), 0o755); err != nil {
			t.Fatalf("mkdir target: %v", err)
		}
		if err := run(dir, false); err == nil {
			t.Fatalf("run() with a directory at the target path succeeded, want a refusal")
		}
		if len(failures) != 0 {
			t.Errorf("a setup refusal recorded check failures: %v", failures)
		}
	})

	t.Run("a mountpoint path that cannot be created refuses", func(t *testing.T) {
		dir := setup(t)
		if err := os.WriteFile(filepath.Join(dir, "mnt"), []byte("x"), 0o644); err != nil {
			t.Fatalf("write mnt file: %v", err)
		}
		if err := run(dir, false); err == nil {
			t.Fatalf("run() with a file at the mountpoint path succeeded, want a refusal")
		}
	})

	t.Run("a leftover mount on the mountpoint refuses with the fusermount hint", func(t *testing.T) {
		dir := setup(t)
		mnt := filepath.Join(dir, "mnt")
		overrideProcMounts(t, []byte("fuse "+mnt+" fuse rw,nosuid 0 0\n"), nil)
		err := run(dir, false)
		if err == nil {
			t.Fatalf("run() over a leftover mountpoint succeeded, want a refusal")
		}
		if !strings.Contains(err.Error(), "already a mountpoint") || !strings.Contains(err.Error(), "fusermount") {
			t.Errorf("refusal = %v, want the leftover-mount hint naming fusermount", err)
		}
	})
}

// TestMainReportsFailingArms drives main's diagnostic path: a work dir whose
// tree path cannot be created makes run() refuse, and main must print the ARMS
// FAIL report (banner plus any recorded failures) and exit 1 — the shape an
// operator sees when an arm measures a defect.
func TestMainReportsFailingArms(t *testing.T) {
	work := t.TempDir()
	// MkdirAll cannot make a directory where a regular file stands.
	if err := os.WriteFile(filepath.Join(work, "tree"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write tree file: %v", err)
	}
	code, out := runMainHelper(t, "--work", work)
	if code != 1 {
		t.Fatalf("main() with an unusable tree exited %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, "BFS-025 ARMS: FAIL") {
		t.Errorf("output missing the FAIL banner:\n%s", out)
	}
}

// TestRunArmsPass drives the WHOLE probe in-process: real WebDAV endpoint, real
// FUSE mount, real splice reads, all five arms. On a tree that carries the
// BFS-025 fix every arm passes and run() returns nil; on a tree where the
// truncation defect has come back the arm failures land in `failures` and this
// test fails naming them — it is the regression test for the defect the probe
// studies.
//
// It needs /dev/fuse and fusermount, like the probe itself; without them it
// skips, so the rest of the suite stays hermetic.
func TestRunArmsPass(t *testing.T) {
	skipWithoutFuse(t)

	saved := failures
	defer func() { failures = saved }()
	failures = nil

	err := run(t.TempDir(), false)
	if err != nil {
		t.Fatalf("run() failed: %v (arm failures: %v)", err, failures)
	}
	if len(failures) != 0 {
		t.Errorf("run() passed but recorded %d arm failure(s): %v", len(failures), failures)
	}
}

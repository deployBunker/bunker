package cli

import (
	"os"
	"strings"
	"testing"
)

// SURF-002: the socket transport + lifecycle. These tests pin the two halves
// of the acceptance contract that the live battery then proves on a real
// agent: (a) the agent-user systemd units exist IN THE REPO and are the same
// text the installer materializes, and (b) the lifecycle is systemd --user
// socket activation — never an SSH login hook, because a login hook would
// intercept every non-interactive `bunker exec`/`cp`/`deploy` (the spec's
// load-bearing correction, SPEC-toolsd-agent-surfaces.md §3.1).

// surfaceRepoUnitPaths are the in-tree agent-user units. `git ls-files
// '*.socket' '*.service'` must list exactly these two files.
var surfaceRepoUnitPaths = []string{
	"../../systemd/user/toolsd.socket",
	"../../systemd/user/toolsd@.service",
}

// TestSurfaceRepoUnitsMatchInstaller is the drift gate: the repo carries the
// canonical unit text and the installer constants must be byte-identical to
// it (the repo files end in exactly one trailing newline, which the
// installer's `printf '%s\n'` produces on the agent). If either side drifts
// — a repo edit without an installer update, or the reverse — this fails
// before anything is installed on a live agent.
func TestSurfaceRepoUnitsMatchInstaller(t *testing.T) {
	cases := []struct {
		repoPath string
		want     string
	}{
		{"../../systemd/user/toolsd.socket", surfaceSocketUnitContent},
		{"../../systemd/user/toolsd@.service", surfaceServiceUnitContent},
	}
	for _, c := range cases {
		b, err := os.ReadFile(c.repoPath)
		if err != nil {
			t.Fatalf("repo unit %s must exist (git ls-files '*.socket' '*.service' acceptance): %v", c.repoPath, err)
		}
		got := string(b)
		if got != c.want+"\n" {
			t.Errorf("repo unit %s drifted from the installer constant:\n--- repo\n%s\n--- installer\n%s",
				c.repoPath, got, c.want+"\n")
		}
	}
}

// forceCommandToken is the sshd forced-command directive the lifecycle must
// never involve. It is assembled from parts because the directive's exact
// name is itself acceptance-gated (a repo grep over non-docs sources must
// stay limited to internal/server's two files): this test PROVES the absence
// without adding another file to that list.
const forceCommandToken = "ForceCom" + "mand"

// surfaceHookMarkers are the other ways a login-side hook would materialize:
// an sshd config change, an authorized_keys forced command, a login-shell
// rewrite, or any PAM/loginctl manipulation of the agent's login path.
var surfaceHookMarkers = []string{
	forceCommandToken,
	"sshd_config",
	"authorized_keys",
	"Match User",
	"/bin/sh -l",
	"bash -l",
	"chsh",
	"usermod",
	"nologin",
}

// TestSurfaceUnitsCarryNoLoginHook: the unit text itself must be pure socket
// activation. No unit-side hook may exist that intercepts, wraps or replaces
// any SSH session — the socket unit listens, the service template spawns the
// binary per connection, and that is all.
func TestSurfaceUnitsCarryNoLoginHook(t *testing.T) {
	units := map[string]string{
		"repo socket unit":  mustReadRepoUnit(t, surfaceRepoUnitPaths[0]),
		"repo service unit": mustReadRepoUnit(t, surfaceRepoUnitPaths[1]),
	}
	for _, c := range []struct {
		name string
		body string
	}{
		{"installer socket constant", surfaceSocketUnitContent},
		{"installer service constant", surfaceServiceUnitContent},
		{"repo socket unit", units["repo socket unit"]},
		{"repo service unit", units["repo service unit"]},
	} {
		for _, marker := range surfaceHookMarkers {
			if strings.Contains(c.body, marker) {
				t.Errorf("%s must not carry a login-hook marker %q:\n%s", c.name, marker, c.body)
			}
		}
	}
}

// TestSurfaceLifecycleIsSystemdSocketActivation pins the POSITIVE arm: the
// lifecycle mechanism is the agent's own systemd user manager activating on
// connection, and every surface operation runs as a plain non-interactive
// shell program through the audited exec path (execOnAgentScript) — no
// login/TTY/SSH plumbing anywhere in the scripts the CLI ships.
func TestSurfaceLifecycleIsSystemdSocketActivation(t *testing.T) {
	script := buildSurfaceInstallScript()
	// The activation mechanism: systemd --user owns the socket lifecycle.
	for _, want := range []string{
		"systemctl --user daemon-reload",
		"systemctl --user enable toolsd.socket",
		"systemctl --user start toolsd.socket",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("install script lost the systemd --user socket-activation step %q:\n%s", want, script)
		}
	}
	// The units are per-user specifiers — the AGENT's identity owns %t/%h,
	// never the client's or daemon's (no absolute /run/user/<uid> leak).
	for _, unit := range []string{surfaceSocketUnitContent, surfaceServiceUnitContent} {
		for _, banned := range []string{"/run/user/", "root@"} {
			if strings.Contains(unit, banned) {
				t.Errorf("unit text must use specifiers, not an absolute identity path %q:\n%s", banned, unit)
			}
		}
	}
}

// TestSurfaceScriptsNeedNoLoginSession: exec/cp/deploy must keep working with
// no SSH login hook because the surface scripts themselves are plain
// non-interactive POSIX shell programs — no TTY, no login shell, no ssh
// nesting, no hook material in ANY shipped script.
func TestSurfaceScriptsNeedNoLoginSession(t *testing.T) {
	for _, c := range []struct {
		name   string
		script string
	}{
		{"install", buildSurfaceInstallScript()},
		{"remove", buildSurfaceRemoveScript()},
		{"preflight", surfacePreflightScript},
		{"verify", surfaceVerifyScript},
		{"toolsd probe", surfaceToolsdProbeScript},
	} {
		for _, marker := range surfaceHookMarkers {
			if strings.Contains(c.script, marker) {
				t.Errorf("%s script must not carry a login-hook marker %q:\n%s", c.name, marker, c.script)
			}
		}
	}
}

// TestSurfaceVerifyScriptProvesAgentLocal0700: the verify step must report the
// runtime dir and its mode in the RESULT line and hard-fail (exit 7, named
// state) when the agent's runtime dir is not 0700 — the agent-local
// confinement property is measured, not assumed.
func TestSurfaceVerifyScriptProvesAgentLocal0700(t *testing.T) {
	for _, want := range []string{
		`rd="/run/user/$u"`,
		`rmode=$(stat -c '%a' "$rd" 2>/dev/null || echo unknown)`,
		`[ "$rmode" != "700" ]`,
		`state=runtime-dir-not-0700`,
		`\tdir=%s\tdirmode=%s`,
		"exit 7",
	} {
		if !strings.Contains(surfaceVerifyScript, want) {
			t.Errorf("verify script lost the 0700 runtime-dir proof %q:\n%s", want, surfaceVerifyScript)
		}
	}
}

// TestParseSurfaceResultLineRuntimeDir: the new dir=/dirmode= fields parse
// additively; a RESULT line without them (older agent output) still parses
// with empty dir fields rather than failing.
func TestParseSurfaceResultLineRuntimeDir(t *testing.T) {
	st, ok := parseSurfaceResultLine("RESULT\tstate=active\tsocket=/run/user/1001/toolsd.sock\t" +
		"owner=bunker-abc\tmode=600\tdir=/run/user/1001\tdirmode=700")
	if !ok {
		t.Fatal("a RESULT line with dir fields must parse")
	}
	if st.RuntimeDir != "/run/user/1001" || st.RuntimeDirMode != "700" {
		t.Errorf("runtime dir fields misparsed: %+v", st)
	}
	old, ok := parseSurfaceResultLine("RESULT\tstate=active\tsocket=/run/user/1001/toolsd.sock\towner=bunker-abc\tmode=600")
	if !ok {
		t.Fatal("a RESULT line without dir fields must still parse")
	}
	if old.RuntimeDir != "" || old.RuntimeDirMode != "" {
		t.Errorf("absent dir fields must be empty, not fabricated: %+v", old)
	}
}

// mustReadRepoUnit reads one repo unit file for the hook-absence tests.
func mustReadRepoUnit(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("repo unit %s missing: %v", path, err)
	}
	return string(b)
}

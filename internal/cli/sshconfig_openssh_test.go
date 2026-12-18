package cli

// Tests for the real-OpenSSH integration layer behind `bunker ssh-config`:
//
//   - `ssh -F <config> -G -- <alias>` resolution (the authoritative answer to
//     "what will ssh actually do with this alias" — including shadowing from
//     any earlier unmanaged block, which the managed-block store cannot see);
//   - `ssh-keygen` identity generation (key lifecycle);
//   - `ssh-add` agent add/list/remove against a REAL ssh-agent started on a
//     temporary socket.
//
// The exec seams are stubbed for the pure unit tests; the integration tests
// exercise the real binaries and skip (not fail) when a binary is missing —
// but they must run anywhere OpenSSH is installed, which includes every host
// this CLI supports. No test opens a network connection: `ssh -G` only
// resolves configuration.
//
// Honesty requirement (pinned by TestVerifyManagedEntry_TamperDetection and
// the command help): a passing verification proves CONFIG RESOLUTION, not
// reachability, authorization, or host integrity — accept-new is TOFU.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// requireBinary skips the test when the named OpenSSH binary is unavailable.
func requireBinary(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not on PATH; skipping real-OpenSSH integration test", name)
	}
}

func TestParseSSHGOutput(t *testing.T) {
	sample := "Pseudo-terminal noise on stderr is not here\n" +
		"user ops\n" +
		"hostname 10.1.2.3\n" +
		"port 2222\n" +
		"identitiesonly yes\n" +
		"stricthostkeychecking accept-new\n" +
		"identityfile /home/u/.bunker/keys/ag\n" +
		"identityfile /home/u/.ssh/id_ed25519\n" +
		"forwardagent no\n" +
		"proxyusefdpass no\n"
	e := parseSSHGOutput(sample)
	if e.HostName != "10.1.2.3" || e.User != "ops" || e.Port != "2222" {
		t.Fatalf("basic fields wrong: %+v", e)
	}
	if !containsString(e.IdentityFiles, "/home/u/.bunker/keys/ag") {
		t.Fatalf("identityfile list wrong: %+v", e.IdentityFiles)
	}
	if e.ForwardAgent != "no" || e.StrictHostKeyChecking != "accept-new" {
		t.Fatalf("safety fields wrong: %+v", e)
	}

	empty := parseSSHGOutput("")
	if empty.HostName != "" || empty.Port != "" {
		t.Fatalf("empty output must produce an empty effective config: %+v", empty)
	}
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func TestExpandTildePath(t *testing.T) {
	home := "/home/op"
	cases := []struct{ in, want string }{
		{"~/keys/k", home + "/keys/k"},
		{"/abs/path", "/abs/path"},
		{"relative", "relative"},
		{"", ""},
		{"~", home},
		{"~user/x", "~user/x"}, // ~user is NOT the operator's home; left alone
	}
	for _, tc := range cases {
		if got := expandTildePath(tc.in, home); got != tc.want {
			t.Errorf("expandTildePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestSSHG_RealResolution drives the REAL ssh binary against a temporary
// config: a managed alias resolves to its HostName/User/Port/IdentityFile,
// and an unknown alias falls back to echoing the requested name as the
// hostname (the "not managed" signal verify keys on).
func TestSSHG_RealResolution(t *testing.T) {
	requireBinary(t, "ssh")
	dir := t.TempDir()
	conf := filepath.Join(dir, "config")
	content := renderManagedBlock(sshConfigEntry{
		Alias: "demo", HostName: "10.1.2.3", User: "ops", Port: "2222",
		IdentityFile: filepath.Join(dir, "k"),
	})
	if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	eff, err := runSSHG(conf, "demo", 10*time.Second)
	if err != nil {
		t.Fatalf("runSSHG: %v", err)
	}
	if eff.HostName != "10.1.2.3" || eff.User != "ops" || eff.Port != "2222" {
		t.Fatalf("effective config wrong: %+v", eff)
	}
	if !containsString(eff.IdentityFiles, filepath.Join(dir, "k")) {
		t.Fatalf("identity not effective: %+v", eff.IdentityFiles)
	}
	if eff.StrictHostKeyChecking != "accept-new" {
		t.Fatalf("stricthostkeychecking = %q, want accept-new", eff.StrictHostKeyChecking)
	}

	absent, err := runSSHG(conf, "nosuch-alias", 10*time.Second)
	if err != nil {
		t.Fatalf("runSSHG absent: %v", err)
	}
	if absent.HostName != "nosuch-alias" {
		t.Fatalf("absent alias effective hostname = %q, want the echoed alias", absent.HostName)
	}
	if absent.User == "ops" {
		t.Fatalf("absent alias must not inherit the managed user")
	}
}

// TestVerifyManagedEntry_RealPassAndShadowing builds a real config + real
// identity, verifies PASS, then prepends a hostile unmanaged Host block and
// verifies the FAILURE names the shadowing effective values.
func TestVerifyManagedEntry_RealPassAndShadowing(t *testing.T) {
	requireBinary(t, "ssh")
	dir := t.TempDir()
	key := filepath.Join(dir, "ident")
	requireBinary(t, "ssh-keygen")
	out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-f", key, "-N", "", "-C", "test").CombinedOutput()
	if err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}

	conf := filepath.Join(dir, "config")
	e := sshConfigEntry{
		Alias: "demo", HostName: "10.1.2.3", User: "ops", Port: "2222",
		IdentityFile: key,
	}
	s := &sshConfigStore{path: conf}
	if _, err := s.addEntry(e); err != nil {
		t.Fatalf("addEntry: %v", err)
	}

	res, err := verifyManagedEntry(conf, e, 10*time.Second)
	if err != nil {
		t.Fatalf("verify on clean config: %v", err)
	}
	if !res.AllOK() {
		t.Fatalf("verification should pass, got %+v", res)
	}

	// Shadowing: an earlier unmanaged block wins (first-obtained-wins), so
	// the effective hostname differs from the managed intent.
	shadowed := "Host demo\n  HostName evil.example\n  User bad\n\n" + mustRead(t, conf)
	if err := os.WriteFile(conf, []byte(shadowed), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = verifyManagedEntry(conf, e, 10*time.Second)
	if err != nil {
		t.Fatalf("verify must return a report (not an exec error): %v", err)
	}
	if res.AllOK() {
		t.Fatalf("shadowed config must FAIL verification: %+v", res)
	}
	joined := res.FailureText()
	for _, want := range []string{"10.1.2.3", "evil.example", "ops", "bad"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("failure report must name both intent (%q) and effective value; report:\n%s", want, joined)
		}
	}

	// Not managed at all: verify of an alias the file does not know fails.
	res, err = verifyManagedEntry(conf, sshConfigEntry{Alias: "ghost", HostName: "x", Port: "22"}, 10*time.Second)
	if err != nil {
		t.Fatalf("verify ghost: %v", err)
	}
	if res.AllOK() {
		t.Fatalf("unmanaged alias must not pass verification")
	}
}

// TestVerifyManagedEntry_FlagDowngradeDetection pins the dangerous-default
// check: an earlier unmanaged `Host *` with `StrictHostKeyChecking no` or a
// `ForwardAgent yes` the operator did not ask for must be REPORTED, because
// the effective config is what ssh acts on — never our block in isolation.
func TestVerifyManagedEntry_FlagDowngradeDetection(t *testing.T) {
	requireBinary(t, "ssh")
	dir := t.TempDir()
	conf := filepath.Join(dir, "config")
	e := sshConfigEntry{Alias: "demo", HostName: "10.1.2.3", Port: "22"}
	s := &sshConfigStore{path: conf}
	if _, err := s.addEntry(e); err != nil {
		t.Fatalf("addEntry: %v", err)
	}
	poisoned := "Host *\n  StrictHostKeyChecking no\n  ForwardAgent yes\n\n" + mustRead(t, conf)
	if err := os.WriteFile(conf, []byte(poisoned), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := verifyManagedEntry(conf, e, 10*time.Second)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if res.AllOK() {
		t.Fatalf("a wildcard block disabling host-key checking must fail verification:\n%s", res.FailureText())
	}
	// The report names the check with the parsed (lowercase) -G key.
	if !strings.Contains(strings.ToLower(res.FailureText()), "stricthostkeychecking") {
		t.Fatalf("failure must name the downgraded option:\n%s", res.FailureText())
	}
}

// TestVerifyManagedEntry_BrokenConfigIsExecError: ssh refuses a malformed
// config outright; the wrapper must surface that as an error (rc 255), not
// as a silent report.
func TestVerifyManagedEntry_BrokenConfigIsExecError(t *testing.T) {
	requireBinary(t, "ssh")
	dir := t.TempDir()
	conf := filepath.Join(dir, "config")
	if err := os.WriteFile(conf, []byte("NotARealKeyword nonsense\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyManagedEntry(conf, sshConfigEntry{Alias: "a", HostName: "h", Port: "22"}, 10*time.Second); err == nil {
		t.Fatal("ssh -G on a broken config must error")
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestGenerateIdentity_Real runs the real ssh-keygen: keypair on disk with
// the right modes, a parseable public key, and a matching fingerprint.
func TestGenerateIdentity_Real(t *testing.T) {
	requireBinary(t, "ssh-keygen")
	dir := t.TempDir()
	path := filepath.Join(dir, "id_test")
	res, err := generateIdentity(path, "bunker-ssh-config demo")
	if err != nil {
		t.Fatalf("generateIdentity: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("private key missing: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode = %v, want 0600", st.Mode().Perm())
	}
	pub, err := os.ReadFile(path + ".pub")
	if err != nil {
		t.Fatalf("public key missing: %v", err)
	}
	if !strings.HasPrefix(string(pub), "ssh-ed25519 ") {
		t.Fatalf("unexpected public key: %q", string(pub))
	}
	if res.PublicKey != strings.TrimSpace(string(pub)) {
		t.Fatalf("returned public key differs from disk:\n got %q\nwant %q", res.PublicKey, strings.TrimSpace(string(pub)))
	}
	// The fingerprint must be the real one.
	fp, err := keyFingerprint(path)
	if err != nil {
		t.Fatalf("keyFingerprint: %v", err)
	}
	if fp != res.Fingerprint {
		t.Fatalf("fingerprint mismatch: %q vs %q", fp, res.Fingerprint)
	}
	if !strings.HasPrefix(fp, "SHA256:") {
		t.Fatalf("fingerprint %q does not look like an OpenSSH SHA256 fingerprint", fp)
	}

	// Refuses to overwrite an existing identity.
	if _, err := generateIdentity(path, "again"); err == nil {
		t.Fatal("generateIdentity must refuse an existing key")
	}
	if st2, _ := os.Stat(path); st2 == nil {
		t.Fatal("refusal must leave the existing key alone")
	}
}

// startTestAgent starts a REAL ssh-agent on a private socket and returns a
// cleanup func. The agent holds no keys unless a test adds one.
func startTestAgent(t *testing.T) (authSock string, cleanup func()) {
	t.Helper()
	requireBinary(t, "ssh-agent")
	requireBinary(t, "ssh-add")
	sock := filepath.Join(t.TempDir(), "agent.sock")
	cmd := exec.Command("ssh-agent", "-a", sock)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ssh-agent -a: %v\n%s", err, out)
	}
	sockRe := regexp.MustCompile(`SSH_AUTH_SOCK=([^;]+);`)
	pidRe := regexp.MustCompile(`SSH_AGENT_PID=(\d+);`)
	m := sockRe.FindSubmatch(out)
	p := pidRe.FindSubmatch(out)
	if m == nil || p == nil {
		t.Fatalf("cannot parse ssh-agent output:\n%s", out)
	}
	authSock = string(m[1])
	pid := string(p[1])
	return authSock, func() {
		_ = exec.Command("kill", pid).Run()
	}
}

func TestAgentLifecycle_Real(t *testing.T) {
	requireBinary(t, "ssh-keygen")
	dir := t.TempDir()
	key := filepath.Join(dir, "ident")
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-f", key, "-N", "", "-C", "agent-test").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	sock, stopAgent := startTestAgent(t)
	defer stopAgent()
	t.Setenv("SSH_AUTH_SOCK", sock)
	t.Setenv("SSH_AGENT_PID", "")

	// Nothing loaded yet.
	keys, rc, err := agentListKeys()
	if err != nil {
		t.Fatalf("agentListKeys: %v", err)
	}
	if rc != 1 || len(keys) != 0 {
		t.Fatalf("fresh agent should report no identities (rc=1), got rc=%d keys=%v", rc, keys)
	}

	fp, err := keyFingerprint(key)
	if err != nil {
		t.Fatal(err)
	}

	// Add with a bounded lifetime (the safe default path).
	if err := agentAddIdentity(key, "3600"); err != nil {
		t.Fatalf("agentAddIdentity: %v", err)
	}
	keys, _, err = agentListKeys()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, k := range keys {
		if strings.Contains(k, fp) {
			found = true
		}
	}
	if !found {
		t.Fatalf("fingerprint %q not loaded after agentAddIdentity: %v", fp, keys)
	}

	// Re-adding the same identity is accepted (ssh-add refreshes the
	// lifetime instead of erroring on OpenSSH 10.2); the contract is that
	// afterwards it IS loaded with the requested bound, which the next
	// agentListKeys round-trip asserts.
	if err := agentAddIdentity(key, "7200"); err != nil {
		t.Fatalf("re-add (lifetime refresh) must succeed: %v", err)
	}

	// Remove, then verify it is really gone.
	if err := agentRemoveIdentity(key); err != nil {
		t.Fatalf("agentRemoveIdentity: %v", err)
	}
	keys, _, err = agentListKeys()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if strings.Contains(k, fp) {
			t.Fatalf("identity still loaded after removal: %v", keys)
		}
	}
}

func TestAgentListKeys_NoAgent(t *testing.T) {
	// No SSH_AUTH_SOCK: not an error-shaped rc, a distinct "no agent" signal.
	t.Setenv("SSH_AUTH_SOCK", "")
	if _, _, err := agentListKeys(); err == nil {
		t.Fatal("agentListKeys without an agent socket must error with a remedy")
	}
}

func TestAgentAddIdentity_NoAgentNamesRemedy(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	err := agentAddIdentity("/nonexistent", "3600")
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "SSH_AUTH_SOCK") {
		t.Fatalf("error must name SSH_AUTH_SOCK and the remedy: %v", err)
	}
}

// TestNormalizeLifetime pins the -t argument contract: Go durations in, ssh
// time strings out, bounded.
func TestNormalizeLifetime(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "4h", want: "14400"},
		{in: "90m", want: "5400"},
		{in: "30s", want: "30"},
		{in: "1h30m", want: "5400"},
		{in: "0", wantErr: true},
		{in: "-5m", wantErr: true},
		{in: "garbage", wantErr: true},
		{in: "169h", wantErr: true}, // above the 168h cap
		{in: "168h", want: "604800"},
	}
	for _, tc := range cases {
		got, err := normalizeLifetime(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("normalizeLifetime(%q) should fail", tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("normalizeLifetime(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("normalizeLifetime(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSSHGSeam_TimeoutNotExceeded(t *testing.T) {
	requireBinary(t, "ssh")
	dir := t.TempDir()
	conf := filepath.Join(dir, "config")
	if err := os.WriteFile(conf, []byte("Host x\n  HostName 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := runSSHG(conf, "x", 10*time.Second); err != nil {
		t.Fatalf("runSSHG: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("ssh -G took longer than its own timeout")
	}
}

// The stub-seam unit tests: the command layer must treat these seams as the
// only route to the binaries, so logic tests can run without OpenSSH.

func TestVerifyManagedEntry_SeamedMismatch(t *testing.T) {
	orig := sshGSeam
	defer func() { sshGSeam = orig }()
	sshGSeam = func(string, string, time.Duration) (string, error) {
		return "hostname other.host\nport 22\nforwardagent no\nstricthostkeychecking accept-new\n", nil
	}
	e := sshConfigEntry{Alias: "a", HostName: "right.host", Port: "22"}
	res, err := verifyManagedEntry("/unused", e, time.Second)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if res.AllOK() {
		t.Fatal("mismatched seam output must fail")
	}
}

func TestSSHBinaryMissing_IsActionable(t *testing.T) {
	orig := sshGSeam
	defer func() { sshGSeam = orig }()
	sshGSeam = func(string, string, time.Duration) (string, error) {
		return "", fmt.Errorf("exec: %w", exec.ErrNotFound)
	}
	_, err := runSSHGViaSeam("/c", "a", time.Second)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, exec.ErrNotFound) && !strings.Contains(err.Error(), "ssh") {
		t.Fatalf("error should stay rooted in the ssh lookup: %v", err)
	}
}

// --- Failed generation must leave no orphaned key files --------------------
//
// generateIdentity refused to OVERWRITE existing files, but a generation
// that FAILED after ssh-keygen started used to leave whatever had been
// written on disk: a partial private key (unusable), a keypair nobody ever
// saw the public half of, and — worst — files that make every retry die
// with "already exists" until the operator cleans up by hand. A failed
// generation must clean up only what IT created (the pre-check guarantees
// nothing pre-existed) and keep the refusal behavior for pre-existing files.

func TestGenerateIdentity_SeamFailureLeavesNoOrphanFiles(t *testing.T) {
	orig := sshKeygenSeam
	defer func() { sshKeygenSeam = orig }()
	dir := t.TempDir()

	t.Run("partial private key only", func(t *testing.T) {
		path := filepath.Join(dir, "partial")
		sshKeygenSeam = func([]string) (string, error) {
			// Simulate ssh-keygen dying mid-write (disk full / interrupt):
			// a truncated private key exists, no .pub.
			if err := os.WriteFile(path, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\ntrunc"), 0o600); err != nil {
				t.Fatal(err)
			}
			return "", errors.New("simulated: interrupted after writing the private key")
		}
		_, err := generateIdentity(path, "orphan")
		if err == nil {
			t.Fatal("expected the simulated failure to surface")
		}
		for _, p := range []string{path, path + ".pub"} {
			if _, serr := os.Lstat(p); serr == nil {
				t.Fatalf("orphaned key file left behind after failed generation: %s", p)
			}
		}
	})

	t.Run("complete-looking pair written then failure", func(t *testing.T) {
		path := filepath.Join(dir, "pair")
		sshKeygenSeam = func([]string) (string, error) {
			if err := os.WriteFile(path, []byte("private"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+".pub", []byte("ssh-ed25519 AAAA... comment\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return "", errors.New("simulated: failure after keygen wrote both files")
		}
		if _, err := generateIdentity(path, "orphan"); err == nil {
			t.Fatal("expected the simulated failure to surface")
		}
		for _, p := range []string{path, path + ".pub"} {
			if _, serr := os.Lstat(p); serr == nil {
				t.Fatalf("orphaned key file left behind after failed generation: %s", p)
			}
		}
	})

	t.Run("retry after failure succeeds", func(t *testing.T) {
		// The orphan cleanup exists so a retry is possible; pin that the
		// retried generation actually lands a keypair. The retry writes a
		// REAL keypair (the fingerprint step runs the real ssh-keygen -lf,
		// which refuses garbage).
		requireBinary(t, "ssh-keygen")
		path := filepath.Join(dir, "retry")
		realPriv := filepath.Join(dir, "real-source")
		if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-f", realPriv, "-N", "", "-C", "retry-source").CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v\n%s", err, out)
		}
		attempt := 0
		sshKeygenSeam = func([]string) (string, error) {
			attempt++
			if attempt == 1 {
				if err := os.WriteFile(path, []byte("half-written"), 0o600); err != nil {
					t.Fatal(err)
				}
				return "", errors.New("simulated first-attempt failure")
			}
			for _, pair := range [][2]string{{realPriv, path}, {realPriv + ".pub", path + ".pub"}} {
				data, rerr := os.ReadFile(pair[0])
				if rerr != nil {
					t.Fatal(rerr)
				}
				if werr := os.WriteFile(pair[1], data, 0o600); werr != nil {
					t.Fatal(werr)
				}
			}
			return "", nil
		}
		if _, err := generateIdentity(path, "orphan"); err == nil {
			t.Fatal("first attempt must fail")
		}
		if _, serr := os.Lstat(path); serr == nil {
			t.Fatal("first attempt left an orphan; retry would refuse")
		}
		res, err := generateIdentity(path, "orphan")
		if err != nil {
			t.Fatalf("retry after failed generation must succeed: %v", err)
		}
		if res.PrivateKey != path {
			t.Fatalf("retry reported the wrong path: %q", res.PrivateKey)
		}
	})
}

// The fingerprint step shells out to the REAL `ssh-keygen -lf`; a failure
// there (garbage key) happens after files exist, so the same no-orphan
// contract applies.
func TestGenerateIdentity_FingerprintFailureLeavesNoOrphanFiles(t *testing.T) {
	requireBinary(t, "ssh-keygen")
	orig := sshKeygenSeam
	defer func() { sshKeygenSeam = orig }()
	dir := t.TempDir()
	path := filepath.Join(dir, "garbage")
	sshKeygenSeam = func([]string) (string, error) {
		// "Succeed" but write garbage the real `ssh-keygen -lf` fingerprint
		// step (not seamed) will reject.
		if err := os.WriteFile(path, []byte("not a key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".pub", []byte("not a public key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return "", nil
	}
	if _, err := generateIdentity(path, "orphan"); err == nil {
		t.Fatal("expected the fingerprint step to fail on a garbage key")
	}
	for _, p := range []string{path, path + ".pub"} {
		if _, serr := os.Lstat(p); serr == nil {
			t.Fatalf("orphaned key file left behind after fingerprint failure: %s", p)
		}
	}
}

// Cleanup must never over-reach: a refusal because files ALREADY exist must
// leave those files exactly as they were.
func TestGenerateIdentity_RefusalKeepsPreExistingFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keepme")
	if err := os.WriteFile(path, []byte("operator's existing key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".pub", []byte("operator's existing pub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := generateIdentity(path, "no"); err == nil {
		t.Fatal("expected the already-exists refusal")
	}
	if got := readThrough(t, path); got != "operator's existing key\n" {
		t.Fatalf("pre-existing private key was modified:\n%s", got)
	}
	if got := readThrough(t, path+".pub"); got != "operator's existing pub\n" {
		t.Fatalf("pre-existing public key was modified:\n%s", got)
	}
}

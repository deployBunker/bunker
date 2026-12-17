package cli

// Regression tests for the 2026-12-17 independent practical audit of
// `bunker ssh-config`. Each test is written RED-first against the audited
// behavior and pins the fixed contract:
//
//  1. verify falsely assumed "entry absent" whenever HostName == alias.
//  2. key paths with spaces were refused outright instead of being rendered
//     safely as ssh_config quoted arguments (the unquoted shape is a FATAL
//     config error for the whole file, measured on OpenSSH 10.2).
//  3. remove --purge-key deleted the key BEFORE fingerprinting/unloading it,
//     so `ssh-add -d` (which needs the file on disk) failed and the key
//     stayed usable in the running ssh-agent.
//  4. a subsecond --lifetime truncated to `ssh-add -t 0`, which ssh-agent
//     treats as NO expiry.
//  5. remove refused an owned managed block whenever an unmanaged `Host
//     <alias>` block shared the alias ANYWHERE — even after it, where
//     first-obtained-wins means it cannot shadow.
//  6. a failed add rolled back to the pre-write snapshot byte-for-byte,
//     erasing concurrent edits that landed in the rollback window.
//
// The real-OpenSSH tests run the operator's ssh / ssh-agent / ssh-keygen on
// isolated temp configs and sockets; nothing here touches ~/.ssh.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// ── Bug 1: HostName == alias is not evidence of absence ─────────────────────

// TestSSHConfigAdd_AliasEqualsHostNameRealVerify: `add web --host web` is a
// legitimate entry (the alias genuinely resolves to a host of the same name).
// The pre-fix verify treated `ssh -G` echoing the alias back as "entry absent
// or shadowed" and rolled the write back, so the add always failed.
func TestSSHConfigAdd_AliasEqualsHostNameRealVerify(t *testing.T) {
	requireBinary(t, "ssh")
	e := newSSHConfigTestEnv(t)
	out, err := runSSHConfig(t, "add", "web", "--file", e.confPath,
		"--host", "web", "--port", "2222")
	if err != nil {
		t.Fatalf("add with alias==hostname must succeed under real verification (out: %s): %v", out, err)
	}
	if !strings.Contains(out, "verified") {
		t.Fatalf("add must report verification:\n%s", out)
	}
	if _, err := runSSHConfig(t, "verify", "web", "--file", e.confPath); err != nil {
		t.Fatalf("verify of alias==hostname entry must pass: %v", err)
	}
}

// TestVerifyManagedEntryWithBaseline_DetectsIneffectiveBlock: the baseline
// probe is what makes verify honest when every per-check value happens to
// match intent — an unmanaged twin block earlier in the file produces the
// identical resolution, and the managed block drives nothing.
func TestVerifyManagedEntryWithBaseline_DetectsIneffectiveBlock(t *testing.T) {
	requireBinary(t, "ssh")
	e := sshConfigEntry{Alias: "demo", HostName: "10.1.2.3", Port: "2222"}
	block := renderManagedBlock(e)
	twin := "Host demo\n    HostName 10.1.2.3\n    Port 2222\n    StrictHostKeyChecking accept-new\n    ForwardAgent no\n\n"

	// With the twin: every per-check value matches intent, yet the managed
	// block changes nothing — the probe must fail the verification.
	dir := t.TempDir()
	conf := filepath.Join(dir, "config")
	content := twin + block
	if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	without, err := spliceRemoveEntry(content, "demo")
	if err != nil {
		t.Fatal(err)
	}
	res, err := verifyManagedEntryWithBaseline(conf, without, true, e, 10*time.Second)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if res.AllOK() {
		t.Fatalf("a fully shadowed block (identical twin) must fail verification; report:\n%s", res.FailureText())
	}
	if !strings.Contains(res.FailureText(), "identical resolution WITHOUT the block") {
		t.Fatalf("failure must name the effectiveness evidence; report:\n%s", res.FailureText())
	}

	// Negative control: the SAME probe on a genuinely effective block passes.
	dir2 := t.TempDir()
	conf2 := filepath.Join(dir2, "config")
	if err := os.WriteFile(conf2, []byte(block), 0o600); err != nil {
		t.Fatal(err)
	}
	without2, err := spliceRemoveEntry(block, "demo")
	if err != nil {
		t.Fatal(err)
	}
	res2, err := verifyManagedEntryWithBaseline(conf2, without2, true, e, 10*time.Second)
	if err != nil {
		t.Fatalf("verify on effective block: %v", err)
	}
	if !res2.AllOK() {
		t.Fatalf("an effective block must pass the baseline probe; report:\n%s", res2.FailureText())
	}
}

// TestVerifyManagedEntry_AbsentHintIsEvidenceBased: the "absent or shadowed"
// wording only applies when the alias actually resolved to itself AND the
// intent differs — never when HostName == alias legitimately.
func TestVerifyManagedEntry_AbsentHintIsEvidenceBased(t *testing.T) {
	orig := sshGSeam
	defer func() { sshGSeam = orig }()
	sshGSeam = func(string, string, time.Duration) (string, error) {
		// A shadowing earlier block resolves the alias to itself.
		return "hostname demo\nport 22\nforwardagent no\nstricthostkeychecking accept-new\n", nil
	}
	e := sshConfigEntry{Alias: "demo", HostName: "10.1.2.3", Port: "22"}
	res, err := verifyManagedEntry("/unused", e, time.Second)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if res.AllOK() {
		t.Fatal("resolved-to-itself hostname with different intent must fail")
	}
	if !strings.Contains(res.FailureText(), "absent or shadowed") {
		t.Fatalf("failure must carry the absent/shadowed hint; report:\n%s", res.FailureText())
	}
}

// ── Bug 2: key paths with spaces are handled safely, not refused ────────────

// TestSSHConfigAdd_QuotedKeyPathWithSpacesRealSSH: a key under a directory
// whose name contains spaces must be written as a QUOTED ssh_config argument
// (the unquoted shape is a fatal "extra arguments at end of line" error for
// the whole file), and the real ssh binary must resolve it back exactly.
func TestSSHConfigAdd_QuotedKeyPathWithSpacesRealSSH(t *testing.T) {
	requireBinary(t, "ssh")
	requireBinary(t, "ssh-keygen")
	e := newSSHConfigTestEnv(t)
	keyDir := filepath.Join(e.stateDir, "my keys")
	key := filepath.Join(keyDir, "id_ed25519")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-f", key, "-N", "", "-C", "spaces").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}

	out, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.1.2.3", "--key", key, "--no-verify")
	if err != nil {
		t.Fatalf("a key path with spaces must be accepted (rendered quoted), got: %v\n%s", err, out)
	}
	quoted := "    IdentityFile \"" + key + "\"\n"
	if !strings.Contains(e.conf(), quoted) {
		t.Fatalf("IdentityFile with spaces must be rendered quoted:\n%s", e.conf())
	}

	// The REAL binary resolves the quoted path back exactly.
	eff, err := runSSHG(e.confPath, "demo", 10*time.Second)
	if err != nil {
		t.Fatalf("real ssh -G must parse the quoted block: %v", err)
	}
	found := false
	for _, f := range eff.IdentityFiles {
		if f == key {
			found = true
		}
	}
	if !found {
		t.Fatalf("real ssh resolved identityfiles %v, want %q", eff.IdentityFiles, key)
	}

	// Round-trip: list parses the quoted value back to the exact path.
	out, err = runSSHConfig(t, "list", "--file", e.confPath, "--json")
	if err != nil {
		t.Fatalf("list --json: %v\n%s", err, out)
	}
	if !strings.Contains(out, "\"identity_file\": \""+key+"\"") {
		t.Fatalf("list --json must report the unquoted exact path:\n%s", out)
	}

	// verify passes against the real binary (identityfile check).
	if _, err := runSSHConfig(t, "verify", "demo", "--file", e.confPath); err != nil {
		t.Fatalf("verify of a quoted-space key entry must pass: %v", err)
	}
}

// TestSSHConfigAdd_AgentModeKeyPathWithSpaces: agent mode defaults the key to
// <state>/keys/<id>; a state dir whose name contains spaces must render
// quoted too (this is the daemon-driven path, not the --key flag).
func TestSSHConfigAdd_AgentModeKeyPathWithSpaces(t *testing.T) {
	dir := t.TempDir()
	spacedHome := filepath.Join(dir, "my bunker")
	stateDir := filepath.Join(spacedHome, ".bunker-state")
	t.Setenv("HOME", dir)
	t.Setenv("BUNKER_HOME", stateDir)
	t.Setenv("SSH_AUTH_SOCK", "")
	keyPath := filepath.Join(stateDir, "keys", "test-agent")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mock := &cpMockServer{
		agent: &v1.AgentSummary{
			AgentId:    "test-agent",
			Status:     "running",
			SshfsMount: "sshfs -o IdentityFile=/etc/bunkerd/ssh/test-agent -o idmap=user bunker-test-agent@bunker-host:/home/bunker-test-agent /mnt/bunker/test-agent",
		},
	}
	srv := newTestServer(t, mock)
	defer srv.Close()
	t.Setenv(SessionTargetEnvVar, "test")
	cfg := &CLIConfig{
		ActiveServer: "test",
		Servers:      map[string]ServerEntry{"test": {URL: srv.URL, Token: "tok"}},
	}
	if err := SaveCLIConfig(cfg); err != nil {
		t.Fatal(err)
	}

	confPath := filepath.Join(dir, "ssh-config")
	if _, err := runSSHConfig(t, "add", "bunker-test-agent", "--file", confPath,
		"--agent", "test-agent", "--server", "test", "--port", "22", "--no-verify"); err != nil {
		t.Fatalf("agent-mode add with a spaced state dir must succeed: %v", err)
	}
	quoted := "    IdentityFile \"" + keyPath + "\"\n"
	data, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), quoted) {
		t.Fatalf("agent-mode IdentityFile with spaces must render quoted:\n%s", data)
	}
}

// TestValidateSSHIdentityFileRules pins the safe-path rule: whitespace is
// fine (rendered as a quoted argument), but a quote, a backslash, a control
// character, or a leading comment starter cannot be expressed safely.
func TestValidateSSHIdentityFileRules(t *testing.T) {
	ok := []string{
		"/home/u/.ssh/id_ed25519",
		"/home/u/my keys/id_ed25519",
		"/home/u/tab\tkey",
		filepath.Join("/srv", "bunker (production)", "k"),
	}
	bad := []string{
		"",                       // empty
		strings.Repeat("a", 256), // over-length
		"#comment-like",          // leading '#'
		";semi",                  // leading ';'
		`/tmp/quo"te`,            // embedded double quote
		`/tmp/back\slash`,        // embedded backslash
		"/tmp/a\nb",              // newline
		"/tmp/a\r\nb",            // CRLF
		"/tmp/a\x00b",            // NUL
		"/tmp/a\x1fb",            // escape
		"/tmp/a\x7fb",            // DEL
	}
	for _, p := range ok {
		if err := validateSSHIdentityFile(p); err != nil {
			t.Errorf("validateSSHIdentityFile(%q) must be allowed, got: %v", p, err)
		}
	}
	for _, p := range bad {
		if err := validateSSHIdentityFile(p); err == nil {
			t.Errorf("validateSSHIdentityFile(%q) must be refused", p)
		}
	}
}

// TestParseManagedBlock_UnquotesQuotedValues: a quoted IdentityFile written
// by add must parse back to the exact unquoted path (list/verify/agent read
// these blocks).
func TestParseManagedBlock_UnquotesQuotedValues(t *testing.T) {
	body := managedMarker("demo", false) +
		"Host demo\n" +
		"    HostName 10.1.2.3\n" +
		"    Port 22\n" +
		"    IdentityFile \"/home/u/my keys/k\"\n" +
		managedMarker("demo", true)
	e, err := parseManagedBlock(body)
	if err != nil {
		t.Fatalf("parseManagedBlock: %v", err)
	}
	if e.IdentityFile != "/home/u/my keys/k" {
		t.Fatalf("quoted IdentityFile must parse back unquoted, got %q", e.IdentityFile)
	}
}

// TestSSHConfigAdd_RealSSHUnquotedSpacePathIsFatal pins WHY quoting exists:
// the raw/unquoted shape (what the pre-audit CLI wrote) is a FATAL config
// error for the whole file on OpenSSH 10.2. If OpenSSH ever accepts it, this
// test fails and the rule can be revisited.
func TestSSHConfigAdd_RealSSHUnquotedSpacePathIsFatal(t *testing.T) {
	requireBinary(t, "ssh")
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "my keys")
	key := filepath.Join(keyDir, "k")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-f", key, "-N", "", "-C", "fatal-shape").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	conf := filepath.Join(dir, "config")
	content := "Host demo\n    HostName 10.1.2.3\n    IdentityFile " + key + "\n"
	if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runSSHGBinary(conf, "demo", 10*time.Second); err == nil {
		t.Fatal("expected real ssh to refuse an UNQUOTED IdentityFile with a space (whole-file fatal)")
	}
}

// ── Bug 3: purge-key must unload the agent BEFORE deleting the key ──────────

// TestSSHConfigRemove_PurgeKeyUnloadsAgentBeforeDelete: `ssh-keygen -lf` and
// `ssh-add -d` both need the key FILE on disk, so a purge that deletes first
// cannot fingerprint or unload — the credential stays usable in the agent.
// The fixed order is fingerprint -> unload -> verify unload -> delete.
func TestSSHConfigRemove_PurgeKeyUnloadsAgentBeforeDelete(t *testing.T) {
	requireBinary(t, "ssh-keygen")
	e := newSSHConfigTestEnv(t) // resets SSH_AUTH_SOCK
	ident := filepath.Join(e.stateDir, "ssh-identities", "demo")
	if err := os.MkdirAll(filepath.Dir(ident), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-f", ident, "-N", "", "-C", "purge").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	e.writeConf(renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "h", Port: "22", IdentityFile: ident}))

	sock, stopAgent := startTestAgent(t)
	defer stopAgent()
	t.Setenv("SSH_AUTH_SOCK", sock)

	// Load the identity through the CLI itself (real ssh-add under the hood).
	if out, err := runSSHConfig(t, "agent", "add", "demo", "--file", e.confPath); err != nil {
		t.Fatalf("agent add: %v\n%s", err, out)
	}
	fp, err := keyFingerprint(ident)
	if err != nil {
		t.Fatal(err)
	}
	if keys, rc, lerr := agentListKeys(); lerr != nil || rc != 0 {
		t.Fatalf("key must be loaded before purge: rc=%d keys=%v err=%v", rc, keys, lerr)
	}

	out, err := runSSHConfig(t, "remove", "demo", "--file", e.confPath, "--purge-key")
	if err != nil {
		t.Fatalf("remove --purge-key: %v\n%s", err, out)
	}
	if _, serr := os.Stat(ident); !os.IsNotExist(serr) {
		t.Fatalf("private key should be gone: %v", serr)
	}
	if _, serr := os.Stat(ident + ".pub"); !os.IsNotExist(serr) {
		t.Fatalf("public key should be gone: %v", serr)
	}
	// THE BUG: the key must no longer be usable via the agent.
	keys, _, lerr := agentListKeys()
	if lerr != nil {
		t.Fatalf("agentListKeys after purge: %v", lerr)
	}
	for _, k := range keys {
		if strings.Contains(k, fp) {
			t.Fatalf("purged key %s is STILL loaded in the ssh-agent (keys=%v); output:\n%s", fp, keys, out)
		}
	}
	if !strings.Contains(out, "unloaded the identity from the running ssh-agent") {
		t.Fatalf("remove --purge-key must report the verified agent unload:\n%s", out)
	}
}

// ── Bug 4: subsecond lifetimes must not truncate to no-expiry ───────────────

// TestNormalizeLifetime_SubsecondRefused: `--lifetime 500ms` used to produce
// `ssh-add -t 0`, and 0 means NO expiry in ssh-agent — the exact opposite of
// what the operator asked for.
func TestNormalizeLifetime_SubsecondRefused(t *testing.T) {
	for _, in := range []string{"500ms", "999ms", "1ms", "0.5s", "100us"} {
		got, err := normalizeLifetime(in)
		if err == nil {
			t.Errorf("normalizeLifetime(%q) must be refused, got %q (ssh-add -t 0 == no expiry)", in, got)
			continue
		}
		if !strings.Contains(err.Error(), "1s") {
			t.Errorf("refusal for %q must name the whole-second rule, got: %v", in, err)
		}
	}
	if got, err := normalizeLifetime("1s"); err != nil || got != "1" {
		t.Errorf("normalizeLifetime(1s) = %q, %v; want \"1\", nil", got, err)
	}
	if got, err := normalizeLifetime("1500ms"); err != nil || got != "1" {
		t.Errorf("normalizeLifetime(1500ms) = %q, %v; want \"1\" (truncation may only SHORTEN the window), nil", got, err)
	}
}

// TestSSHConfigAgent_SubsecondLifetimeRefusedRealAgent: the command surface
// refuses the subsecond lifetime against a REAL agent, and the key is NOT
// loaded.
func TestSSHConfigAgent_SubsecondLifetimeRefusedRealAgent(t *testing.T) {
	requireBinary(t, "ssh-keygen")
	e := newSSHConfigTestEnv(t)
	ident := filepath.Join(e.stateDir, "ssh-identities", "demo")
	if err := os.MkdirAll(filepath.Dir(ident), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-f", ident, "-N", "", "-C", "subsec").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	e.writeConf(renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "h", Port: "22", IdentityFile: ident}))

	sock, stopAgent := startTestAgent(t)
	defer stopAgent()
	t.Setenv("SSH_AUTH_SOCK", sock)

	fp, err := keyFingerprint(ident)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := runSSHConfig(t, "agent", "add", "demo", "--file", e.confPath, "--lifetime", "500ms"); err == nil {
		t.Fatalf("subsecond --lifetime must be refused (0 == no expiry in ssh-agent); output:\n%s", out)
	}
	keys, rc, lerr := agentListKeys()
	if lerr != nil {
		t.Fatalf("agentListKeys: %v", lerr)
	}
	for _, k := range keys {
		if strings.Contains(k, fp) {
			t.Fatalf("key must NOT be loaded after a refused subsecond lifetime (rc=%d): %v", rc, keys)
		}
	}
}

// ── Bug 5: position-blind unmanaged-conflict scan ───────────────────────────

// TestSSHConfigRemove_LaterUnmanagedSharingAlias: an unmanaged `Host demo`
// block AFTER the managed one cannot shadow it (first obtained value wins),
// so remove must still remove the managed block and report the leftover.
// Rendered block occupies lines 2-11 after the "# head" line, so the
// unmanaged `Host demo` lands on line 12.
func TestSSHConfigRemove_LaterUnmanagedSharingAlias(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	block := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22"})
	e.writeConf("# head\n" + block + "Host demo\n  HostName unmanaged.example\n")
	out, err := runSSHConfig(t, "remove", "demo", "--file", e.confPath)
	if err != nil {
		t.Fatalf("remove of an owned block must not be refused by a LATER unmanaged twin (out: %s): %v", out, err)
	}
	if !strings.Contains(out, "removed managed entry") {
		t.Fatalf("output must report the removal:\n%s", out)
	}
	conf := e.conf()
	if strings.Contains(conf, "bunker-managed") {
		t.Fatalf("managed block must be gone:\n%s", conf)
	}
	if !strings.Contains(conf, "HostName unmanaged.example\n") {
		t.Fatalf("unmanaged block must be preserved:\n%s", conf)
	}
	if !strings.Contains(out, "unmanaged") || !strings.Contains(out, "line 12") {
		t.Fatalf("output must point at the leftover unmanaged block (line 12):\n%s", out)
	}
}

// TestSSHConfigRemove_EarlierUnmanagedSharingAlias: an unmanaged twin BEFORE
// the managed block was shadowing it; removing the dead managed block is
// still safe and must name the shadowing consequence.
func TestSSHConfigRemove_EarlierUnmanagedSharingAlias(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	block := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22"})
	e.writeConf("Host demo\n  HostName unmanaged.example\n\n" + block + "# tail\n")
	out, err := runSSHConfig(t, "remove", "demo", "--file", e.confPath)
	if err != nil {
		t.Fatalf("remove must not be refused by an EARLIER unmanaged twin (out: %s): %v", out, err)
	}
	if !strings.Contains(out, "removed managed entry") || !strings.Contains(out, "shadowing") {
		t.Fatalf("output must report removal + shadowing note:\n%s", out)
	}
	if strings.Contains(e.conf(), "bunker-managed") {
		t.Fatalf("managed block must be gone:\n%s", e.conf())
	}
}

// TestSSHConfigAdd_UpdateAllowedWhenUnmanagedIsLater: updating an existing
// managed block must not be refused by an unmanaged twin AFTER it (it cannot
// shadow first-obtained-wins values).
func TestSSHConfigAdd_UpdateAllowedWhenUnmanagedIsLater(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	if _, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.0.0.1", "--port", "22", "--no-verify"); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(e.confPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("\nHost demo\n  HostName unmanaged.example\n")
	_ = f.Close()

	if _, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.9.9.9", "--port", "22", "--no-verify"); err != nil {
		t.Fatalf("update with a LATER unmanaged twin must be allowed: %v", err)
	}
	conf := e.conf()
	if !strings.Contains(conf, "HostName 10.9.9.9\n") {
		t.Fatalf("update not applied:\n%s", conf)
	}
	if !strings.Contains(conf, "HostName unmanaged.example\n") {
		t.Fatalf("later unmanaged twin must be preserved:\n%s", conf)
	}
}

// TestSSHConfigAdd_UpdateRefusedWhenUnmanagedIsEarlier: the shadowing
// direction must still refuse.
func TestSSHConfigAdd_UpdateRefusedWhenUnmanagedIsEarlier(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	if _, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.0.0.1", "--port", "22", "--no-verify"); err != nil {
		t.Fatal(err)
	}
	e.writeConf("Host demo\n  HostName unmanaged.example\n\n" + e.conf())
	before := e.conf()
	if _, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.9.9.9", "--port", "22", "--no-verify"); err == nil {
		t.Fatal("update shadowed by an EARLIER unmanaged twin must be refused")
	}
	if e.conf() != before {
		t.Fatalf("refused update must not touch the file:\n%s", e.conf())
	}
}

// ── Bug 6: rollback must not erase concurrent edits ─────────────────────────

// TestSSHConfigAdd_RollbackKeepsConcurrentEdits: a failed verification rolls
// back THE MANAGED BLOCK, not the whole pre-write snapshot. A concurrent
// writer that landed between the snapshot read and the rollback must
// survive; the old restore(prev) restored a stale byte image and erased it.
func TestSSHConfigAdd_RollbackKeepsConcurrentEdits(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\n")

	orig := sshGSeam
	defer func() { sshGSeam = orig }()
	injected := false
	sshGSeam = func(configPath, alias string, _ time.Duration) (string, error) {
		if !injected {
			injected = true
			// A concurrent session's edit lands after bunker wrote its block
			// (the post-write verify is where the rollback window is).
			f, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return "", err
			}
			_, _ = f.WriteString("# concurrent edit by another session\n")
			_ = f.Close()
		}
		// ...and the verification fails (classic shadowing shape).
		return "hostname shadow.example\nport 22\nforwardagent no\nstricthostkeychecking accept-new\n", nil
	}

	if _, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.1.2.3", "--port", "22"); err == nil {
		t.Fatal("failed verification must fail the add")
	}
	conf := e.conf()
	if strings.Contains(conf, "bunker-managed demo") {
		t.Fatalf("rolled-back block must be gone:\n%s", conf)
	}
	if !strings.Contains(conf, "# operator config\n") {
		t.Fatalf("pre-existing content must survive the rollback:\n%s", conf)
	}
	if !strings.Contains(conf, "# concurrent edit by another session\n") {
		t.Fatalf("rollback erased a concurrent edit (stale-snapshot restore):\n%s", conf)
	}
}

// TestSSHConfigStore_RevertEntryPreservesOtherContent: the store-level
// revert contract — only the alias's own block changes.
func TestSSHConfigStore_RevertEntryPreservesOtherContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	other := renderManagedBlock(sshConfigEntry{Alias: "keep", HostName: "k", Port: "22"})
	start := "# operator\n" + other
	if err := os.WriteFile(path, []byte(start), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &sshConfigStore{path: path}
	if _, err := s.addEntry(sshConfigEntry{Alias: "demo", HostName: "d", Port: "22"}); err != nil {
		t.Fatal(err)
	}
	// Roll back the fresh add (no previous block): only demo's block goes.
	if err := s.revertEntry("demo", "", false); err != nil {
		t.Fatalf("revertEntry: %v", err)
	}
	if got := mustRead(t, path); got != start {
		t.Fatalf("fresh-add revert changed unrelated bytes:\n got %q\nwant %q", got, start)
	}
	// Roll back an UPDATE: the previous block text comes back exactly.
	prevDemo := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "old", Port: "2222"})
	withPrev := "# operator\n" + prevDemo + other
	if err := os.WriteFile(path, []byte(withPrev), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.addEntry(sshConfigEntry{Alias: "demo", HostName: "new", Port: "3333"}); err != nil {
		t.Fatal(err)
	}
	if err := s.revertEntry("demo", prevDemo, true); err != nil {
		t.Fatalf("revertEntry(update): %v", err)
	}
	if got := mustRead(t, path); got != withPrev {
		t.Fatalf("update revert did not restore the previous block:\n got %q\nwant %q", got, withPrev)
	}
}

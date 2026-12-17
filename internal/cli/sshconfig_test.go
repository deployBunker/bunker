package cli

// Tests for the `bunker ssh-config` command surface: add / remove / list /
// verify / agent. Every test isolates its state — the ssh config file via
// --file into a t.TempDir(), bunker state via HOME/BUNKER_HOME, and the
// daemon via the same mock connect server the ssh/cp tests use. The verify
// path is exercised both through the seam (deterministic, offline) and
// against the real ssh binary (integration).

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// newSSHConfigTestEnv wires a test's isolated state: HOME, BUNKER_HOME, a
// temp ssh config path, and optionally a mock server + registered key.
type sshConfigTestEnv struct {
	t        *testing.T
	confPath string
	stateDir string
}

func newSSHConfigTestEnv(t *testing.T) *sshConfigTestEnv {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("BUNKER_HOME", filepath.Join(dir, ".bunker-state"))
	t.Setenv("SSH_AUTH_SOCK", "") // no agent unless a test starts one
	return &sshConfigTestEnv{
		t:        t,
		confPath: filepath.Join(dir, "ssh-config"),
		stateDir: filepath.Join(dir, ".bunker-state"),
	}
}

func (e *sshConfigTestEnv) writeConf(content string) {
	e.t.Helper()
	if err := os.WriteFile(e.confPath, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *sshConfigTestEnv) conf() string {
	e.t.Helper()
	data, err := os.ReadFile(e.confPath)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

func runSSHConfig(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewSSHConfigCommand()
	var sb strings.Builder
	cmd.SetOut(&sb)
	cmd.SetErr(&sb)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return sb.String(), err
}

func TestSSHConfigCommand_HelpListsVerbs(t *testing.T) {
	out, err := runSSHConfig(t, "--help")
	if err != nil {
		t.Fatalf("--help: %v", err)
	}
	for _, want := range []string{"add", "remove", "list", "verify", "agent"} {
		if !strings.Contains(out, want) {
			t.Errorf("help missing %q:\n%s", want, out)
		}
	}
	// The honesty contract: the help must state what a passing verification
	// does and does not prove, and how forwarding is treated.
	for _, want := range []string{"not", "resolution", "forward"} {
		if !strings.Contains(strings.ToLower(out), want) {
			t.Errorf("help must mention %q (limits of config-only claims)", want)
		}
	}
}

func TestSSHConfigAdd_ExplicitMode(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	key := filepath.Join(e.stateDir, "keys", "ag")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("not a real key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.writeConf("# operator config\nHost mine\n  User me\n")

	out, err := runSSHConfig(t, "add", "demo",
		"--file", e.confPath, "--host", "10.1.2.3", "--user", "ops",
		"--port", "2222", "--key", key, "--no-verify")
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if !strings.Contains(out, "written") {
		t.Fatalf("add output must say written:\n%s", out)
	}
	conf := e.conf()
	if !strings.Contains(conf, "# BEGIN bunker-managed demo\n") {
		t.Fatalf("managed block missing:\n%s", conf)
	}
	if !strings.Contains(conf, "# operator config\nHost mine\n  User me\n") {
		t.Fatalf("operator content damaged:\n%s", conf)
	}
	if !strings.Contains(conf, "    HostName 10.1.2.3\n") || !strings.Contains(conf, "    Port 2222\n") {
		t.Fatalf("resolution lines missing:\n%s", conf)
	}
	if !strings.Contains(conf, "    StrictHostKeyChecking accept-new\n") {
		t.Fatalf("safe default missing:\n%s", conf)
	}
	if strings.Contains(conf, "ForwardAgent yes") {
		t.Fatal("ForwardAgent must default to no")
	}
}

// TestSSHConfigAdd_RealVerification is the integration path: no --no-verify,
// the real ssh binary resolves the freshly written config and the command
// reports the verified outcome.
func TestSSHConfigAdd_RealVerification(t *testing.T) {
	requireBinary(t, "ssh")
	e := newSSHConfigTestEnv(t)
	out, err := runSSHConfig(t, "add", "demo",
		"--file", e.confPath, "--host", "10.1.2.3", "--user", "ops",
		"--port", "2222")
	if err != nil {
		t.Fatalf("add with real verify: %v", err)
	}
	if !strings.Contains(out, "verified") {
		t.Fatalf("output must report verification:\n%s", out)
	}
	if !strings.Contains(out, "not reachability") {
		t.Fatalf("output must state the limits of the verification:\n%s", out)
	}
}

func TestSSHConfigAdd_RequiresExactlyOneSource(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	for _, args := range [][]string{
		{"add", "demo", "--file", e.confPath, "--no-verify"},
		{"add", "demo", "--file", e.confPath, "--no-verify", "--host", "h", "--agent", "a"},
	} {
		out, err := runSSHConfig(t, args...)
		if err == nil {
			t.Fatalf("args %v must fail", args)
		}
		_ = out
	}
}

func TestSSHConfigAdd_RefusesUnmanagedConflict(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("Host demo\n  HostName already-here.example\n  User me\n")
	before := e.conf()
	out, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.1.2.3", "--port", "22", "--no-verify")
	if err == nil {
		t.Fatalf("must refuse a conflicting unmanaged block; output:\n%s", out)
	}
	if !strings.Contains(err.Error(), "unmanaged") || !strings.Contains(err.Error(), "shadow") {
		t.Fatalf("error must explain the shadowing danger: %v", err)
	}
	if e.conf() != before {
		t.Fatalf("conflicting add must not touch the file")
	}
}

// TestSSHConfigAdd_AgentMode drives the daemon path through the mock server:
// user/host resolved from the sshfs mount, key from the bunker keys dir,
// provenance metadata written into the block.
func TestSSHConfigAdd_AgentMode(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	keyPath := filepath.Join(e.stateDir, "keys", "test-agent")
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

	out, err := runSSHConfig(t, "add", "bunker-test-agent", "--file", e.confPath,
		"--agent", "test-agent", "--server", "test", "--port", "22", "--no-verify")
	if err != nil {
		t.Fatalf("agent-mode add: %v", err)
	}
	conf := e.conf()
	// HostName resolution matches `bunker ssh` (resolveSSHHost): the server
	// URL's hostname wins over the daemon-reported one, because the server
	// URL is the address THIS CLIENT actually reaches. The httptest server
	// URL is 127.0.0.1:<port>.
	for _, want := range []string{
		"# BEGIN bunker-managed bunker-test-agent\n",
		"    HostName 127.0.0.1\n",
		"    User bunker-test-agent\n",
		"    IdentityFile " + keyPath + "\n",
		"    IdentitiesOnly yes\n",
		"# bunker: server=test agent=test-agent\n",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("block missing %q:\n%s", want, conf)
		}
	}
	if !strings.Contains(out, keyPath) {
		t.Fatalf("output must name the key path:\n%s", out)
	}
}

func TestSSHConfigAdd_AgentModeMissingKey(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	mock := &cpMockServer{
		agent: &v1.AgentSummary{
			AgentId:    "test-agent",
			SshfsMount: "sshfs -o IdentityFile=/etc/bunkerd/ssh/test-agent bunker-test-agent@bunker-host:/home /mnt",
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
	_, err := runSSHConfig(t, "add", "bunker-test-agent", "--file", e.confPath,
		"--agent", "test-agent", "--server", "test", "--no-verify")
	if err == nil {
		t.Fatal("missing key must fail")
	}
	if !strings.Contains(err.Error(), "bunker key fetch") {
		t.Fatalf("error must name the recovery verb: %v", err)
	}
}

func TestSSHConfigAdd_IdempotentUnchanged(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	args := []string{"add", "demo", "--file", e.confPath, "--host", "10.1.2.3",
		"--port", "22", "--no-verify"}
	if _, err := runSSHConfig(t, args...); err != nil {
		t.Fatal(err)
	}
	before := e.conf()
	out, err := runSSHConfig(t, args...)
	if err != nil {
		t.Fatalf("second add: %v", err)
	}
	if !strings.Contains(out, "unchanged") {
		t.Fatalf("second add must report unchanged:\n%s", out)
	}
	if e.conf() != before {
		t.Fatal("unchanged add rewrote the file")
	}
}

func TestSSHConfigAdd_UpdatesInPlace(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	if _, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.0.0.1", "--port", "22", "--no-verify"); err != nil {
		t.Fatal(err)
	}
	first := renderManagedBlock(sshConfigEntry{Alias: "keep", HostName: "k", Port: "22"})
	e.writeConf(first + e.conf())

	if _, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.9.9.9", "--port", "2222", "--no-verify"); err != nil {
		t.Fatalf("update: %v", err)
	}
	conf := e.conf()
	if !strings.Contains(conf, "    HostName 10.9.9.9\n") || strings.Contains(conf, "HostName 10.0.0.1") {
		t.Fatalf("update not applied in place:\n%s", conf)
	}
	if !strings.Contains(conf, renderManagedBlock(sshConfigEntry{Alias: "keep", HostName: "k", Port: "22"})) {
		t.Fatalf("unrelated managed block damaged:\n%s", conf)
	}
}

func TestSSHConfigAdd_GenerateKey(t *testing.T) {
	requireBinary(t, "ssh-keygen")
	e := newSSHConfigTestEnv(t)
	out, err := runSSHConfig(t, "add", "host-vps", "--file", e.confPath,
		"--host", "203.0.113.9", "--user", "deploy", "--port", "22",
		"--generate-key", "--no-verify")
	if err != nil {
		t.Fatalf("add --generate-key: %v", err)
	}
	ident := filepath.Join(e.stateDir, "ssh-identities", "host-vps")
	if _, err := os.Stat(ident); err != nil {
		t.Fatalf("identity not created at %s: %v", ident, err)
	}
	conf := e.conf()
	if !strings.Contains(conf, "    IdentityFile "+ident+"\n") {
		t.Fatalf("entry does not point at the generated identity:\n%s", conf)
	}
	if !strings.Contains(out, "ssh-ed25519 ") || !strings.Contains(out, "SHA256:") {
		t.Fatalf("output must show the public key and fingerprint:\n%s", out)
	}
	if !strings.Contains(out, "authorized_keys") {
		t.Fatalf("output must tell the operator where to install the public key:\n%s", out)
	}
}

func TestSSHConfigAdd_GenerateKeyFlagsRejected(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	if _, err := runSSHConfig(t, "add", "a", "--file", e.confPath, "--agent", "ag",
		"--server", "s", "--generate-key", "--no-verify"); err == nil {
		t.Fatal("--generate-key with --agent must be refused (agent keys come from the server)")
	}
	if _, err := runSSHConfig(t, "add", "a", "--file", e.confPath, "--host", "h",
		"--key", "/tmp/k", "--generate-key", "--no-verify"); err == nil {
		t.Fatal("--generate-key with --key must be refused")
	}
}

func TestSSHConfigAdd_ForwardAgentWarns(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	out, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.1.2.3", "--port", "22", "--forward-agent", "--no-verify")
	if err != nil {
		t.Fatalf("add --forward-agent: %v", err)
	}
	if !strings.Contains(e.conf(), "    ForwardAgent yes\n") {
		t.Fatalf("ForwardAgent yes not written:\n%s", e.conf())
	}
	low := strings.ToLower(out)
	for _, want := range []string{"warning", "forward", "agent"} {
		if !strings.Contains(low, want) {
			t.Fatalf("forwarding warning missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(low, "unattended") {
		t.Fatalf("warning must state forwarding is not unattended automation:\n%s", out)
	}
}

// TestSSHConfigAdd_VerifyFailureRollsBack pins the transactional add: when
// the post-write verification fails (here via a stubbed ssh -G seam), the
// write is rolled back byte-exactly and the error carries the mismatch.
func TestSSHConfigAdd_VerifyFailureRollsBack(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\n")
	before := e.conf()

	orig := sshGSeam
	defer func() { sshGSeam = orig }()
	sshGSeam = func(string, string, time.Duration) (string, error) {
		// Resolve to a DIFFERENT host: the classic "something earlier in the
		// file shadows us" shape.
		return "hostname shadow.example\nport 22\nuser nobody\nforwardagent no\nstricthostkeychecking accept-new\n", nil
	}

	_, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.1.2.3", "--port", "22")
	if err == nil {
		t.Fatal("failed verification must fail the add")
	}
	if !strings.Contains(err.Error(), "shadow.example") || !strings.Contains(err.Error(), "10.1.2.3") {
		t.Fatalf("error must name intent vs effective: %v", err)
	}
	if e.conf() != before {
		t.Fatalf("failed add must roll back byte-exactly; file now:\n%s", e.conf())
	}
}

func TestSSHConfigRemove_NotFoundIsReportedNotFatal(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# just mine\n")
	out, err := runSSHConfig(t, "remove", "ghost", "--file", e.confPath)
	if err != nil {
		t.Fatalf("remove of unknown alias must not fail: %v\n%s", err, out)
	}
	if !strings.Contains(out, "no managed ssh-config entry") {
		t.Fatalf("expected a not-managed report:\n%s", out)
	}
}

func TestSSHConfigRemove_UnmanagedLeftUntouched(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("Host demo\n  HostName mine.example\n")
	out, err := runSSHConfig(t, "remove", "demo", "--file", e.confPath)
	if err != nil {
		t.Fatalf("remove must not fail on unmanaged-only alias: %v", err)
	}
	if !strings.Contains(out, "unmanaged") || !strings.Contains(out, "left untouched") {
		t.Fatalf("report must name the unmanaged block and its fate:\n%s", out)
	}
	if e.conf() != "Host demo\n  HostName mine.example\n" {
		t.Fatalf("unmanaged block was modified:\n%s", e.conf())
	}
}

func TestSSHConfigRemove_RemovesOnlyTheBlock(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	block := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22"})
	e.writeConf("# head\n" + block + "Host mine\n  User me\n# tail\n")
	out, err := runSSHConfig(t, "remove", "demo", "--file", e.confPath)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "removed") {
		t.Fatalf("output must say removed:\n%s", out)
	}
	if e.conf() != "# head\nHost mine\n  User me\n# tail\n" {
		t.Fatalf("removal changed unrelated content:\n%s", e.conf())
	}
}

func TestSSHConfigRemove_PurgeKeyInStateDir(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	ident := filepath.Join(e.stateDir, "ssh-identities", "demo")
	if err := os.MkdirAll(filepath.Dir(ident), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{ident, ident + ".pub"} {
		if err := os.WriteFile(f, []byte("k\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "h", Port: "22", IdentityFile: ident})
	e.writeConf(entry)

	if _, err := runSSHConfig(t, "remove", "demo", "--file", e.confPath, "--purge-key"); err != nil {
		t.Fatalf("remove --purge-key: %v", err)
	}
	if _, err := os.Stat(ident); !os.IsNotExist(err) {
		t.Fatalf("private key should be gone: %v", err)
	}
	if _, err := os.Stat(ident + ".pub"); !os.IsNotExist(err) {
		t.Fatalf("public key should be gone: %v", err)
	}
	if strings.Contains(e.conf(), "bunker-managed") {
		t.Fatalf("entry should be gone:\n%s", e.conf())
	}
}

func TestSSHConfigRemove_PurgeKeyOutsideStateDirRefused(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	outside := filepath.Join(e.stateDir, "..", "outside-key")
	entry := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "h", Port: "22", IdentityFile: outside})
	e.writeConf(entry)
	before := e.conf()

	_, err := runSSHConfig(t, "remove", "demo", "--file", e.confPath, "--purge-key")
	if err == nil {
		t.Fatal("--purge-key outside the bunker state dir must be refused")
	}
	if !strings.Contains(err.Error(), "outside") {
		t.Fatalf("refusal must name the boundary: %v", err)
	}
	if e.conf() != before {
		t.Fatalf("refused purge must not mutate anything")
	}
}

func TestSSHConfigList_Table(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf(
		renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", User: "ops", Port: "2222"}) +
			renderManagedBlock(sshConfigEntry{Alias: "plain", HostName: "h.example", Port: "22", ForwardAgent: true}))
	out, err := runSSHConfig(t, "list", "--file", e.confPath)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, want := range []string{"demo", "10.0.0.1", "ops", "2222", "plain", "h.example", "YES", "missing"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list output missing %q:\n%s", want, out)
		}
	}
}

func TestSSHConfigList_JSON(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf(renderManagedBlock(sshConfigEntry{
		Alias: "demo", HostName: "10.0.0.1", User: "ops", Port: "2222",
		Server: "srv", Agent: "ag",
	}))
	out, err := runSSHConfig(t, "list", "--file", e.confPath, "--json")
	if err != nil {
		t.Fatalf("list --json: %v", err)
	}
	var entries []map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &entries); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	e0 := entries[0]
	for k, want := range map[string]any{
		"alias": "demo", "hostname": "10.0.0.1", "user": "ops", "port": "2222",
		"forward_agent": false, "server": "srv", "agent": "ag", "key_present": false,
	} {
		got, ok := e0[k]
		if !ok {
			t.Fatalf("JSON entry missing %q: %v", k, e0)
		}
		if fmt.Sprintf("%v", got) != fmt.Sprintf("%v", want) {
			t.Fatalf("JSON %q = %v, want %v", k, got, want)
		}
	}
}

func TestSSHConfigList_Empty(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	out, err := runSSHConfig(t, "list", "--file", e.confPath)
	if err != nil {
		t.Fatalf("list on missing file: %v", err)
	}
	if !strings.Contains(out, "no managed ssh-config entries") {
		t.Fatalf("empty list output:\n%s", out)
	}
}

func TestSSHConfigVerify_MismatchFails(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf(renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.1.2.3", Port: "22"}))

	orig := sshGSeam
	defer func() { sshGSeam = orig }()
	sshGSeam = func(string, string, time.Duration) (string, error) {
		return "hostname other.example\nport 22\nforwardagent no\nstricthostkeychecking accept-new\n", nil
	}
	_, err := runSSHConfig(t, "verify", "demo", "--file", e.confPath)
	if err == nil {
		t.Fatal("mismatched verify must exit non-zero")
	}
	if !strings.Contains(err.Error(), "other.example") {
		t.Fatalf("error must show the effective value: %v", err)
	}
}

func TestSSHConfigVerify_MissingAliasFails(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# nothing\n")
	_, err := runSSHConfig(t, "verify", "demo", "--file", e.confPath)
	if err == nil || !strings.Contains(err.Error(), "no managed ssh-config entry") {
		t.Fatalf("verify of unknown alias must fail clearly: %v", err)
	}
}

func TestSSHConfigAgent_NoSocketNamesRemedy(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf(renderManagedBlock(sshConfigEntry{
		Alias: "demo", HostName: "h", Port: "22",
		IdentityFile: filepath.Join(e.stateDir, "keys", "demo"),
	}))
	out, err := runSSHConfig(t, "agent", "add", "demo", "--file", e.confPath)
	if err == nil {
		t.Fatalf("agent add without an agent must fail:\n%s", out)
	}
	if !strings.Contains(err.Error(), "SSH_AUTH_SOCK") {
		t.Fatalf("error must name SSH_AUTH_SOCK and the remedy: %v", err)
	}
}

func TestSSHConfigAgent_AddRequiresIdentity(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	// A socket value is required to get PAST the no-agent remedy check and
	// reach the entry validation (the socket need not answer anything here —
	// the command fails before any agent I/O on a keyless entry).
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "unused.sock"))
	e.writeConf(renderManagedBlock(sshConfigEntry{Alias: "plain", HostName: "h", Port: "22"}))
	_, err := runSSHConfig(t, "agent", "add", "plain", "--file", e.confPath)
	if err == nil || !strings.Contains(err.Error(), "no identity file") {
		t.Fatalf("agent add on a keyless entry must fail clearly: %v", err)
	}
}

func TestSSHConfigAgent_LifetimeFlags(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf(renderManagedBlock(sshConfigEntry{Alias: "plain", HostName: "h", Port: "22"}))
	if _, err := runSSHConfig(t, "agent", "add", "plain", "--file", e.confPath,
		"--lifetime", "4h", "--no-expiry"); err == nil {
		t.Fatal("--lifetime and --no-expiry conflict and must be refused")
	}
	if _, err := runSSHConfig(t, "agent", "add", "plain", "--file", e.confPath,
		"--lifetime", "bogus"); err == nil {
		t.Fatal("invalid --lifetime must be refused")
	}
}

// TestSSHConfigAgent_RealLifecycle runs add/list/remove against a REAL
// ssh-agent on a private socket: the loaded fingerprint appears and then
// disappears, and the command output reports what it verified.
func TestSSHConfigAgent_RealLifecycle(t *testing.T) {
	requireBinary(t, "ssh-keygen")
	dir := t.TempDir()
	key := filepath.Join(dir, "ident")
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-f", key, "-N", "", "-C", "lifecycle").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	sock, stopAgent := startTestAgent(t)
	defer stopAgent()

	// The test env must come FIRST (it resets SSH_AUTH_SOCK to ""); the
	// agent socket is then pointed at the real agent under test.
	e := newSSHConfigTestEnv(t)
	t.Setenv("SSH_AUTH_SOCK", sock)
	e.writeConf(renderManagedBlock(sshConfigEntry{
		Alias: "demo", HostName: "h", Port: "22", IdentityFile: key,
	}))

	out, err := runSSHConfig(t, "agent", "add", "demo", "--file", e.confPath)
	if err != nil {
		t.Fatalf("agent add: %v", err)
	}
	if !strings.Contains(out, "SHA256:") || !strings.Contains(strings.ToLower(out), "verified") {
		t.Fatalf("agent add must report the verified fingerprint:\n%s", out)
	}
	if !strings.Contains(out, "4h") {
		t.Fatalf("agent add must state the bounded default lifetime:\n%s", out)
	}

	listOut, err := runSSHConfig(t, "agent", "list", "--file", e.confPath)
	if err != nil {
		t.Fatalf("agent list: %v", err)
	}
	if !strings.Contains(listOut, "demo") {
		t.Fatalf("agent list must annotate the managed alias:\n%s", listOut)
	}

	rmOut, err := runSSHConfig(t, "agent", "remove", "demo", "--file", e.confPath)
	if err != nil {
		t.Fatalf("agent remove: %v", err)
	}
	if !strings.Contains(strings.ToLower(rmOut), "verified") {
		t.Fatalf("agent remove must verify the unload:\n%s", rmOut)
	}

	keys, rc, err := agentListKeys()
	if err != nil || rc != 1 || len(keys) != 0 {
		t.Fatalf("agent should be empty after remove: rc=%d keys=%v err=%v", rc, keys, err)
	}
}

func TestSSHConfigAgent_ListNoAgent(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	_, err := runSSHConfig(t, "agent", "list", "--file", e.confPath)
	if err == nil {
		t.Fatal("agent list without an agent must fail")
	}
	if !strings.Contains(err.Error(), "SSH_AUTH_SOCK") {
		t.Fatalf("error must name the remedy: %v", err)
	}
}

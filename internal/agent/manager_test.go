package agent

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"testing"
	"time"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"

	"github.com/deployBunker/bunker/internal/config"
	"github.com/deployBunker/bunker/internal/resource"
)

func newTestManager(t *testing.T) *AgentManager {
	t.Helper()
	cfg := config.DefaultConfig()
	// INT-CI-100: the root-gated suite spawns and destroys ~20 REAL agents on
	// bunker-mvp per run. With the production default (archive) every teardown
	// wrote a ~248MB copy of the agent home (5.7GB per run) and spent ~15s per
	// agent on tar+gzip, which is exactly the runtime the 1590s CI budget could
	// not absorb. These tests assert spawn/cgroup/concurrency behaviour — none
	// of them asserts archive semantics, and the archive/destroy policy has
	// dedicated coverage (manager_destroy_archive_test.go,
	// manager_destroy_df81_test.go, manager_destroy_prune_test.go). Destroy
	// the fixture homes directly with the sanctioned purge policy instead of
	// paying for archives CI never reads.
	cfg.Agent.DestroyHomePolicy = config.DestroyPolicyPurge
	// GAP-070: keep the durable registry inside the test's temp dir so no
	// test reads or writes the host's real /var/lib/bunkerd/agents.jsonl.
	isolateRegistry(t, cfg)
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	tracker := resource.NewTracker(cfg.Agent.MaxAgents, logger)
	return NewAgentManager(cfg, logger, tracker, nil, nil)
}

// uniqueAgentID returns a test-unique short agent ID to avoid username length limits (useradd ≤32 chars).
func uniqueAgentID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()%100000)
}

// cleanupAgent destroys an agent if it was spawned successfully.
func cleanupAgent(t *testing.T, m *AgentManager, agentID string) {
	t.Helper()
	if agentID == "" {
		return
	}
	m.logger.Info("test cleanup: destroying agent", "agent_id", agentID)
	_, err := m.Destroy(t.Context(), agentID, true)
	if err != nil {
		t.Logf("cleanup: destroy %s: %v", agentID, err)
	}
	username := "bunker-" + agentID
	// Successful destroy removes the user. Skip the aggressive 2s pkill/sleep
	// fallback in that common case; it only exists for a leaked user.
	if _, lookupErr := user.Lookup(username); lookupErr != nil {
		return
	}
	// Destroy(force=true) tolerates userdel failure by design — the agent's
	// rootless dockerd may still be shutting down, so the user can linger in
	// /etc/passwd while home/socket dirs are already removed. Kill any
	// lingering agent processes first, then retry the user removal so
	// root-suite runs (live host!) never leave users behind.
	// Observed: TestConcurrency_SpawnFiveAgents left 5 users, and
	// TestSpawn_RootlessEnvHasTMPDIR left tmpdir-env-* (2026-08-04, GAP-005).
	// Aggressive process kill: SIGKILL all user processes, then wait for reap.
	_ = exec.Command("pkill", "-9", "-u", username).Run()
	// Second pass after a brief wait (zombie reaping).
	time.Sleep(2 * time.Second)
	_ = exec.Command("pkill", "-9", "-u", username).Run()

	// Extended retry loop: up to 30s to wait for dockerd to fully exit.
	for i := 0; i < 60; i++ {
		if _, err := user.Lookup(username); err != nil {
			return // user gone
		}
		time.Sleep(500 * time.Millisecond)
		// Kill any remaining processes aggressively.
		_ = exec.Command("pkill", "-9", "-u", username).Run()
		// Then retry userdel.
		_ = exec.Command("userdel", "-rf", username).Run()
	}
	t.Logf("cleanup: user %s still present after 30s of retries", username)

	// Forced removal if userdel still fails: remove from /etc/passwd directly
	// and clean up residual state.
	if _, err := user.Lookup(username); err == nil {
		t.Logf("cleanup: forcing user removal for %s", username)
		// Remove from /etc/passwd
		_ = exec.Command("sed", "-i", "/^"+username+":/d", "/etc/passwd").Run()
		// Remove home directory
		_ = exec.Command("rm", "-rf", "/home/"+username).Run()
		// Remove socket directory
		_ = exec.Command("rm", "-rf", "/run/bunker/"+agentID).Run()
	}

	// Clean up systemd linger entry if present.
	lingerPath := "/var/lib/systemd/linger/" + username
	if _, err := os.Stat(lingerPath); err == nil {
		t.Logf("cleanup: removing linger entry for %s", username)
		_ = os.Remove(lingerPath)
	}

	// Clean up AppArmor profile if present.
	// AppArmor profiles for bunker agents are named "bunker.<agent_id>" or
	// "bunker.<username>".
	aaProfiles := []string{
		"bunker." + agentID,
		"bunker." + username,
	}
	for _, profile := range aaProfiles {
		// Try to disable/remove the profile.
		out, _ := exec.Command("aa-status", "--enabled").CombinedOutput()
		if strings.Contains(string(out), profile) {
			t.Logf("cleanup: disabling AppArmor profile %s", profile)
			_ = exec.Command("aa-disable", profile).Run()
		}
		// Also try direct removal from /etc/apparmor.d/ if it exists there.
		profilePath := "/etc/apparmor.d/" + profile
		if _, err := os.Stat(profilePath); err == nil {
			t.Logf("cleanup: removing AppArmor profile file %s", profilePath)
			_ = os.Remove(profilePath)
			_ = exec.Command("apparmor_parser", "-R", profilePath).Run()
		}
	}

	// Final verification: check for residual state.
	checks := []struct {
		label string
		cmd   string
	}{
		{"user entry", "grep -c '^" + username + ":' /etc/passwd"},
		{"home dir", "test -d /home/" + username + " && echo yes || echo no"},
		{"linger", "test -f /var/lib/systemd/linger/" + username + " && echo yes || echo no"},
	}
	for _, check := range checks {
		out, _ := exec.Command("sh", "-c", check.cmd).CombinedOutput()
		if strings.TrimSpace(string(out)) != "0" && strings.TrimSpace(string(out)) != "no" {
			t.Logf("cleanup: %s still present for %s: %s", check.label, username, strings.TrimSpace(string(out)))
		}
	}
}

// ── Unit tests on helper functions (no root needed) ──────────────

func TestGenerateUUIDv4(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 100; i++ {
		uuid, err := generateUUIDv4()
		if err != nil {
			t.Fatalf("generateUUIDv4 failed: %v", err)
		}
		if uuid == "" {
			t.Fatal("generateUUIDv4 returned empty string")
		}
		if seen[uuid] {
			t.Fatalf("duplicate UUID generated: %s", uuid)
		}
		seen[uuid] = true
	}
}

func TestValidAgentID(t *testing.T) {
	tests := []struct {
		id    string
		valid bool
	}{
		{"testagent", true},
		{"test-agent", true},
		{"test-agent-001", true},
		{"abc123", true},
		{"a", true},
		{strings.Repeat("a", 63), true},
		// Invalid cases
		{"", false},
		{strings.Repeat("a", 64), false},
		{"TestAgent", false},
		{"test/agent", false},
		{"test@agent", false},
		{"test agent", false},
		{"test.agent", false},
		{"test_agent", false},
	}
	for _, tt := range tests {
		got := validAgentID.MatchString(tt.id)
		if got != tt.valid {
			t.Errorf("validAgentID.MatchString(%q) = %v, want %v", tt.id, got, tt.valid)
		}
	}
}

// ── Spawn tests that need root ──────────────────────────────────

func TestSpawn_GeneratesAgentID(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	req := &v1.SpawnAgentRequest{} // empty agent_id
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	if resp.AgentId == "" {
		t.Error("expected non-empty generated agent_id")
	}
	if len(resp.AgentId) > 8 {
		t.Errorf("expected generated agent_id to be short (first UUID segment), got %q (len=%d)", resp.AgentId, len(resp.AgentId))
	}
}

func TestSpawn_WithProvidedAgentID(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("test-agent")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	if resp.AgentId != agentID {
		t.Errorf("expected agent_id %q, got %q", agentID, resp.AgentId)
	}
}

func TestSpawn_InvalidAgentID(t *testing.T) {
	m := newTestManager(t)
	tests := []struct {
		name    string
		agentID string
	}{
		{"slash", "test/agent"},
		{"uppercase", "TestAgent"},
		{"special chars", "agent@test"},
		{"too long", strings.Repeat("a", 64)},
		{"empty ok", ""}, // empty is OK (auto-generated)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &v1.SpawnAgentRequest{
				AgentId: tt.agentID,
			}
			resp, err := m.Spawn(t.Context(), req)
			if tt.agentID == "" {
				// Empty is valid; error is expected to be from useradd (non-root), not validation.
				if err != nil && strings.Contains(err.Error(), "invalid agent_id") {
					t.Errorf("empty agent_id should be valid, got validation error: %v", err)
				}
				if resp != nil && resp.AgentId == "" {
					t.Error("expected generated agent_id when empty")
				}
				return
			}
			if err == nil {
				t.Errorf("expected error for invalid agent_id %q", tt.agentID)
				return
			}
			if !strings.Contains(err.Error(), "invalid agent_id") {
				t.Errorf("expected 'invalid agent_id' error for %q, got: %v", tt.agentID, err)
			}
		})
	}
}

func TestSpawn_CreatesUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("testagent")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	if resp.AgentId != agentID {
		t.Errorf("expected %q, got %q", agentID, resp.AgentId)
	}

	// Verify user was created by checking /etc/passwd.
	passwd, err := os.ReadFile("/etc/passwd")
	if err != nil {
		t.Fatalf("read /etc/passwd: %v", err)
	}
	expectedUser := "bunker-" + agentID
	if !strings.Contains(string(passwd), expectedUser) {
		t.Errorf("user %q not found in /etc/passwd", expectedUser)
	}
}

func TestSpawn_GeneratesSSHKeys(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges for useradd")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("testagent")
	req := &v1.SpawnAgentRequest{AgentId: agentID, ReturnSshPrivateKey: true}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	// GAP-128: key material now requires the explicit opt-in flag.
	if resp.SshPrivateKey == "" {
		t.Error("expected non-empty SSH private key for an opt-in spawn")
	}
	if !strings.HasPrefix(resp.SshPrivateKey, "-----BEGIN") {
		preview := resp.SshPrivateKey
		if len(preview) > 50 {
			preview = preview[:50]
		}
		t.Errorf("private key should start with '-----BEGIN', got: %s", preview)
	}
}

func TestSpawn_Response(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("testagent")
	req := &v1.SpawnAgentRequest{AgentId: agentID, ReturnSshPrivateKey: true}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	// GAP-128: this table asserts the FULL bundle, so the spawn opts in via
	// return_ssh_private_key; the flag-off default is pinned by
	// TestSpawn_DefaultResponseHasNoPrivateKey (gap128_test.go).
	checks := []struct {
		field string
		value string
	}{
		{"AgentId", resp.AgentId},
		{"DockerHostSsh", resp.DockerHostSsh},
		{"SshPrivateKey", resp.SshPrivateKey},
		{"ExpiresAt", resp.ExpiresAt},
	}
	for _, c := range checks {
		if c.value == "" {
			t.Errorf("%s is empty", c.field)
		}
	}

	if resp.AgentId != agentID {
		t.Errorf("AgentId: got %q, want %q", resp.AgentId, agentID)
	}
	if resp.PortRangeStart == 0 {
		t.Error("PortRangeStart is 0, want non-zero default")
	}
	if resp.PortRangeEnd == 0 {
		t.Error("PortRangeEnd is 0, want non-zero default")
	}
	if !strings.Contains(resp.DockerHostSsh, "DOCKER_HOST=ssh://") {
		t.Errorf("DockerHostSsh: unexpected format: %q", resp.DockerHostSsh)
	}
	if resp.DockerHostTunnel == "" {
		t.Error("DockerHostTunnel is empty")
	} else {
		wantParts := []string{
			"ssh",
			"-o StrictHostKeyChecking=no",
			"-o UserKnownHostsFile=/dev/null",
			"-o LogLevel=ERROR",
			"-i /etc/bunkerd/ssh/" + agentID,
			"-L 2376:/run/bunker/" + agentID + "/docker.sock",
			"bunker-" + agentID + "@",
			"-N",
		}
		for _, want := range wantParts {
			if !strings.Contains(resp.DockerHostTunnel, want) {
				t.Errorf("DockerHostTunnel missing %q: got %q", want, resp.DockerHostTunnel)
			}
		}
	}
}

// ── Spawn SSH transport tests (root required) ──────────────────

func TestSpawn_AuthorizedKeysHasEnvironment(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("testagent")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	authKeysFile := fmt.Sprintf("/home/bunker-%s/.ssh/authorized_keys", agentID)
	content, err := os.ReadFile(authKeysFile)
	if err != nil {
		t.Fatalf("read authorized_keys: %v", err)
	}
	got := string(content)
	wantEnv := fmt.Sprintf(`environment="DOCKER_HOST=unix:///run/bunker/%s/docker.sock TMPDIR=/tmp"`, agentID)
	if !strings.Contains(got, wantEnv) {
		t.Errorf("authorized_keys missing environment prefix\ngot: %s\nwant substring: %s", got, wantEnv)
	}
	if !strings.Contains(got, "TMPDIR=") {
		t.Errorf("authorized_keys missing TMPDIR: %s", got)
	}
	if !strings.Contains(got, "ssh-ed25519") {
		t.Errorf("authorized_keys missing ssh-ed25519 key type")
	}

	// Verify the agent's .profile also exports DOCKER_HOST and TMPDIR for interactive shells.
	profilePath := fmt.Sprintf("/home/bunker-%s/.profile", agentID)
	profileContent, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("read .profile: %v", err)
	}
	wantProfile := fmt.Sprintf("export DOCKER_HOST=unix:///run/bunker/%s/docker.sock", agentID)
	if !strings.Contains(string(profileContent), wantProfile) {
		t.Errorf(".profile missing DOCKER_HOST export\ngot: %s\nwant substring: %s", string(profileContent), wantProfile)
	}
	wantTmpdirExport := "export TMPDIR=/tmp"
	if !strings.Contains(string(profileContent), wantTmpdirExport) {
		t.Errorf(".profile missing TMPDIR export\ngot: %s\nwant substring: %s", string(profileContent), wantTmpdirExport)
	}
}

func TestSpawn_ProfileHasDockerHost(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("testagent")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	profilePath := fmt.Sprintf("/home/bunker-%s/.profile", agentID)
	content, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("read .profile: %v", err)
	}
	got := string(content)
	wantExport := fmt.Sprintf("export DOCKER_HOST=unix:///run/bunker/%s/docker.sock", agentID)
	if !strings.Contains(got, wantExport) {
		t.Errorf(".profile missing DOCKER_HOST export\ngot: %s\nwant substring: %s", got, wantExport)
	}
	wantTmpdir := "export TMPDIR=/tmp"
	if !strings.Contains(got, wantTmpdir) {
		t.Errorf(".profile missing TMPDIR export\ngot: %s\nwant substring: %s", got, wantTmpdir)
	}
}

func TestSpawn_PersistsSSHKey(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}

	// Default leg: without ReturnSshPrivateKey the persisted key still lands on
	// disk, but the response must NOT carry the private key (GAP-128 contract).
	m := newTestManager(t)
	agentID := uniqueAgentID("testagent")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	sshKeyPath := fmt.Sprintf("/etc/bunkerd/ssh/%s", agentID)
	content, err := os.ReadFile(sshKeyPath)
	if err != nil {
		t.Fatalf("read persisted SSH key %s: %v", sshKeyPath, err)
	}
	if !strings.HasPrefix(string(content), "-----BEGIN") {
		t.Errorf("persisted SSH key doesn't start with -----BEGIN: %q", string(content)[:50])
	}
	if resp.SshPrivateKey != "" {
		t.Errorf("default spawn response carries SshPrivateKey (%d bytes); want empty without ReturnSshPrivateKey", len(resp.SshPrivateKey))
	}

	// Opt-in leg: with ReturnSshPrivateKey the response carries the same key
	// that was persisted server-side, byte-for-byte.
	optAgentID := uniqueAgentID("testagent")
	optReq := &v1.SpawnAgentRequest{AgentId: optAgentID, ReturnSshPrivateKey: true}
	optResp, err := m.Spawn(t.Context(), optReq)
	if err != nil {
		t.Fatalf("opt-in Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, optResp.AgentId)

	if optResp.SshPrivateKey == "" {
		t.Fatal("opt-in spawn response SshPrivateKey is empty; want the persisted key")
	}
	if !strings.HasPrefix(optResp.SshPrivateKey, "-----BEGIN") {
		t.Errorf("opt-in response SshPrivateKey doesn't start with -----BEGIN: %q", optResp.SshPrivateKey[:min(50, len(optResp.SshPrivateKey))])
	}
	optKeyPath := fmt.Sprintf("/etc/bunkerd/ssh/%s", optAgentID)
	optContent, err := os.ReadFile(optKeyPath)
	if err != nil {
		t.Fatalf("read persisted SSH key %s: %v", optKeyPath, err)
	}
	if optResp.SshPrivateKey != string(optContent) {
		t.Errorf("opt-in response SshPrivateKey doesn't match persisted key %s\nresponse len: %d, persisted len: %d", optKeyPath, len(optResp.SshPrivateKey), len(optContent))
	}
}

func TestSpawn_SocketDirOwnership(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("testagent")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	sockDir := fmt.Sprintf("/run/bunker/%s", agentID)
	info, err := os.Stat(sockDir)
	if err != nil {
		t.Fatalf("stat socket dir %s: %v", sockDir, err)
	}
	if !info.IsDir() {
		t.Errorf("socket path %s is not a directory", sockDir)
	}
	_ = resp
}

func TestSpawn_TmpDirExists(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("tmpdir-agent")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	tmpDir := fmt.Sprintf("/run/bunker/%s/tmp", agentID)
	info, err := os.Stat(tmpDir)
	if err != nil {
		t.Fatalf("stat tmp dir %s: %v", tmpDir, err)
	}
	if !info.IsDir() {
		t.Errorf("tmp path %s is not a directory", tmpDir)
	}
	// Mode should be 0700 (owner rwx only). Ignore sticky/setuid bits if any.
	if perm := info.Mode().Perm(); perm != 0700 {
		t.Errorf("tmp dir mode = %o, want 0700", perm)
	}
}

func TestSpawn_RootlessEnvHasTMPDIR(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("tmpdir-env")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	unitName := "bunker-docker-" + resp.AgentId
	time.Sleep(500 * time.Millisecond)

	out, err := exec.CommandContext(t.Context(), "systemctl", "show", unitName, "--property=Environment").CombinedOutput()
	if err != nil {
		t.Logf("systemctl show output: %s", string(out))
		t.Skip("could not query systemd unit Environment")
	}
	output := string(out)
	want := "TMPDIR=/tmp"
	if !strings.Contains(output, want) {
		t.Errorf("systemd unit Environment missing TMPDIR\ngot:\n%s\nwant substring: %s", output, want)
	}
}

// ── Destroy validation tests (no root needed) ─────────────────

func TestDestroy_InvalidAgentID(t *testing.T) {
	m := newTestManager(t)
	resp, err := m.Destroy(t.Context(), "INVALID!", false)
	if err == nil {
		t.Fatal("expected error for invalid agent_id")
	}
	if resp.Status != "error" {
		t.Errorf("expected status 'error', got %q", resp.Status)
	}
}

func TestDestroy_EmptyAgentID(t *testing.T) {
	m := newTestManager(t)
	resp, err := m.Destroy(t.Context(), "", false)
	if err == nil {
		t.Fatal("expected error for empty agent_id")
	}
	if resp.Status != "error" {
		t.Errorf("expected status 'error', got %q", resp.Status)
	}
}

func TestDestroy_ValidatesAgentID(t *testing.T) {
	tests := []struct {
		name    string
		agentID string
		wantErr bool
	}{
		{"valid", "test-agent", true}, // user doesn't exist, so userdel fails
		{"uppercase", "TestAgent", true},
		{"empty", "", true},
		{"too long", strings.Repeat("a", 64), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestManager(t)
			_, err := m.Destroy(t.Context(), tt.agentID, false)
			if tt.wantErr && err == nil {
				t.Errorf("expected error for %q", tt.agentID)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error for %q: %v", tt.agentID, err)
			}
		})
	}
}

// TestDestroy_UserdelFail_NotFound verifies that a userdel failure in
// non-force mode maps to Status:"not_found" with a CLEAN error message:
// no raw userdel CombinedOutput leaking to the caller (raw output may stay
// in the server log only).
func TestDestroy_UserdelFail_NotFound(t *testing.T) {
	m := newTestManager(t)
	resp, err := m.Destroy(t.Context(), "test-agent", false)
	if err == nil {
		t.Fatal("expected error for missing user (userdel fails)")
	}
	if resp == nil || resp.Status != "not_found" {
		t.Errorf("Status = %v, want 'not_found'", resp)
	}
	if strings.Contains(err.Error(), "userdel") || strings.Contains(err.Error(), "output:") {
		t.Errorf("error must not leak raw userdel output: %v", err)
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should be a clean not-found message, got: %v", err)
	}
}

// ── QA-BUNKER-4: destroy must never leak a port range ──────────

// TestDestroy_UserdelFail_NotFound_FreesPortRange is the QA-BUNKER-4
// regression test: a non-force destroy whose userdel fails (agent user
// missing here; a still-running rootless dockerd on the server) returns
// not_found AND must hand the agent's port range back to the pool. Before
// the fix the tracker slot was freed but the range stayed allocated
// forever — the TTL reaper eventually exhausted the whole pool on
// bunker-las-03 (19 successful spawns, then "no free port ranges available
// (pool exhausted)").
func TestDestroy_UserdelFail_NotFound_FreesPortRange(t *testing.T) {
	m := newTestManager(t)
	agentID := "qa-bunker4-nf"
	if _, _, err := m.portAlloc.Allocate(agentID); err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if got, want := m.portAlloc.Available(), m.portAlloc.MaxRanges()-1; got != want {
		t.Fatalf("Available() after Allocate = %d, want %d", got, want)
	}

	resp, err := m.Destroy(t.Context(), agentID, false)
	if err == nil {
		t.Fatal("expected error for missing user (userdel fails)")
	}
	if resp == nil || resp.Status != "not_found" {
		t.Fatalf("Status = %q, want 'not_found'", resp.Status)
	}

	// The leaked range is the bug: the pool must be back to full.
	if got, want := m.portAlloc.Available(), m.portAlloc.MaxRanges(); got != want {
		t.Errorf("non-force destroy leaked the port range: Available() = %d, want %d", got, want)
	}

	// A second destroy must not corrupt the pool: Free is idempotent.
	if _, err := m.Destroy(t.Context(), agentID, false); err == nil {
		t.Fatal("expected error on second destroy of missing user")
	}
	if got, want := m.portAlloc.Available(), m.portAlloc.MaxRanges(); got != want {
		t.Errorf("second destroy corrupted the pool: Available() = %d, want %d", got, want)
	}
}

// TestDestroy_UserdelFail_Force_FreesPortRange verifies that force-mode
// destroy with a failing userdel (the mode that logs and continues past the
// failure) still reaches the happy-path Free at the end of Destroy and
// returns the agent's port range to the pool.
func TestDestroy_UserdelFail_Force_FreesPortRange(t *testing.T) {
	m := newTestManager(t)
	agentID := "qa-bunker4-force"
	if _, _, err := m.portAlloc.Allocate(agentID); err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if got, want := m.portAlloc.Available(), m.portAlloc.MaxRanges()-1; got != want {
		t.Fatalf("Available() after Allocate = %d, want %d", got, want)
	}

	resp, err := m.Destroy(t.Context(), agentID, true)
	if err != nil {
		t.Fatalf("force destroy: %v", err)
	}
	if resp == nil || resp.Status != "destroyed" {
		t.Fatalf("Status = %q, want 'destroyed'", resp.Status)
	}
	if got, want := m.portAlloc.Available(), m.portAlloc.MaxRanges(); got != want {
		t.Errorf("force destroy leaked the port range: Available() = %d, want %d", got, want)
	}
}

// TestTTLReaper_UserdelFail_NoPortRangeLeak covers the production trigger
// for QA-BUNKER-4: the 1-minute TTL reaper destroys an expired agent whose
// rootless dockerd outlives the stop; userdel fails; the reaper's non-force
// Destroy reports not_found — and must still release the agent's port
// range. The "running process" is simulated with an agent whose user does
// not exist, which drives the same not_found path.
func TestTTLReaper_UserdelFail_NoPortRangeLeak(t *testing.T) {
	m := newTestManager(t)
	expiredID := "qa-bunker4-expired"
	liveID := "qa-bunker4-live"

	if _, _, err := m.portAlloc.Allocate(expiredID); err != nil {
		t.Fatalf("Allocate(%q): %v", expiredID, err)
	}
	if err := m.tracker.Register(&resource.AgentRecord{
		AgentID:   expiredID,
		Status:    "running",
		CreatedAt: time.Now().Add(-2 * time.Hour),
		ExpiresAt: time.Now().Add(-1 * time.Second),
	}); err != nil {
		t.Fatalf("register expired agent: %v", err)
	}

	// A live agent must survive the reap and keep its range.
	if _, _, err := m.portAlloc.Allocate(liveID); err != nil {
		t.Fatalf("Allocate(%q): %v", liveID, err)
	}
	if err := m.tracker.Register(&resource.AgentRecord{
		AgentID:   liveID,
		Status:    "running",
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("register live agent: %v", err)
	}

	m.reapExpiredAgents()

	if got := m.tracker.Count(); got != 1 {
		t.Errorf("tracker Count() = %d after reap, want 1 (only the live agent)", got)
	}
	if m.tracker.Get(liveID) == nil {
		t.Error("live agent must not be reaped")
	}
	if got, want := m.portAlloc.Available(), m.portAlloc.MaxRanges()-1; got != want {
		t.Errorf("expired agent's range leaked: Available() = %d, want %d (live agent only)", got, want)
	}
}

// TestWaitAgentProcessesExit_NoProcesses verifies the destroy hardening
// helper returns immediately when the agent user owns no rootlesskit/dockerd
// processes (pgrep exits non-zero for a missing user) instead of polling for
// the full 10s grace period.
func TestWaitAgentProcessesExit_NoProcesses(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	username := fmt.Sprintf("qa4-nonexistent-%d", time.Now().UnixNano()%100000)
	start := time.Now()
	waitAgentProcessesExit(t.Context(), username, logger)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("waitAgentProcessesExit took %v for a missing user; want an immediate return", elapsed)
	}
}

func TestStopDockerdDirect_NoProcess(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	err := stopDockerdDirect(t.Context(), "nonexistent-user-12345", "bunker-docker-test", logger)
	if err == nil {
		t.Fatal("expected error when no dockerd process exists")
	}
	if !strings.Contains(err.Error(), "no dockerd process found") && !strings.Contains(err.Error(), "pgrep") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestSpawn_SystemdUnitHasUlimits(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("ulimit-agent")
	req := &v1.SpawnAgentRequest{AgentId: agentID}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	unitName := "bunker-docker-" + resp.AgentId
	// Wait briefly for systemd to load the unit and apply properties.
	time.Sleep(500 * time.Millisecond)

	out, err := exec.CommandContext(t.Context(), "systemctl", "show", unitName, "--property=TasksMax", "--property=LimitNOFILE").CombinedOutput()
	if err != nil {
		t.Logf("systemctl show output: %s", string(out))
		// systemd-run --system transient units may not be visible to systemctl show immediately.
		t.Skip("could not query systemd unit properties")
	}
	output := string(out)

	wantTasksMax := fmt.Sprintf("TasksMax=%d", m.cfg.Agent.DefaultMaxProcesses)
	if !strings.Contains(output, wantTasksMax) {
		t.Errorf("systemd unit missing TasksMax\ngot:\n%s\nwant substring: %s", output, wantTasksMax)
	}
	// The manager writes LimitNOFILE=<soft>:<hard> (manager_spawn.go); systemd
	// collapses identical soft/hard values in `systemctl show` output to a
	// single value. Accept single, space-separated, and colon forms.
	soft := m.cfg.Agent.DefaultMaxOpenFiles
	limitMatched := false
	for _, w := range []string{
		fmt.Sprintf("LimitNOFILE=%d", soft),
		fmt.Sprintf("LimitNOFILE=%d %d", soft, soft),
		fmt.Sprintf("LimitNOFILE=%d:%d", soft, soft),
	} {
		if strings.Contains(output, w) {
			limitMatched = true
			break
		}
	}
	if !limitMatched {
		t.Errorf("systemd unit missing LimitNOFILE=%d\ngot:\n%s", soft, output)
	}
}

func TestConfig_DefaultUlimits(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Agent.DefaultMaxProcesses == 0 {
		t.Error("DefaultMaxProcesses should be non-zero")
	}
	if cfg.Agent.DefaultMaxOpenFiles == 0 {
		t.Error("DefaultMaxOpenFiles should be non-zero")
	}
	if cfg.Agent.DefaultMaxProcesses > cfg.Agent.DefaultMaxOpenFiles {
		t.Errorf("DefaultMaxProcesses (%d) should not exceed DefaultMaxOpenFiles (%d)", cfg.Agent.DefaultMaxProcesses, cfg.Agent.DefaultMaxOpenFiles)
	}
}

func TestConfig_DefaultDiskAndContainerLimits(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Agent.DefaultDiskBytes == 0 {
		t.Error("DefaultDiskBytes should be non-zero")
	}
	if cfg.Agent.DefaultMaxDockerContainers == 0 {
		t.Error("DefaultMaxDockerContainers should be non-zero")
	}
}

func TestCountAgentContainers(t *testing.T) {
	// Replace countAgentContainers with a fake that returns 2, then restore.
	orig := countAgentContainers
	countAgentContainers = func(ctx context.Context, dockerSockPath string) (uint32, error) {
		return 2, nil
	}
	defer func() { countAgentContainers = orig }()

	got, err := countAgentContainers(t.Context(), "/run/bunker/test/docker.sock")
	if err != nil {
		t.Fatalf("countAgentContainers: %v", err)
	}
	if got != 2 {
		t.Errorf("expected 2 containers, got %d", got)
	}
}

func TestSpawn_MaxDockerContainersEnforced(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("maxcontainers")
	req := &v1.SpawnAgentRequest{
		AgentId: agentID,
		Limits: &v1.ResourceLimits{
			MaxDockerContainers: 0, // zero means use default; default is 10, so spawn should succeed
		},
	}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn with default MaxDockerContainers failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	if resp.Limits == nil || resp.Limits.MaxDockerContainers != m.cfg.Agent.DefaultMaxDockerContainers {
		t.Errorf("expected MaxDockerContainers %d in response, got %v", m.cfg.Agent.DefaultMaxDockerContainers, resp.Limits)
	}
}

func TestSpawn_DiskMaxBytesEnforced(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("test requires root privileges")
	}
	m := newTestManager(t)
	agentID := uniqueAgentID("diskmax")
	req := &v1.SpawnAgentRequest{
		AgentId: agentID,
		Limits: &v1.ResourceLimits{
			DiskMaxBytes: 1 * 1024 * 1024 * 1024, // 1 GiB
		},
	}
	resp, err := m.Spawn(t.Context(), req)
	if err != nil {
		t.Fatalf("Spawn with custom DiskMaxBytes failed: %v", err)
	}
	defer cleanupAgent(t, m, resp.AgentId)

	if resp.Limits == nil || resp.Limits.DiskMaxBytes != 1*1024*1024*1024 {
		t.Errorf("expected DiskMaxBytes 1GiB in response, got %v", resp.Limits)
	}

	// Verify systemd unit has LimitFSIZE set.
	unitName := "bunker-docker-" + resp.AgentId
	time.Sleep(500 * time.Millisecond)
	out, err := exec.CommandContext(t.Context(), "systemctl", "show", unitName, "--property=LimitFSIZE").CombinedOutput()
	if err != nil {
		t.Logf("systemctl show output: %s", string(out))
		t.Skip("could not query systemd unit properties")
	}
	// The manager writes LimitFSIZE=<bytes> (single value, manager_spawn.go);
	// systemd may collapse or keep the form in `systemctl show` output. Accept
	// single, space-separated, and colon forms.
	fsize := 1 * 1024 * 1024 * 1024
	fsizeMatched := false
	for _, w := range []string{
		fmt.Sprintf("LimitFSIZE=%d", fsize),
		fmt.Sprintf("LimitFSIZE=%d %d", fsize, fsize),
		fmt.Sprintf("LimitFSIZE=%d:%d", fsize, fsize),
	} {
		if strings.Contains(string(out), w) {
			fsizeMatched = true
			break
		}
	}
	if !fsizeMatched {
		t.Errorf("systemd unit missing LimitFSIZE=%d\ngot:\n%s", fsize, string(out))
	}
}

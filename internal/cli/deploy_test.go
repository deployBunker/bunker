package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// deployMockServer is a test implementation of BunkerdHandler for deploy command tests.
type deployMockServer struct {
	agent *v1.AgentSummary
	err   error
}

// GetAgentKey is unimplemented in this mock (GAP-128 handler surface).
func (m *deployMockServer) GetAgentKey(context.Context, *connect.Request[v1.GetAgentKeyRequest]) (*connect.Response[v1.GetAgentKeyResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

// deployMockServer key-lifecycle RPCs are unimplemented in this mock (GAP-132 handler
// surface; the key CLI tests supply their own mocks).
func (m *deployMockServer) RotateJWTSecret(context.Context, *connect.Request[v1.RotateJWTSecretRequest]) (*connect.Response[v1.RotateJWTSecretResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) RevokeKey(context.Context, *connect.Request[v1.RevokeKeyRequest]) (*connect.Response[v1.RevokeKeyResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) KeyList(context.Context, *connect.Request[v1.KeyListRequest]) (*connect.Response[v1.KeyListResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) RenewalDriftReport(context.Context, *connect.Request[v1.RenewalDriftRequest]) (*connect.Response[v1.RenewalDriftResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

// deployMockServer operator-lifecycle RPCs are unimplemented (GAP-130
// handler surface; the operator CLI tests supply their own).
func (m *deployMockServer) OperatorCreate(context.Context, *connect.Request[v1.OperatorCreateRequest]) (*connect.Response[v1.OperatorCreateResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) OperatorList(context.Context, *connect.Request[v1.OperatorListRequest]) (*connect.Response[v1.OperatorListResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) OperatorDelete(context.Context, *connect.Request[v1.OperatorDeleteRequest]) (*connect.Response[v1.OperatorDeleteResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) ServerInfo(ctx context.Context, req *connect.Request[v1.ServerInfoRequest]) (*connect.Response[v1.ServerInfoResponse], error) {
	return connect.NewResponse(&v1.ServerInfoResponse{}), nil
}
func (m *deployMockServer) ServerMetrics(ctx context.Context, req *connect.Request[v1.ServerMetricsRequest]) (*connect.Response[v1.ServerMetricsResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) SpawnAgent(ctx context.Context, req *connect.Request[v1.SpawnAgentRequest]) (*connect.Response[v1.SpawnAgentResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) StopAgent(ctx context.Context, req *connect.Request[v1.StopAgentRequest]) (*connect.Response[v1.StopAgentResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

func (m *deployMockServer) StartAgent(ctx context.Context, req *connect.Request[v1.StartAgentRequest]) (*connect.Response[v1.StartAgentResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

func (m *deployMockServer) RestartAgent(ctx context.Context, req *connect.Request[v1.RestartAgentRequest]) (*connect.Response[v1.RestartAgentResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

func (m *deployMockServer) DestroyAgent(ctx context.Context, req *connect.Request[v1.DestroyAgentRequest]) (*connect.Response[v1.DestroyAgentResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) ListAgents(ctx context.Context, req *connect.Request[v1.ListAgentsRequest]) (*connect.Response[v1.ListAgentsResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) GetAgent(ctx context.Context, req *connect.Request[v1.GetAgentRequest]) (*connect.Response[v1.GetAgentResponse], error) {
	if m.err != nil {
		return nil, m.err
	}
	return connect.NewResponse(&v1.GetAgentResponse{Agent: m.agent}), nil
}
func (m *deployMockServer) AgentMetrics(ctx context.Context, req *connect.Request[v1.AgentMetricsRequest]) (*connect.Response[v1.AgentMetricsResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) ExecAgent(ctx context.Context, req *connect.Request[v1.ExecAgentRequest], stream *connect.ServerStream[v1.ExecAgentResponse]) error {
	return connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) RunAgent(ctx context.Context, req *connect.Request[v1.RunAgentRequest]) (*connect.Response[v1.RunAgentResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) HeartbeatAgent(ctx context.Context, req *connect.Request[v1.HeartbeatAgentRequest]) (*connect.Response[v1.HeartbeatAgentResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}
func (m *deployMockServer) QueryAudit(ctx context.Context, req *connect.Request[v1.QueryAuditRequest]) (*connect.Response[v1.QueryAuditResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

func TestDeployCommand_Help(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	cmd := NewDeployCommand()
	output := captureStdout(t, func() {
		cmd.SetArgs([]string{"--help"})
		cmd.Execute()
	})

	if !strings.Contains(output, "deploy") {
		t.Errorf("help output missing deploy, got:\n%s", output)
	}
	if !strings.Contains(output, "--ssh-port") {
		t.Errorf("help output missing --ssh-port flag, got:\n%s", output)
	}
	if !strings.Contains(output, "--ssh-host") {
		t.Errorf("help output missing --ssh-host flag, got:\n%s", output)
	}

	// DF-BUNKER-97: the recursive-copy help must state that pulling is not
	// supported and name the read paths (the pull command, scp with the
	// agent's key, the sshfs mount).
	for _, want := range []string{
		"push-only",
		"NOT supported here",
		"bunker pull --recursive",
		"~/.config/bunker/keys/<agent-id>",
		"bunker mount",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("deploy --help missing %q, got:\n%s", want, output)
		}
	}
}

func TestDeployCommand_MissingArgs(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{"mydir"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for missing destination argument")
	}
}

func TestDeployCommand_BadDestFormat(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{"mydir", "nocolon"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for bad destination format")
	}
	if err != nil && !strings.Contains(err.Error(), "destination must be") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDeployCommand_MissingRemotePath(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{"mydir", "abc123:"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for missing remote path")
	}
	if err != nil && !strings.Contains(err.Error(), "remote path") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDeployCommand_LocalPathIsFile(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	localFile := filepath.Join(tmpDir, "test.txt")
	if err := os.WriteFile(localFile, []byte("hello"), 0644); err != nil {
		t.Fatalf("write test file: %v", err)
	}

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{localFile, "abc123:/tmp/test"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when local path is a file not a directory")
	}
	if err != nil && !strings.Contains(err.Error(), "bunker cp") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDeployCommand_LocalDirNotFound(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{"/does/not/exist", "abc123:/tmp/test"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for missing local directory")
	}
}

func TestDeployCommand_NoServer(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{tmpDir, "abc123:/tmp/test"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when no server configured")
	}
	if err != nil && !strings.Contains(err.Error(), "no target bound") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDeployCommand_AgentNotFound(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	mock := &deployMockServer{
		err: connect.NewError(connect.CodeNotFound, nil),
	}
	srv := newTestServer(t, mock)
	defer srv.Close()

	cfg := &CLIConfig{
		ActiveServer: "test",
		Servers: map[string]ServerEntry{
			"test": {URL: srv.URL},
		},
	}
	if err := SaveCLIConfig(cfg); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{tmpDir, "nonexistent:/tmp/test"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for agent not found")
	}
}

func TestDeployCommand_ServerError(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	mock := &deployMockServer{
		err: connect.NewError(connect.CodeInternal, nil),
	}
	srv := newTestServer(t, mock)
	defer srv.Close()

	cfg := &CLIConfig{
		ActiveServer: "test",
		Servers: map[string]ServerEntry{
			"test": {URL: srv.URL},
		},
	}
	if err := SaveCLIConfig(cfg); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{tmpDir, "error-agent:/tmp/test"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for server error")
	}
}

func TestDeployCommand_EmptySshfsMount(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	mock := &deployMockServer{
		agent: &v1.AgentSummary{
			AgentId: "test-agent",
			Status:  "running",
		},
	}
	srv := newTestServer(t, mock)
	defer srv.Close()

	cfg := &CLIConfig{
		ActiveServer: "test",
		Servers: map[string]ServerEntry{
			"test": {URL: srv.URL},
		},
	}
	if err := SaveCLIConfig(cfg); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}

	cmd := NewDeployCommand()
	cmd.SetArgs([]string{tmpDir, "test-agent:/tmp/test"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for empty sshfs mount")
	}
}

// deployTestSSHFSMount is the agent mount used by the deploy failure-path
// tests. The mount's host is rewritten to the address the client actually
// reached (the mock server's 127.0.0.1), exactly as the cp tests observe.
const deployTestSSHFSMount = "sshfs -o IdentityFile=/etc/bunkerd/ssh/test-agent -o idmap=user -o allow_other bunker-test-agent@bunker-host:/home/bunker-test-agent /mnt/bunker/test-agent"

// setupDeployFailureTest prepares a HOME with a CLI config pointing at a mock
// server whose agent has the standard sshfs mount, plus the agent's local SSH
// key and a local directory to deploy, so the command reaches the scp step.
// It returns the local directory.
func setupDeployFailureTest(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	keyPath := filepath.Join(tmpDir, ".config", "bunker", "keys", "test-agent")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	if err := os.WriteFile(keyPath, []byte("PRIVATE KEY"), 0600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	localDir := filepath.Join(tmpDir, "payload")
	if err := os.MkdirAll(localDir, 0755); err != nil {
		t.Fatalf("mkdir local dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "app.conf"), []byte("payload"), 0644); err != nil {
		t.Fatalf("write local file: %v", err)
	}

	mock := &deployMockServer{
		agent: &v1.AgentSummary{
			AgentId:    "test-agent",
			Status:     "running",
			SshfsMount: deployTestSSHFSMount,
		},
	}
	srv := newTestServer(t, mock)
	t.Cleanup(srv.Close)

	cfg := &CLIConfig{
		ActiveServer: "custom-server",
		Servers: map[string]ServerEntry{
			"custom-server": {URL: srv.URL},
		},
	}
	if err := SaveCLIConfig(cfg); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}
	return localDir
}

// deploySSHFailureBinDir writes an `ssh` stub that always fails with raw
// transfer noise and puts it first on PATH — the tar-pipe counterpart of
// scpFailureBinDir: the deploy transfer child is ssh now, and any other
// binary the command shells out to is a test failure waiting to happen (the
// probes must go through their seams).
func deploySSHFailureBinDir(t *testing.T) {
	t.Helper()
	binDir := t.TempDir()
	sshStub := filepath.Join(binDir, "ssh")
	script := "#!/bin/sh\necho \"ssh: /tmp/payload: Permission denied\" >&2\nexit 1\n"
	if err := os.WriteFile(sshStub, []byte(script), 0755); err != nil {
		t.Fatalf("write ssh stub: %v", err)
	}
	t.Setenv("PATH", binDir)
}

// runDeployCommand executes the deploy command capturing stdout and stderr.
func runDeployCommand(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := NewDeployCommand()
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errBuf.String(), err
}

// TestDeployCommand_TransferFailureOwnershipHint covers the failure-tolerance
// contract of the post-transfer ownership probe on the tar-pipe deploy path
// (mirror of DF-BUNKER-17 for bunker cp): the raw transfer error is always
// kept, and the hint appears exactly when the probe reports an existing
// destination directory owned by someone other than the agent user. Every
// probe outcome that is not "other owner" must stay silent rather than
// invent advice.
func TestDeployCommand_TransferFailureOwnershipHint(t *testing.T) {
	t.Setenv(SessionTargetEnvVar, "custom-server")
	// MOUNT-012: buildSSHProbeArgs now emits mux options that create
	// ~/.bunker/mux — isolate HOME so no config is written to the shared test home.
	t.Setenv("HOME", t.TempDir())
	const remotePath = "/tmp/payload"

	tests := []struct {
		name     string
		probeOut string
		probeErr error
		wantHint bool
	}{
		{name: "existing host-owned destination gets a hint", probeOut: "root:root", wantHint: true},
		{name: "existing other-user destination gets a hint", probeOut: "ubuntu:ubuntu", wantHint: true},
		{name: "existing agent-owned destination stays silent", probeOut: "bunker-test-agent:bunker-test-agent", wantHint: false},
		{name: "probe failure (unreachable host) stays silent", probeErr: errors.New("ssh: connect to host bunker-host port 22: Connection refused"), wantHint: false},
		{name: "probe timeout stays silent", probeErr: context.DeadlineExceeded, wantHint: false},
		{name: "empty probe output (destination absent) stays silent", probeOut: "", wantHint: false},
		{name: "unparseable probe output stays silent", probeOut: "stat: cannot statx", wantHint: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			localDir := setupDeployFailureTest(t)
			deploySSHFailureBinDir(t)

			var probedKey, probedHost, probedPath string
			var probedPort uint32
			old := cpOwnershipProbeFn
			cpOwnershipProbeFn = func(keyPath string, port uint32, userAtHost, remotePath string) (string, error) {
				probedKey, probedPort, probedHost, probedPath = keyPath, port, userAtHost, remotePath
				return tt.probeOut, tt.probeErr
			}
			t.Cleanup(func() { cpOwnershipProbeFn = old })

			out, errOut, err := runDeployCommand(t, localDir, "test-agent:"+remotePath)

			if err == nil {
				t.Fatalf("deploy succeeded against a failing ssh stub (out=%q)", out)
			}
			// The raw transfer error text must survive, unchanged.
			if !strings.Contains(err.Error(), "tar pipe over ssh:") {
				t.Errorf("error %q lost the original tar-pipe error", err)
			}
			if !strings.Contains(errOut, "Permission denied") {
				t.Errorf("stderr %q lost the streamed ssh noise", errOut)
			}
			if !strings.Contains(errOut, "tar pipe failed:") {
				t.Errorf("stderr %q lost the partial-tree report", errOut)
			}
			// The probe must have run over the agent's own SSH path (key,
			// default port, user@host) and against the DESTINATION DIRECTORY
			// itself. The mount's host is rewritten to the server URL's
			// hostname, which the mock server makes 127.0.0.1.
			keyPath, _ := defaultSSHKeyPath("test-agent")
			if probedKey != keyPath || probedHost != "bunker-test-agent@127.0.0.1" || probedPort != 22 {
				t.Errorf("probe used key=%q port=%d host=%q, want key=%q port=22 host=bunker-test-agent@127.0.0.1",
					probedKey, probedPort, probedHost, keyPath)
			}
			if probedPath != remotePath {
				t.Errorf("probe path = %q, want the destination directory %q", probedPath, remotePath)
			}
			if strings.Contains(out, "Deployed ") {
				t.Errorf("stdout reports success on a failed deploy: %q", out)
			}
			if tt.wantHint {
				if !strings.Contains(errOut, "Hint:") {
					t.Fatalf("stderr %q missing the ownership hint", errOut)
				}
				if !strings.Contains(errOut, tt.probeOut) {
					t.Errorf("stderr %q does not name the current owner %q", errOut, tt.probeOut)
				}
				if !strings.Contains(errOut, "bunker-test-agent") {
					t.Errorf("stderr %q does not name the agent user", errOut)
				}
				if !strings.Contains(errOut, "remove it") {
					t.Errorf("stderr %q does not carry the remedy", errOut)
				}
				return
			}
			if strings.Contains(errOut, "Hint:") {
				t.Errorf("stderr %q printed a hint it could not justify", errOut)
			}
		})
	}
}

// TestDeployCommand_PullShapedInvocation is the recursive-copy mirror of
// TestCpCommand_PullShapedInvocation (DF-BUNKER-97): `bunker deploy` copies
// local → agent, so a pull-shaped invocation (agent source, local destination)
// gets the remediation naming `bunker pull --recursive`, scp over the agent's
// stored key and the sshfs mount — while every genuinely local or malformed
// invocation keeps the existing destination-format error.
func TestDeployCommand_PullShapedInvocation(t *testing.T) {
	t.Setenv(SessionTargetEnvVar, "")

	tests := []struct {
		name    string
		src     string
		dest    string
		setup   func(t *testing.T) string // overrides src when non-nil
		want    []string
		wantNot []string
	}{
		{
			name: "an agent source with a local destination gets the pull remediation",
			src:  "dfb-1016:/srv/app",
			dest: "/tmp/out",
			want: []string{
				"pull from an agent is not supported by bunker deploy",
				"scp -i ~/.config/bunker/keys/dfb-1016",
				"bunker-dfb-1016@<host>:/srv/app",
				"bunker pull --recursive dfb-1016 /srv/app /tmp/out",
				"bunker mount dfb-1016",
			},
			wantNot: []string{"destination must be"},
		},
		{
			name:    "both arguments local keeps the destination-format error",
			src:     "/does/not/exist",
			dest:    "nocolon",
			want:    []string{"destination must be <agent-id>:/path"},
			wantNot: []string{"not supported by"},
		},
		{
			name: "a push-shaped invocation is untouched and reaches the binding refusal",
			setup: func(t *testing.T) string {
				t.Helper()
				dir := filepath.Join(t.TempDir(), "payload")
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatalf("mkdir payload: %v", err)
				}
				return dir
			},
			dest:    "abc123:/tmp/app",
			want:    []string{"no target bound"},
			wantNot: []string{"not supported by"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			src := tt.src
			if tt.setup != nil {
				src = tt.setup(t)
			}

			out, _, err := runDeployCommand(t, src, tt.dest)
			if err == nil {
				t.Fatalf("deploy %q %q succeeded, want an error (stdout=%q)", src, tt.dest, out)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err, want)
				}
			}
			for _, not := range tt.wantNot {
				if strings.Contains(err.Error(), not) {
					t.Errorf("error %q should not contain %q", err, not)
				}
			}
			if strings.Contains(out, "Deployed ") {
				t.Errorf("stdout reports a deploy that never happened: %q", out)
			}
		})
	}
}

// ── PERF-026: recursive deploy → tar pipe — identity pinning + partial-tree ──

// TestDeployTarPipeSSHArgsPinsConnection is AC1 for the tar-pipe path: the
// ssh argv that receives the archive must carry the same "-o
// IdentitiesOnly=yes" + "-i <key>" pair the scp path carried (without it a
// loaded ssh-agent burns the target's MaxAuthTries before the agent's own
// key is offered, aborting mid-tree), plus the same key/port/user@host and a
// remote mkdir-and-extract that lands the tree's CONTENTS at the named
// destination.
func TestDeployTarPipeSSHArgsPinsConnection(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // mux dir isolation (MOUNT-012)

	const keyPath = "/home/u/.bunker/keys/abc123"
	for _, port := range []uint32{22, 2222} {
		args := buildTarPipeSSHArgs(keyPath, port, "bunker-abc123@10.0.0.5", "/home/bunker-abc123/tree")

		if got := scpIdentityArgs(t, args); got != keyPath {
			t.Errorf("port %d: -i value = %q, want the agent key %q", port, got, keyPath)
		}
		if got := findOption(args, "IdentitiesOnly"); got != "yes" {
			t.Errorf("port %d: IdentitiesOnly = %q, want yes", port, got)
		}
		if got := findOption(args, "ConnectTimeout"); got != "10" {
			t.Errorf("port %d: ConnectTimeout = %q, want 10", port, got)
		}
		// ssh takes a lowercase -p for the port (scp's builder used -P).
		if want := fmt.Sprintf("%d", port); args[len(args)-4] != "-p" || args[len(args)-3] != want {
			t.Errorf("port %d: malformed deploy argv tail: %v", port, args)
		}
		if args[len(args)-2] != "bunker-abc123@10.0.0.5" {
			t.Errorf("port %d: destination operand = %q, want bunker-abc123@10.0.0.5", port, args[len(args)-2])
		}
		wantCmd := "mkdir -p '/home/bunker-abc123/tree' && tar -C '/home/bunker-abc123/tree' -xpf -"
		if args[len(args)-1] != wantCmd {
			t.Errorf("port %d: remote command = %q, want %q", port, args[len(args)-1], wantCmd)
		}
	}
}

// TestDeployCommand_TarPipeInvocationCarriesIdentitiesOnly drives the REAL
// deploy against a recording ssh stub: the wiring — not just the builder —
// must hand ssh the agent key and IdentitiesOnly, stream a valid tar archive
// of the source tree as stdin, extract remotely at the named destination,
// and still run the post-transfer chown. The stub answers the transfer
// invocation by capturing stdin (the tar stream) and the chown invocation
// with success, so the full command runs end-to-end without a host.
func TestDeployCommand_TarPipeInvocationCarriesIdentitiesOnly(t *testing.T) {
	t.Setenv(SessionTargetEnvVar, "custom-server")
	localDir := setupDeployFailureTest(t)

	binDir := t.TempDir()
	argvRecord := filepath.Join(t.TempDir(), "ssh-argv.txt")
	tarRecord := filepath.Join(t.TempDir(), "tar-stream.tar")
	sshStub := filepath.Join(binDir, "ssh")
	script := "#!/bin/sh\n" +
		// PATH is stub-only for the command under test; the stub itself
		// still needs coreutils' cat to capture the stream.
		"PATH=/usr/bin:/bin\nexport PATH\n" +
		"printf '%s\\n' \"$@\" >> \"$DEPLOY_SSH_ARGV\"\n" +
		"case \"$*\" in\n" +
		"  *\"tar -C\"*) cat > \"$DEPLOY_TAR_RECORD\"; exit 0 ;;\n" +
		"  *\"chown -R\"*) exit 0 ;;\n" +
		"esac\n" +
		"echo \"ssh stub: unexpected invocation\" >&2\nexit 99\n"
	if err := os.WriteFile(sshStub, []byte(script), 0755); err != nil {
		t.Fatalf("write ssh stub: %v", err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("DEPLOY_SSH_ARGV", argvRecord)
	t.Setenv("DEPLOY_TAR_RECORD", tarRecord)

	out, _, err := runDeployCommand(t, localDir, "test-agent:/tmp/payload")
	if err != nil {
		t.Fatalf("deploy failed against the recording ssh stub: %v", err)
	}
	if !strings.Contains(out, "Deployed ") {
		t.Errorf("stdout %q does not report a successful deploy", out)
	}

	raw, readErr := os.ReadFile(argvRecord)
	if readErr != nil {
		t.Fatalf("ssh was never invoked: %v", readErr)
	}
	argv := string(raw)
	keyPath, _ := defaultSSHKeyPath("test-agent")
	for _, want := range []string{
		"-o\nIdentitiesOnly=yes",
		"-i\n" + keyPath,
		"-p\n22\n",
		"bunker-test-agent@127.0.0.1",
		"mkdir -p '/tmp/payload' && tar -C '/tmp/payload' -xpf -",
		// The chown that fixes ownership after the transfer is preserved.
		"chown -R bunker-test-agent:bunker-test-agent /tmp/payload",
	} {
		if !strings.Contains(argv, want) {
			t.Errorf("executed ssh argv missing %q; got:\n%s", want, argv)
		}
	}

	// The recorded stdin must be a well-formed tar archive holding the
	// source tree's contents.
	stream, err := os.Open(tarRecord)
	if err != nil {
		t.Fatalf("tar stream was never recorded: %v", err)
	}
	defer func() { _ = stream.Close() }()
	tr := tar.NewReader(stream)
	sawFile := false
	for {
		hdr, hdrErr := tr.Next()
		if hdrErr == io.EOF {
			break
		}
		if hdrErr != nil {
			t.Fatalf("recorded stream is not a valid tar archive: %v", hdrErr)
		}
		if hdr.Name != "app.conf" {
			continue
		}
		sawFile = true
		body, readAllErr := io.ReadAll(tr)
		if readAllErr != nil {
			t.Fatalf("read app.conf from the archive: %v", readAllErr)
		}
		if string(body) != "payload" {
			t.Errorf("archived app.conf = %q, want %q", body, "payload")
		}
	}
	if !sawFile {
		t.Error("recorded tar stream is missing app.conf")
	}
}

// TestDeployCommand_PartialTransferReported is AC2 for the tar-pipe path — the
// exact shape of the GAP-144 finding: a tree of 3 files whose transfer died
// after 2 must report that ratio instead of leaving "exit status 1" alone.
func TestDeployCommand_PartialTransferReported(t *testing.T) {
	t.Setenv(SessionTargetEnvVar, "custom-server")

	tests := []struct {
		name     string
		landed   int
		countErr error
		want     []string
	}{
		{
			name:   "partial tree measured",
			landed: 2,
			want:   []string{"tar pipe failed: 2 of 3 files landed", "destination may be incomplete", "/tmp/payload"},
		},
		{
			name:   "nothing landed",
			landed: 0,
			want:   []string{"tar pipe failed: 0 of 3 files landed", "destination may be incomplete"},
		},
		{
			name:     "unmeasurable destination still warns",
			countErr: errors.New("ssh: connect to host 127.0.0.1 port 22: Connection refused"),
			want:     []string{"destination /tmp/payload may be incomplete", "could not be measured"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			localDir := setupDeployFailureTest(t)
			// Three source files, so the reported denominator is a real count.
			for _, name := range []string{"b.conf", "c.conf"} {
				if err := os.WriteFile(filepath.Join(localDir, name), []byte("payload"), 0644); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}
			deploySSHFailureBinDir(t)

			oldCount := scpFileCountFn
			scpFileCountFn = func(string, uint32, string, string) (int, error) { return tt.landed, tt.countErr }
			t.Cleanup(func() { scpFileCountFn = oldCount })
			oldProbe := cpOwnershipProbeFn
			cpOwnershipProbeFn = func(string, uint32, string, string) (string, error) { return "", nil }
			t.Cleanup(func() { cpOwnershipProbeFn = oldProbe })

			out, errOut, err := runDeployCommand(t, localDir, "test-agent:/tmp/payload")
			if err == nil {
				t.Fatalf("deploy succeeded against a failing ssh stub (out=%q)", out)
			}
			if !strings.Contains(err.Error(), "tar pipe over ssh:") {
				t.Errorf("error %q lost the original tar-pipe error", err)
			}
			for _, want := range tt.want {
				if !strings.Contains(errOut, want) {
					t.Errorf("stderr %q missing %q", errOut, want)
				}
			}
			if !strings.Contains(errOut, "re-run the deploy before using it") {
				t.Errorf("stderr %q does not name the remedy", errOut)
			}
			if strings.Contains(out, "Deployed ") {
				t.Errorf("stdout reports a deploy that did not complete: %q", out)
			}
		})
	}
}

// TestDeployCopyBudgetScalesWithTree pins the transfer deadline: a flat budget
// killed the live GAP-144 reproduction after 41 of 290 files (~0.7s/file on the
// wire), so the recursive budget must grow with the tree and still terminate.
func TestDeployCopyBudgetScalesWithTree(t *testing.T) {
	tests := []struct {
		files int
		want  time.Duration
	}{
		{0, copyChildBudget},
		{1, copyChildBudget + deployCopyPerFileBudget},
		{290, copyChildBudget + 290*deployCopyPerFileBudget},
		{100000, maxDeployCopyBudget},
	}
	for _, tt := range tests {
		if got := deployCopyBudget(tt.files); got != tt.want {
			t.Errorf("deployCopyBudget(%d) = %s, want %s", tt.files, got, tt.want)
		}
	}

	// Monotonic, and never below the single-file floor.
	prev := time.Duration(0)
	for _, files := range []int{0, 1, 10, 290, 1000, 100000} {
		got := deployCopyBudget(files)
		if got < prev {
			t.Errorf("deployCopyBudget(%d) = %s shrank below the previous step %s", files, got, prev)
		}
		if got < copyChildBudget {
			t.Errorf("deployCopyBudget(%d) = %s is below the copyChildBudget floor %s", files, got, copyChildBudget)
		}
		prev = got
	}
}

// GetSpawnProgress is unimplemented in this mock (DOGFOOD-015 handler surface).
func (m *deployMockServer) GetSpawnProgress(context.Context, *connect.Request[v1.GetSpawnProgressRequest]) (*connect.Response[v1.GetSpawnProgressResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

// ── PERF-026: the local half of the tar pipe ─────────────────────────────────

// TestWriteDeployTarStreamPreservesTree pins the archive the deploy writes:
// it must be a well-formed tar holding the tree's CONTENTS (not its root
// name), with regular-file contents and permission bits, directories (incl.
// empty ones) and symlinks preserved — everything recursive scp used to
// carry across.
func TestWriteDeployTarStreamPreservesTree(t *testing.T) {
	root := t.TempDir()
	files := map[string]struct {
		body string
		mode os.FileMode
	}{
		"app.conf":         {body: "payload", mode: 0644},
		"run.sh":           {body: "#!/bin/sh\n", mode: 0755},
		"sub/b.conf":       {body: "b", mode: 0400},
		"sub/deeper/c.txt": {body: "", mode: 0600},
	}
	for name, tt := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(name), err)
		}
		if err := os.WriteFile(path, []byte(tt.body), tt.mode); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "empty-dir"), 0755); err != nil {
		t.Fatalf("mkdir empty-dir: %v", err)
	}
	linkName := "link-to-app"
	if runtime.GOOS == "windows" {
		// os.Symlink needs privileges on Windows; the symlink assertion is
		// POSIX-only and skipped there.
		linkName = ""
	} else if err := os.Symlink("app.conf", filepath.Join(root, linkName)); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	var buf bytes.Buffer
	filesN, err := writeDeployTarStream(&buf, root)
	if err != nil {
		t.Fatalf("writeDeployTarStream: %v", err)
	}
	if filesN != len(files) {
		t.Errorf("archived %d regular files, want %d", filesN, len(files))
	}

	type entry struct {
		typeflag byte
		body     string
		link     string
		mode     int64
	}
	got := map[string]entry{}
	tr := tar.NewReader(&buf)
	for {
		hdr, hdrErr := tr.Next()
		if hdrErr == io.EOF {
			break
		}
		if hdrErr != nil {
			t.Fatalf("archive is not a valid tar: %v", hdrErr)
		}
		name := strings.TrimSuffix(hdr.Name, "/")
		e := entry{typeflag: hdr.Typeflag, link: hdr.Linkname, mode: hdr.Mode}
		if hdr.Typeflag == tar.TypeReg {
			body, readErr := io.ReadAll(tr)
			if readErr != nil {
				t.Fatalf("read %s from the archive: %v", name, readErr)
			}
			e.body = string(body)
		}
		got[name] = e
	}

	if _, ok := got[filepath.Base(root)]; ok {
		t.Error("archive holds the root directory name; the destination must receive the tree's CONTENTS")
	}
	for name, want := range files {
		e, ok := got[name]
		if !ok {
			t.Errorf("archive is missing file %q", name)
			continue
		}
		if e.typeflag != tar.TypeReg {
			t.Errorf("%s: typeflag = %c, want a regular file", name, e.typeflag)
		}
		if e.body != want.body {
			t.Errorf("%s: contents = %q, want %q", name, e.body, want.body)
		}
		if e.mode&0o777 != int64(want.mode)&0o777 {
			t.Errorf("%s: mode = %#o, want perm bits %#o", name, e.mode&0o777, want.mode&0o777)
		}
	}
	if e, ok := got["sub"]; !ok || e.typeflag != tar.TypeDir {
		t.Errorf("archive is missing the sub directory (got %+v, ok=%v)", e, ok)
	}
	if e, ok := got["empty-dir"]; !ok || e.typeflag != tar.TypeDir {
		t.Error("archive is missing the empty directory: an scp -r deploy kept it")
	}
	if linkName != "" {
		if e, ok := got[linkName]; !ok || e.typeflag != tar.TypeSymlink || e.link != "app.conf" {
			t.Errorf("archive entry for %q = %+v, want a symlink to app.conf", linkName, e)
		}
	}
}

// TestWriteDeployTarStreamUnreadableEntryFails pins the loud-failure path: an
// entry the deploy cannot read must abort the archive (the remote then sees a
// truncated stream and the deploy reports the partial tree) instead of
// silently shipping a hole.
func TestWriteDeployTarStreamUnreadableEntryFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the unreadable-file fixture needs a non-root POSIX account")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ok.txt"), []byte("fine"), 0644); err != nil {
		t.Fatalf("write ok.txt: %v", err)
	}
	secret := filepath.Join(root, "secret.key")
	if err := os.WriteFile(secret, []byte("s3cret"), 0600); err != nil {
		t.Fatalf("write secret.key: %v", err)
	}
	if err := os.Chmod(secret, 0000); err != nil {
		t.Fatalf("chmod secret.key: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(secret, 0600) }) // let TempDir cleanup work

	var buf bytes.Buffer
	if _, err := writeDeployTarStream(&buf, root); err == nil {
		t.Fatal("archiving an unreadable file must fail loudly, not silently truncate the tree")
	} else if !strings.Contains(err.Error(), "secret.key") {
		t.Errorf("error %q does not name the unreadable entry", err)
	}
}

// BenchmarkDeployTarStream pins the local half of the PERF-026 tar-pipe
// transfer path: archiving the source tree in-process is the CPU work the
// deploy adds to the SSH stream, and this benchmark catches a regression
// without a live host. The fixture is a deterministic 240-file tree sized
// like the row's measurement (84KB across 37 files).
func BenchmarkDeployTarStream(b *testing.B) {
	root := b.TempDir()
	const (
		dirs        = 8
		filesPerDir = 30
	)
	var total int64
	for d := 0; d < dirs; d++ {
		dir := filepath.Join(root, fmt.Sprintf("dir-%02d", d))
		if err := os.MkdirAll(dir, 0755); err != nil {
			b.Fatal(err)
		}
		for f := 0; f < filesPerDir; f++ {
			body := fmt.Sprintf("file %02d-%02d: deterministic deploy payload for the tar-pipe benchmark\n", d, f) +
				strings.Repeat("0123456789abcdef", 16)
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%02d.txt", f)), []byte(body), 0644); err != nil {
				b.Fatal(err)
			}
			total += int64(len(body))
		}
	}
	b.SetBytes(total)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := writeDeployTarStream(io.Discard, root); err != nil {
			b.Fatalf("writeDeployTarStream: %v", err)
		}
	}
}

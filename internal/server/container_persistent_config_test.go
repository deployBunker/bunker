package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/deployBunker/bunker/internal/config"
	"github.com/deployBunker/bunker/internal/resource"
	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
	bunkerv1connect "github.com/deployBunker/bunker/proto/bunker/v1/bunkerv1connect"
)

func TestContainerModePersistentExecRouting(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[enabled], func(t *testing.T) {
			home := t.TempDir()
			logPath, statePath := installPersistentStubDocker(t, home)
			sshLog := installStubSSH(t)
			old := execSSHPersistentBuilder
			execSSHPersistentBuilder = func(ctx context.Context, id, key, ignoredHome, command string, args []string, disclosed bool, image string) (*exec.Cmd, error) {
				remote, err := buildAgentPersistentExecCommand(id, home, command, args, disclosed, image)
				if err != nil {
					return nil, err
				}
				return exec.CommandContext(ctx, "sh", "-c", remote), nil
			}
			t.Cleanup(func() { execSSHPersistentBuilder = old })
			logger := testDiscardLogger()
			tracker := resource.NewTracker(10, logger)
			if err := tracker.Register(&resource.AgentRecord{AgentID: imgTestAgentID, Status: "running", SshPrivateKeyPath: imgTestKeyPath, Image: imgTestRef}); err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultConfig()
			cfg.ContainerModePersistent = enabled
			svc := &bunkerdService{cfg: cfg, logger: logger, tracker: tracker}
			path, handler := bunkerv1connect.NewBunkerdHandler(svc)
			mux := http.NewServeMux()
			mux.Handle(path, handler)
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			client := bunkerv1connect.NewBunkerdClient(srv.Client(), srv.URL)
			call := func() string {
				stream, err := client.ExecAgent(context.Background(), connect.NewRequest(&v1.ExecAgentRequest{AgentId: imgTestAgentID, Command: "echo", Args: []string{"hello"}}))
				if err != nil {
					t.Fatal(err)
				}
				var output strings.Builder
				for stream.Receive() {
					output.Write(stream.Msg().GetStdout())
				}
				if err := stream.Err(); err != nil {
					t.Fatal(err)
				}
				if err := stream.Close(); err != nil {
					t.Fatal(err)
				}
				return output.String()
			}
			out := call()
			if !enabled {
				got := readArgvFile(t, sshLog)
				want := buildExecSSHCommandImage(context.Background(), imgTestAgentID, imgTestKeyPath, imgTestHome, "echo", []string{"hello"}, false, imgTestRef).Args[1:]
				if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
					t.Fatalf("off path drift: got %q want %q", got, want)
				}
				if readStubLog(t, logPath) != "" {
					t.Fatal("off path invoked persistent docker")
				}
				return
			}
			if !strings.Contains(out, "hello") {
				t.Fatalf("command output %q", out)
			}
			log := readStubLog(t, logPath)
			for _, want := range []string{"VERB run\nARG run\nARG -d\n", "ARG " + imgTestRef + "\nARG sleep\nARG infinity\n", "VERB exec\n"} {
				if !strings.Contains(log, want) {
					t.Fatalf("missing %q: %s", want, log)
				}
			}
			// Cancel an active session after its output proves docker exec started.
			ctx, cancel := context.WithCancel(context.Background())
			stream, err := client.ExecAgent(ctx, connect.NewRequest(&v1.ExecAgentRequest{
				AgentId: imgTestAgentID, Command: "sh", Args: []string{"-c", "echo ready; sleep 2"},
			}))
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			if !stream.Receive() || !strings.Contains(string(stream.Msg().GetStdout()), "ready") {
				cancel()
				t.Fatalf("active exec did not signal readiness: %v", stream.Err())
			}
			cancel()
			_ = stream.Close()
			if _, err := os.Stat(statePath); err != nil {
				t.Fatalf("container missing after disconnect: %v", err)
			}
			if err := os.WriteFile(logPath, nil, 0600); err != nil {
				t.Fatal(err)
			}
			call()
			log = readStubLog(t, logPath)
			if strings.Contains(log, "VERB run\n") || strings.Contains(log, "VERB rm\n") || !strings.Contains(log, "VERB start\n") || !strings.Contains(log, "VERB exec\n") {
				t.Fatalf("reuse: %s", log)
			}
			if err := os.WriteFile(statePath, []byte("stale-image:old\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(logPath, nil, 0600); err != nil {
				t.Fatal(err)
			}
			call()
			log = readStubLog(t, logPath)
			if !strings.Contains(log, "VERB rm\n") || !strings.Contains(log, "VERB run\n") || !strings.Contains(log, "VERB exec\n") {
				t.Fatalf("image mismatch: %s", log)
			}
			state, err := os.ReadFile(statePath)
			if err != nil || strings.TrimSpace(string(state)) != imgTestRef {
				t.Fatalf("image after recreate %q: %v", state, err)
			}
		})
	}
}

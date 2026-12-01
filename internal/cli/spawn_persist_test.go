package cli

import (
	"strings"
	"testing"
)

// TestSpawn_PersistAndTTLConflictIsRefused pins SURF-020 AC1's refusal arm at
// the CLI boundary: --persist together with --ttl is a conflict (the box
// never expires, so the TTL would be silently meaningless) and must fail fast
// with an explicit error — never silently drop one of the two. The check runs
// before any config load or RPC, so the command fails without a daemon.
func TestSpawn_PersistAndTTLConflictIsRefused(t *testing.T) {
	cmd := NewSpawnCommand()
	cmd.SetArgs([]string{"--persist", "--ttl", "6h"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	err := cmd.Execute()
	if err == nil {
		t.Fatal("spawn --persist --ttl 6h was accepted; the conflict must be refused")
	}
	if !strings.Contains(err.Error(), "--persist and --ttl conflict") {
		t.Fatalf("error %q does not name the --persist/--ttl conflict", err.Error())
	}
	if !strings.Contains(err.Error(), "6h") {
		t.Fatalf("error %q does not quote the refused ttl", err.Error())
	}
}

// TestSpawn_PersistFlagRegistered pins the flag's existence and default:
// `spawn --persist` is a bool defaulting to false (not persistent).
func TestSpawn_PersistFlagRegistered(t *testing.T) {
	cmd := NewSpawnCommand()
	f := cmd.Flags().Lookup("persist")
	if f == nil {
		t.Fatal("spawn is missing the --persist flag")
	}
	if f.DefValue != "false" {
		t.Errorf("--persist default = %q, want false", f.DefValue)
	}
	if !strings.Contains(f.Usage, "PERSISTENT") {
		t.Errorf("--persist usage does not describe the marking: %q", f.Usage)
	}
}

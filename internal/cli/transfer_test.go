package cli

import (
	"strings"
	"testing"
)

// TestUseBulkTransfer is the table proof for the SURF-014 routing decision:
// flag ON + bulk size => bunker cp; small file or flag OFF => mount path
// unchanged (false).
func TestUseBulkTransfer(t *testing.T) {
	cases := []struct {
		name    string
		size    int64
		enabled bool
		want    bool
	}{
		{"flag on, tiny file stays on the mount", 1, true, false},
		{"flag on, one byte below threshold stays on the mount", BulkTransferThresholdBytes - 1, true, false},
		{"flag on, exactly at threshold routes to bunker cp", BulkTransferThresholdBytes, true, true},
		{"flag on, 637M measured payload routes to bunker cp", 637 << 20, true, true},
		{"flag off, bulk payload keeps historical mount path", 637 << 20, false, false},
		{"flag off, small file keeps mount path", 1, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := UseBulkTransfer(tc.size, tc.enabled); got != tc.want {
				t.Errorf("UseBulkTransfer(%d, %v) = %v, want %v", tc.size, tc.enabled, got, tc.want)
			}
		})
	}
}

// TestLargeFileMountWarning: the warning fires only on the bulk path, names
// both the problem and the remedy, and is EMPTY (nothing printed at all)
// when the flag is off or the file is small — append-only, exit codes and
// machine-parsed output untouched.
func TestLargeFileMountWarning(t *testing.T) {
	if w := LargeFileMountWarning(BulkTransferThresholdBytes, false); w != "" {
		t.Errorf("flag off must print nothing, got %q", w)
	}
	if w := LargeFileMountWarning(1024, true); w != "" {
		t.Errorf("small file must print nothing, got %q", w)
	}
	w := LargeFileMountWarning(BulkTransferThresholdBytes, true)
	if w == "" {
		t.Fatal("bulk payload with flag on must carry the advisory")
	}
	for _, want := range []string{"large file", "bunker cp", "bulk transfer"} {
		if !strings.Contains(w, want) {
			t.Errorf("advisory missing %q: %q", want, w)
		}
	}
}

// TestBulkTransferUsesBunkerCPDefault: the CLI resolver must default ON
// when no daemon config is present (documented behaviour, SURF-014). The
// config-file/env side is covered in internal/config/config_test.go.
func TestBulkTransferUsesBunkerCPDefault(t *testing.T) {
	// Point the resolver at a non-existent daemon config so the fallback
	// branch is deterministic regardless of the host.
	t.Setenv("BUNKERD_CONFIG", t.TempDir()+"/no-such-config.yaml")
	if !bulkTransferUsesBunkerCP() {
		t.Error("bulk_transfer_uses_bunker_cp must default ON when the daemon config is absent")
	}
}

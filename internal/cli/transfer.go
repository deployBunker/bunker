package cli

import "fmt"

// SURF-014 — bulk transfer routing.
//
// The sshfs mount is an EDIT channel; bulk belongs on `bunker cp`/scp.
// Measured 2026-09-23: a 637M clone write-through the mount reached 202M in
// ~10 minutes before the process wedged in uninterruptible D state; the same
// payload moved with `bunker cp` landed in 28s (7.3 MB/s — roughly 150x).
// Raw disk is not the limit (dd measured 890 MB/s to the workspace).

// BulkTransferThresholdBytes is the size at and above which a payload is
// classified bulk and takes the `bunker cp` path when
// bulk_transfer_uses_bunker_cp is ON (the default).
const BulkTransferThresholdBytes int64 = 8 << 20 // 8 MiB

// UseBulkTransfer is the routing decision for a payload of size bytes.
// flagEnabled is the effective bulk_transfer_uses_bunker_cp value (daemon
// config, default ON). Bulk payloads route via `bunker cp`; a small file —
// or any payload while the flag is OFF — returns false, i.e. the mount path
// stays byte for byte unchanged.
func UseBulkTransfer(size int64, flagEnabled bool) bool {
	if !flagEnabled {
		return false
	}
	return size >= BulkTransferThresholdBytes
}

// LargeFileMountWarning returns the append-only advisory for a payload that
// would take the slow mount path, or "" when no warning must fire (flag OFF
// or a small file). The empty string means NOTHING is printed, so machine-
// parsed primary output and exit codes are never touched — the warning is
// emitted by callers on stderr only.
func LargeFileMountWarning(size int64, flagEnabled bool) string {
	if !UseBulkTransfer(size, flagEnabled) {
		return ""
	}
	return fmt.Sprintf(
		"warning: large file (%d bytes >= %d) through the sshfs mount is ~150x slower than `bunker cp` — use `bunker cp` for bulk transfer, scp/deploy for trees; small files can stay on the mount (bulk_transfer_uses_bunker_cp=false silences this advisory)",
		size, BulkTransferThresholdBytes)
}

// bulkTransferUsesBunkerCP resolves the effective flag for CLI surfaces:
// the daemon config (--daemon-config > $BUNKERD_CONFIG >
// /etc/bunkerd/config.yaml, with the BUNKERD_BULK_TRANSFER_USES_BUNKER_CP
// env override applied inside config.Load) when it exists and parses,
// otherwise the documented default (ON) — a missing daemon config must not
// change the documented behaviour.
func bulkTransferUsesBunkerCP() bool {
	if cfg, ok := loadDaemonConfig(); ok {
		return cfg.BulkTransferUsesBunkerCP
	}
	return true
}

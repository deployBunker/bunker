//go:build unix

package cli

// flock-based exclusive lock for ssh-config mutations (unix builds).

import (
	"fmt"
	"os"
	"syscall"
)

// lockSSHConfigFile opens (creating, 0600) lockPath and takes an exclusive
// advisory flock, blocking until it is held. The returned func releases the
// lock and closes the fd; it is safe to defer.
func lockSSHConfigFile(lockPath string) (func(), error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("flock: %w", err)
	}
	return func() {
		// Best-effort release: a failed unlock still closes the fd, which
		// drops the lock anyway.
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

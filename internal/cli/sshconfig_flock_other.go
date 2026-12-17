//go:build !unix

package cli

// Non-unix builds have no flock: the mutation path degrades to an unlocked
// atomic write (temp + rename), which still cannot tear readers but offers no
// cross-process writer exclusion. The supported deployment surface for the
// CLI's ssh-config mutations is unix.

func lockSSHConfigFile(lockPath string) (func(), error) {
	return func() {}, nil
}

package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// sshfsUserHostRE extracts "user@host" from an sshfs mount command like:
//
//	sshfs -o IdentityFile=/path -o idmap=user -o allow_other bunker-abc@myhost:/home/bunker-abc /mnt/bunker/abc
var sshfsUserHostRE = regexp.MustCompile(`\b(bunker-\S+@\S+):`)

// NewCpCommand returns the `bunker cp` cobra command.
func NewCpCommand() *cobra.Command {
	var (
		serverName string
		sshPort    uint32
		sshKey     string
		sshHost    string
	)

	cmd := &cobra.Command{
		Use:   "cp <local-file> <agent-id>:/path",
		Short: "Copy a file to an agent's environment via SCP",
		Long: `Copy a local file into an agent's container using SCP.

The agent connection details (SSH user, host) are resolved from the bunkerd
API. The SSH host defaults to the hostname of the server config URL (the
address the client used to reach bunkerd) and can be overridden with
--ssh-host. The SSH key is read from ~/.bunker/keys/<agent-id> (saved at
spawn time) unless overridden with --ssh-key. After the copy, file ownership
is set to the agent user.

The destination format is <agent-id>:/path — the colon and path are required.

When the copy fails because the destination already exists on the agent host
and is owned by another user (e.g. a host-owned /tmp path), the CLI prints an
ownership hint naming the current owner and the agent's user instead of only
scp's raw error.

A failed transfer can leave a partial file at the destination. In that case the
CLI prints how many source files actually landed ("scp failed: X of Y files
landed, destination may be incomplete") so a half-written copy is never mistaken
for a complete one.

Examples:
  bunker cp ./config.yaml abc12345:/home/bunker-abc12345/config.yaml
  bunker cp secret.env def67890:/app/.env --ssh-port 2222
  bunker cp ./script.sh abc12345:/home/bunker-abc12345/bin/script.sh --ssh-key ~/.ssh/custom_key
  bunker cp ./app.conf abc12345:/app.conf --ssh-host 203.0.113.10

Pulling files: this command is push-only — a LOCAL file into the agent. Pulling
a file FROM an agent is NOT supported here: use 'bunker pull <agent-id>
<remote-path> [local-dir]' instead (requires a build from HEAD: it shipped after
v0.2.0), or pull over scp with the key spawn saved for the agent:

  scp -i ~/.config/bunker/keys/<agent-id> bunker-<agent-id>@<host>:<remote-path> <local-dir>

The sshfs mount ('bunker mount <agent-id>') is the other read path. A
pull-shaped invocation — '<agent-id>:<path>' as the FIRST argument and a local
path as the second — is refused and names these same remedies.`,

		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			localPath := args[0]
			dest := args[1]

			// Parse destination: <agent-id>:/path
			colonIdx := strings.Index(dest, ":")
			if colonIdx == -1 {
				// DF-BUNKER-97: this branch is exactly where a
				// pull-shaped invocation — the agent reference as the
				// SOURCE, a local path as the destination — lands, and
				// the bare "destination must be" error named neither
				// the reason nor a way out. Name both when the source
				// is an agent-side path.
				if isPullShapedSource(localPath) {
					return pullUnsupportedError("bunker cp", localPath, dest, false)
				}
				return fmt.Errorf("destination must be <agent-id>:/path, got %q", dest)
			}
			agentID := dest[:colonIdx]
			remotePath := dest[colonIdx+1:]
			if remotePath == "" {
				return fmt.Errorf("remote path is required in destination %q", dest)
			}
			if agentID == "" {
				return fmt.Errorf("agent ID is required in destination %q", dest)
			}

			// Validate local file exists
			localInfo, err := os.Stat(localPath)
			if err != nil {
				return fmt.Errorf("local file %q: %w", localPath, err)
			}
			if localInfo.IsDir() {
				return fmt.Errorf("%q is a directory — use 'bunker deploy' to copy directories", localPath)
			}

			// Load CLI config
			cfg, err := LoadCLIConfig()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			// Determine server
			// Fail-closed binding (GAP-093): mutating commands never fall
			// back to the shared active_server default.
			resolved, berr := SessionScopedTarget(serverName, cfg.ActiveServer)
			if berr != nil {
				return berr
			}
			serverName = resolved

			entry, ok := cfg.Servers[serverName]
			if !ok {
				return fmt.Errorf("server %q not found in config", serverName)
			}

			// Call GetAgent to resolve connection details
			client := newBunkerdClient(entry)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			req := connect.NewRequest(&v1.GetAgentRequest{AgentId: agentID})
			token := resolveToken(entry)
			if token != "" {
				req.Header().Set("Authorization", "Bearer "+token)
			}

			resp, err := client.GetAgent(ctx, req)
			if err != nil {
				return fmt.Errorf("get agent info: %w", err)
			}

			agent := resp.Msg.GetAgent()
			if agent == nil {
				return fmt.Errorf("agent %q not found", agentID)
			}

			// Resolve SSH user and host from the sshfs_mount command.
			userAtHost, err := resolveUserAtHost(entry, agent.GetSshfsMount(), sshHost)
			if err != nil {
				return fmt.Errorf("resolve agent host: %w", err)
			}

			// Resolve SSH key path
			keyPath := sshKey
			if keyPath == "" {
				keyPath, err = defaultSSHKeyPath(agentID)
				if err != nil {
					return fmt.Errorf("resolve SSH key: %w", err)
				}
			}

			if _, statErr := os.Stat(keyPath); statErr != nil {
				return fmt.Errorf("SSH key not found at %q — spawn the agent first or use --ssh-key", keyPath)
			}

			// Determine SSH port
			port := uint32(22)
			if sshPort > 0 {
				port = sshPort
			}

			// The transfer and the chown that follows it are long-lived LOCAL
			// children: they must not outlive this CLI (GAP-084). They run
			// under the shared long-lived-child contract (proc.go) — a
			// signal-aware context (SIGINT/SIGTERM/SIGHUP turns into a
			// cancellation instead of the CLI dying mid-syscall), an own
			// process group with a group-wide SIGTERM-then-SIGKILL teardown,
			// and the kernel parent-death backstop for the case NOTHING in
			// this process can run (kill -9).
			childCtx, stopChildren := newChildSignalContext()
			defer stopChildren()

			// PERF-020: the transfer no longer spawns an `scp` child by
			// default. The scp child paid its own WAN SSH handshake (measured
			// 2026-11-22 on bunker-las-03: 4.36–4.49s per 60-byte cp against
			// exec's 0.58s, where only the RPC round trip moves), and an
			// in-process SSH client cannot reach the ≤1.5s gate either
			// (~1.9–2.1s: dial + handshake + session, cp_daemon.go). The
			// default transfer streams through the daemon's ExecAgent with the
			// file as the remote stdin and the chown inside the same remote
			// shell — no client-side SSH connection at all. scp stays the
			// transport verbatim when the invocation overrides the SSH
			// identity (--ssh-host/--ssh-port/--ssh-key: a connection the
			// daemon cannot honor) or the file exceeds maxInprocFileBytes. The
			// long-lived-child contract above still governs this command: it
			// derives every budget below, and the signal-aware context is what
			// tears the stream down when the CLI is signalled.
			agentUser := strings.SplitN(userAtHost, "@", 2)[0]

			if cpShouldStreamViaDaemon(sshHost, sshPort, sshKey, localInfo.Size()) {
				streamCtx, cancelStream := context.WithTimeout(childCtx, singleFileCopyBudget(localInfo.Size()))
				streamErr := cpStreamViaDaemon(streamCtx, client, token, agentID, localPath, remotePath, localInfo.Mode(), cmd.ErrOrStderr())
				cancelStream()
				if streamErr != nil {
					if childCtx.Err() != nil {
						// The CLI was signalled: the stream was cancelled
						// through the same teardown, so report the
						// interruption instead of a misleading "context
						// canceled" and skip the probes.
						return fmt.Errorf("scp: interrupted by a shutdown signal — the copy was stopped")
					}
					// Same failure contract as the scp path (GAP-144 +
					// DF-BUNKER-17): the probes run through their own bounded
					// ssh children with the same identity.
					reportSCPFailureState(cmd.ErrOrStderr(), keyPath, port, userAtHost, remotePath, localPath)
					if hint := cpDestinationHint(keyPath, port, userAtHost, remotePath, agentUser); hint != "" {
						_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Hint: %s\n", hint)
					}
					// The chown's failure keeps today's chown wrap; the chmod's
					// carries its own name; everything else wraps as the
					// transfer's error ("scp: …") did.
					switch e := streamErr.(type) {
					case cpChownError:
						return fmt.Errorf("chown after scp: %w", e)
					case cpFixupError:
						return e
					}
					return fmt.Errorf("scp: %w", streamErr)
				}

				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Copied %s to %s:%s\n", localPath, agentID, remotePath)
				return nil
			}

			// ── scp child path (explicit SSH overrides and oversized files) ──
			// Execute SCP. The agent user is resolved BEFORE scp so the
			// failure path can name it in the ownership hint below.
			scpArgs := buildSCPArgs(keyPath, port, localPath, userAtHost, remotePath, false)
			scpCtx, cancelSCP := context.WithTimeout(childCtx, singleFileCopyBudget(localInfo.Size()))
			scpCmd := newLongLivedCommand(scpCtx, "scp", scpArgs...)
			scpCmd.Stdout = cmd.OutOrStdout()
			scpCmd.Stderr = cmd.ErrOrStderr()

			scpErr := runDetachedChildCommand(scpCmd)
			cancelSCP()
			if scpErr != nil {
				if childCtx.Err() != nil {
					// The CLI was signalled: the group teardown above already
					// reaped the transfer, so report the interruption instead
					// of a misleading "context canceled" and skip the probes.
					return fmt.Errorf("scp: interrupted by a shutdown signal — the copy was stopped")
				}
				// GAP-144: a failed scp can leave a PREFIX of the source at
				// the destination. Say how much landed before anything else,
				// so a partial copy cannot be mistaken for a complete one.
				reportSCPFailureState(cmd.ErrOrStderr(), keyPath, port, userAtHost, remotePath, localPath)
				// scp's own stderr already went to the user (streamed
				// above); it names no next step, so run ONE bounded probe
				// over the same SSH path to explain an existing
				// host-owned destination (DF-BUNKER-17). Best-effort: a
				// probe error/timeout only means "no hint". The raw scp
				// error text is kept either way.
				if hint := cpDestinationHint(keyPath, port, userAtHost, remotePath, agentUser); hint != "" {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Hint: %s\n", hint)
				}
				return fmt.Errorf("scp: %w", scpErr)
			}

			// Fix ownership: chown the file to the agent user. MOUNT-012: ride
			// the mux master scp just established (deploy.go chowns this way;
			// the missing mux triple here cost cp a second full handshake —
			// the same defect class the transfer fix removes by default).
			chownCtx, cancelChown := context.WithTimeout(childCtx, copyChildBudget)
			chownCmd := newLongLivedCommand(chownCtx, "ssh",
				sshMultiplexArgs(keyPath, port, userAtHost)...)
			chownCmd.Args = append(chownCmd.Args,
				"-o", "StrictHostKeyChecking=no",
				"-o", "UserKnownHostsFile=/dev/null",
				"-o", "LogLevel=ERROR",
				"-o", "ConnectTimeout=10",
				"-o", "IdentitiesOnly=yes",
				"-i", keyPath,
				"-p", fmt.Sprintf("%d", port),
				userAtHost,
				fmt.Sprintf("chown %s:%s %s", agentUser, agentUser, remotePath),
			)
			chownCmd.Stdout = cmd.OutOrStdout()
			chownCmd.Stderr = cmd.ErrOrStderr()

			chownErr := runDetachedChildCommand(chownCmd)
			cancelChown()
			if chownErr != nil {
				if childCtx.Err() != nil {
					return fmt.Errorf("chown after scp: interrupted by a shutdown signal")
				}
				return fmt.Errorf("chown after scp: %w", chownErr)
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Copied %s to %s:%s\n", localPath, agentID, remotePath)
			return nil
		},
	}

	cmd.Flags().StringVar(&serverName, "server", "", "Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default)")
	cmd.Flags().Uint32Var(&sshPort, "ssh-port", 0, "SSH port (default: 22)")
	cmd.Flags().StringVar(&sshKey, "ssh-key", "", "SSH private key path (default: ~/.bunker/keys/<agent-id>)")
	cmd.Flags().StringVar(&sshHost, "ssh-host", "", "SSH host override (default: hostname from server config URL)")

	return cmd
}

// parseSSHUserHost extracts "user@host" from an sshfs mount command string.
// The sshfs_mount format is:
//
//	sshfs -o IdentityFile=<path> -o idmap=user -o allow_other bunker-<id>@<host>:/home/bunker-<id> /mnt/bunker/<id>
func parseSSHUserHost(sshfsMount string) (string, error) {
	if sshfsMount == "" {
		return "", fmt.Errorf("sshfs_mount is empty — agent may not be fully spawned yet")
	}
	match := sshfsUserHostRE.FindStringSubmatch(sshfsMount)
	if match == nil {
		return "", fmt.Errorf("cannot parse user@host from sshfs_mount: %q", sshfsMount)
	}
	return match[1], nil
}

// buildSCPArgs constructs the arguments for the scp command.
//
// The identity pair ("-o IdentitiesOnly=yes" + "-i keyPath") is LOAD-BEARING
// and must never be dropped or reordered behind the destination (GAP-144):
// without it scp offers every key the local ssh-agent holds, and a target
// sshd with the default MaxAuthTries=6 kills the connection with "Too many
// authentication failures" before the agent's own key is ever tried. That
// arrives as a mid-tree transfer abort, not a clean refusal.
func buildSCPArgs(keyPath string, port uint32, localPath, userAtHost, remotePath string, recursive bool) []string {
	args := append([]string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=10",
		"-o", "IdentitiesOnly=yes",
	}, sshMultiplexArgs(keyPath, port, userAtHost)...)
	args = append(args,
		"-i", keyPath,
		"-P", fmt.Sprintf("%d", port),
	)
	if recursive {
		args = append(args, "-r")
	}
	args = append(args, localPath, fmt.Sprintf("%s:%s", userAtHost, remotePath))
	return args
}

// ── partial-transfer reporting (GAP-144) ────────────────────────────────────
//
// scp exits non-zero for a transfer that died part-way — an auth failure after
// MaxAuthTries, one unreadable/persistently-failing entry inside a recursive
// copy, a dropped connection. By then the destination holds a PREFIX of the
// source tree (measured once: 49 of 290 files), and any consumer that ignores
// the exit status — or only checks that the directory exists — runs against an
// incomplete directory and reports a green-looking, evidence-free result.
//
// The CLI does not delete the destination: it may have pre-existed with the
// agent's own data, and a failed copy is no license to remove it. Instead the
// failure is made LOUD by measuring how many source files are actually present
// at the destination and printing the counts (or, when the destination cannot
// be reached to measure, saying plainly that the count is unavailable).

// scpFileCountFunc is the injectable runner seam for the landed-file probe:
// tests substitute it to exercise every measurement outcome without a host.
type scpFileCountFunc func(keyPath string, port uint32, userAtHost, remotePath string) (int, error)

// scpFileCountFn counts the regular files present at a destination on the
// agent host. Package-level so it can be stubbed in tests.
var scpFileCountFn scpFileCountFunc = probeRemoteFileCount

// countLocalSourceFiles counts the regular files a copy would transfer: 1 for
// a single file, the recursive count for a directory. Symlinks are not counted
// (scp does not follow them by default), so the denominator is what the
// transfer was actually asked to move.
func countLocalSourceFiles(root string) (int, error) {
	info, err := os.Stat(root)
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 1, nil
	}
	count := 0
	walkErr := filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			// An unreadable entry does not abort the count: the figure is
			// used for a warning, and a partial denominator beats none.
			return nil
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.Type().IsRegular() {
			count++
		}
		return nil
	})
	if walkErr != nil {
		return 0, walkErr
	}
	return count, nil
}

// probeRemoteFileCount runs ONE bounded ssh command over the same SSH path scp
// just used (same key, port, user@host) and counts the regular files under the
// destination. A missing destination yields 0 with a nil error: find prints
// nothing to stdout (stderr is discarded) and wc still answers.
func probeRemoteFileCount(keyPath string, port uint32, userAtHost, remotePath string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cpProbeTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, "ssh", buildSSHCountArgs(keyPath, port, userAtHost, remotePath)...).Output()
	if err != nil {
		return 0, err
	}
	return parseRemoteFileCount(string(out))
}

// buildSSHCountArgs constructs the ssh argv for the landed-file probe: the same
// connection options as buildSCPArgs (same key/port/userAtHost, same
// IdentitiesOnly guard), with a file count instead of a transfer. The remote
// path is single-quoted for the remote POSIX shell.
func buildSSHCountArgs(keyPath string, port uint32, userAtHost, remotePath string) []string {
	return append([]string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=10",
		"-o", "IdentitiesOnly=yes",
	}, append(sshMultiplexArgs(keyPath, port, userAtHost),
		"-i", keyPath,
		"-p", fmt.Sprintf("%d", port),
		userAtHost,
		fmt.Sprintf("find %s -type f 2>/dev/null | wc -l", quotePOSIX(remotePath)),
	)...)
}

// parseRemoteFileCount reads the single integer `wc -l` prints. Anything else
// (an ssh banner, a stat error relayed to stdout, no output at all) is an
// error: an unmeasurable destination must not be read as "0 files landed".
func parseRemoteFileCount(out string) (int, error) {
	fields := strings.Fields(out)
	if len(fields) != 1 {
		return 0, fmt.Errorf("unexpected remote file count output %q", strings.TrimSpace(out))
	}
	n, err := strconv.Atoi(fields[0])
	if err != nil || n < 0 {
		return 0, fmt.Errorf("unparseable remote file count %q", strings.TrimSpace(out))
	}
	return n, nil
}

// reportSCPFailureState makes a half-finished transfer loud instead of leaving
// a silently partial destination behind (GAP-144). It never fails the caller:
// the scp error is what gets returned, and this only adds the missing context
// that turns "exit status 1" into "49 of 290 files landed".
//
// The landed figure is bounded by the source count: a destination that already
// held files can report more entries than the source has, and the probe cannot
// tell which of them are new — the degraded, honest number is the source total,
// with the warning still printed.
func reportSCPFailureState(w io.Writer, keyPath string, port uint32, userAtHost, remotePath, localSource string) {
	total, totalErr := countLocalSourceFiles(localSource)
	landed, countErr := scpFileCountFn(keyPath, port, userAtHost, remotePath)

	var detail string
	switch {
	case totalErr != nil:
		detail = fmt.Sprintf("destination %s may be incomplete — the source file count could not be read (%v)", remotePath, totalErr)
	case countErr != nil:
		detail = fmt.Sprintf("destination %s may be incomplete — the landed file count could not be measured (%v)", remotePath, countErr)
	default:
		if landed > total {
			landed = total
		}
		detail = fmt.Sprintf("%d of %d files landed, destination may be incomplete: %s", landed, total, remotePath)
	}
	_, _ = fmt.Fprintf(w, "scp failed: %s — remove it or re-run the copy before using it\n", detail)
}

// cpProbeTimeout bounds the post-failure ownership probe. It is deliberately
// short: one bounded round trip, never a retry (this is a message-quality
// fix, not a retry fix — DF-BUNKER-17).
const cpProbeTimeout = 10 * time.Second

// copyChildBudget bounds one transfer step of `bunker cp` / `bunker deploy`
// (scp, then the chown that follows it). It preserves the envelope those
// commands effectively had before GAP-084 — the 30s GetAgent deadline was
// handed straight to exec, so it was the transfer's deadline too — but it is
// now an explicit per-child budget derived from the command's SIGNAL context
// instead of a side effect of the RPC's: an over-running step still fails, and
// a signal still reaps the child while it runs.
const copyChildBudget = 30 * time.Second

const (
	// deployCopyPerFileBudget is how much extra wall clock one source file is
	// worth to a recursive deploy. Measured live on bunker-mvp while closing
	// GAP-144: a 290-file tree copied at ~0.7s/file, so the flat copyChildBudget
	// killed scp after 41 files and left the destination a partial tree.
	deployCopyPerFileBudget = 2 * time.Second
	// maxDeployCopyBudget caps the scaled budget, so a pathological tree (or a
	// wedged transfer) still terminates instead of hanging the CLI forever.
	maxDeployCopyBudget = 30 * time.Minute
)

// deployCopyBudget returns the deadline for the recursive scp step of
// `bunker deploy`. The copy is proportional to the number of source files, so a
// flat budget is wrong in both directions: too small and a real tree dies
// part-way (the GAP-144 symptom), too large and a wedged transfer lingers. This
// scales with the tree and stays bounded.
func deployCopyBudget(files int) time.Duration {
	budget := copyChildBudget
	if files > 0 {
		budget += time.Duration(files) * deployCopyPerFileBudget
	}
	if budget > maxDeployCopyBudget {
		return maxDeployCopyBudget
	}
	return budget
}

const (
	// singleFilePerMBBudget is how much extra wall clock one megabyte of a
	// SINGLE-file transfer is worth. Measured live 2026-11-24 on the fleet
	// link (bunker-las-03 over tailscale, ~0.86–1.9 MB/s) while closing
	// DF-BUNKER-125: the flat copyChildBudget truncated a 30MB `bunker cp`
	// at 27,156,480 bytes after 33s — the CLI killed its own transfer
	// mid-flight. The per-MB rate mirrors the GAP-144 deploy precedent
	// (2s per source file) at the same order of magnitude.
	singleFilePerMBBudget = 2 * time.Second
	// maxSingleFileCopyBudget caps the scaled budget, so a wedged transfer
	// still terminates instead of hanging the CLI forever (same ceiling as
	// maxDeployCopyBudget).
	maxSingleFileCopyBudget = 30 * time.Minute
)

// singleFileCopyBudget returns the deadline for one transfer child moving a
// single file of size bytes (the cp stream path, the cp scp child, and the
// pull scp child all share it — DF-BUNKER-125). A flat budget is wrong in
// both directions: too small and a real file dies part-way (the measured
// truncation), too large and a wedged transfer lingers. size <= 0 (unknown —
// the pull probe could not stat the source) keeps the historic
// copyChildBudget floor rather than guessing.
func singleFileCopyBudget(size int64) time.Duration {
	budget := copyChildBudget
	if size > 0 {
		mb := (size + 1<<20 - 1) >> 20
		budget += time.Duration(mb) * singleFilePerMBBudget
	}
	if budget > maxSingleFileCopyBudget {
		return maxSingleFileCopyBudget
	}
	return budget
}

// cpOwnershipProbeFunc is the injectable runner seam for the ownership probe:
// tests substitute it to exercise every probe outcome without a live host.
type cpOwnershipProbeFunc func(keyPath string, port uint32, userAtHost, remotePath string) (string, error)

// cpOwnershipProbeFn queries the destination's ownership on the agent host.
// Package-level so it can be stubbed in tests.
var cpOwnershipProbeFn cpOwnershipProbeFunc = probeRemoteOwnership

// probeRemoteOwnership runs ONE bounded ssh command over the SAME SSH path scp
// just used (same key, port, and user@host) and returns its trimmed stdout.
// The command prints "<owner>:<group>" for an existing destination and
// nothing for a missing one, so a non-existent path yields ("", nil) and the
// caller simply prints no hint. The context is derived from Background, NOT
// from the command's own (possibly already-expired) RPC context: a slow scp
// can burn the caller's deadline, and a dead context here would silently
// disable the hint.
func probeRemoteOwnership(keyPath string, port uint32, userAtHost, remotePath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cpProbeTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, "ssh", buildSSHProbeArgs(keyPath, port, userAtHost, remotePath)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// buildSSHProbeArgs constructs the ssh argv for the ownership probe: the same
// connection options as buildSCPArgs (same key/port/userAtHost), with a stat
// command instead of a file transfer. The remote path is single-quoted for
// the remote POSIX shell; a missing path prints nothing and still exits 0.
func buildSSHProbeArgs(keyPath string, port uint32, userAtHost, remotePath string) []string {
	return append([]string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=10",
		"-o", "IdentitiesOnly=yes",
	}, append(sshMultiplexArgs(keyPath, port, userAtHost),
		"-i", keyPath,
		"-p", fmt.Sprintf("%d", port),
		userAtHost,
		// %% escapes the literal % of stat's format string.
		fmt.Sprintf("stat -c '%%U:%%G' -- %s 2>/dev/null || true", quotePOSIX(remotePath)),
	)...)
}

// quotePOSIX single-quotes s for a remote POSIX shell.
func quotePOSIX(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Package-level so it can be stubbed in tests.
var probeRemoteSizeFn = probeRemoteSize

// probeRemoteSize runs ONE bounded ssh stat over the SAME SSH path the pull
// transfer is about to use (same key, port, and user@host) and returns the
// source file's size in bytes, so the pull's transfer budget can scale with
// the bytes it must move (DF-BUNKER-125). Best-effort by contract: any
// error — unreachable agent, timeout, unparseable output — yields 0 and the
// budget keeps the copyChildBudget floor (the transfer will fail anyway if
// the agent is unreachable).
func probeRemoteSize(keyPath string, port uint32, userAtHost, remotePath string) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), cpProbeTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, "ssh", buildSSHSizeArgs(keyPath, port, userAtHost, remotePath)...).Output()
	if err != nil {
		return 0
	}
	return parseRemoteSize(string(out))
}

// buildSSHSizeArgs constructs the ssh argv for the source-size probe: the
// same connection options as buildSSHProbeArgs, with stat's %s instead of
// its owner:group. The remote path is single-quoted for the remote POSIX
// shell; a missing path prints nothing and still exits 0.
func buildSSHSizeArgs(keyPath string, port uint32, userAtHost, remotePath string) []string {
	return append([]string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=10",
		"-o", "IdentitiesOnly=yes",
	}, append(sshMultiplexArgs(keyPath, port, userAtHost),
		"-i", keyPath,
		"-p", fmt.Sprintf("%d", port),
		userAtHost,
		// %% escapes the literal % of stat's format string.
		fmt.Sprintf("stat -c '%%s' -- %s 2>/dev/null || true", quotePOSIX(remotePath)),
	)...)
}

// parseRemoteSize reads the single integer `stat -c %s` prints. Anything
// else (an ssh banner, a stat error relayed to stdout, no output at all)
// yields 0: an unmeasurable source must not be read as a zero-byte file.
func parseRemoteSize(out string) int64 {
	fields := strings.Fields(out)
	if len(fields) != 1 {
		return 0
	}
	n, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// localFileSize stats one regular file and returns its size in bytes.
func localFileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if info.IsDir() {
		return 0, fmt.Errorf("destination is a directory")
	}
	return info.Size(), nil
}

// reportPullFailureState mirrors reportSCPFailureState for pulls
// (DF-BUNKER-125): a budget-killed or failed pull must say how much landed
// instead of a bare "scp: exit status 1" — the row measured a 60MB pull that
// landed COMPLETE while reporting rc=1 with no detail, so the operator could
// not tell a killed tail from a success. expected is the probed source size
// (0 when the probe could not answer). It never fails the caller: the scp
// error is what gets returned, this only adds context.
func reportPullFailureState(w io.Writer, localDest string, expected, landed int64, landedErr error) {
	var detail string
	switch {
	case landedErr != nil:
		if expected > 0 {
			detail = fmt.Sprintf("destination %s may be incomplete — expected %d bytes but the landed size could not be measured (%v)", localDest, expected, landedErr)
		} else {
			detail = fmt.Sprintf("destination %s may be incomplete — the landed size could not be measured (%v)", localDest, landedErr)
		}
	case expected > 0:
		detail = fmt.Sprintf("%d of %d bytes landed, destination may be incomplete: %s", landed, expected, localDest)
	default:
		detail = fmt.Sprintf("%d bytes landed, destination may be incomplete (source size unavailable): %s", landed, localDest)
	}
	_, _ = fmt.Fprintf(w, "scp failed: %s — remove it or re-run the pull before using it\n", detail)
}

// cpDestinationHint runs the bounded ownership probe and turns its output
// into an actionable hint, or "" when there is nothing useful to say. It is
// failure-tolerant by construction: any probe error (unreachable host,
// timeout, ssh missing) or empty/unparseable output yields "" and the caller
// still reports the original scp error.
func cpDestinationHint(keyPath string, port uint32, userAtHost, remotePath, agentUser string) string {
	out, err := cpOwnershipProbeFn(keyPath, port, userAtHost, remotePath)
	if err != nil {
		return ""
	}
	return cpOwnershipHint(out, agentUser)
}

// cpOwnershipHint formats the hint appended to an scp failure when the
// destination already exists on the agent host and is NOT owned by the agent
// user. probeOut is the probe's trimmed output, "<owner>:<group>" (stat -c
// '%U:%G'). Empty, colon-less, or malformed output — and an owner equal to
// the agent user — return "" (no hint).
func cpOwnershipHint(probeOut, agentUser string) string {
	owner, group, ok := strings.Cut(strings.TrimSpace(probeOut), ":")
	if !ok || owner == "" || group == "" || strings.ContainsAny(owner+group, " 	\n") {
		return ""
	}
	if owner == agentUser {
		return ""
	}
	return fmt.Sprintf("destination already exists on the agent host and is owned by %s:%s, not the agent user %q — remove it, pick another path, or write somewhere owned by %s (e.g. /home/%s/); scp cannot overwrite a file it does not own",
		owner, group, agentUser, agentUser, agentUser)
}

// defaultSSHKeyPath returns the default path to the agent's SSH key saved during spawn.
func defaultSSHKeyPath(agentID string) (string, error) {
	cfgDir, err := configFilePath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(cfgDir), "keys", agentID), nil
}

// ── pull-shaped invocations of the push-only copy commands (DF-BUNKER-97) ────
//
// `bunker cp` and `bunker deploy` copy local → agent. The dogfood run of
// 2026-10-16 typed the reverse direction (`bunker cp <agent-id>:<path>
// <local-path>`) and got "destination must be <agent-id>:/path, got ..." —
// true, but it named neither the reason (pull is not implemented here) nor any
// way to get the file, so the workaround (raw scp with the agent's key) had to
// be rediscovered. The helpers below recognize that invocation and answer it.

// agentSourceRE matches the `<agent-id>:<path>` form of a bunker argument: a
// non-empty id of ordinary id characters, one colon, and a non-empty path. A
// bare `<id>:`, a `:<path>`, or a colon-less name is not an agent reference.
var agentSourceRE = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*):(.+)$`)

// parseAgentSource splits arg into its agent id and remote path when it has the
// `<agent-id>:<path>` shape. ok is false for everything else.
func parseAgentSource(arg string) (agentID, remotePath string, ok bool) {
	m := agentSourceRE.FindStringSubmatch(arg)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// isPullShapedSource reports whether src asks a push-only command to copy FROM
// an agent: it has the `<agent-id>:<path>` shape and is not a local file.
//
// The local-file half is a classification, not a formality: a source that
// exists on this machine is an ordinary local push whatever characters its name
// contains — a file literally called `agent:path`, or a Windows `C:\...` path —
// so it must keep falling through to the destination-format error instead of
// being told that pulling is unsupported.
func isPullShapedSource(src string) bool {
	if _, _, ok := parseAgentSource(src); !ok {
		return false
	}
	if _, err := os.Stat(src); err == nil {
		return false
	}
	return true
}

// pullUnsupportedError is the remediation for a pull-shaped invocation of a
// push-only command (DF-BUNKER-97). It names all three ways out, most specific
// first: the reverse command with the arguments the user already typed, scp
// over the key spawn saved at ~/.config/bunker/keys/<agent-id>, and the sshfs
// mount. The `<host>` left in the scp line is deliberate — resolving it needs a
// bound server, and a binding failure must not replace this explanation with
// "no target bound".
func pullUnsupportedError(command, src, dest string, recursive bool) error {
	agentID, remotePath, _ := parseAgentSource(src)
	pullArgs := agentID + " " + remotePath + " " + dest
	if recursive {
		pullArgs = "--recursive " + pullArgs
	}
	return fmt.Errorf(
		"pull from an agent is not supported by %s (%s copies local → agent only): %q is an agent-side source and %q is a local destination — use 'bunker pull %s', or scp with the key saved at spawn (scp -i ~/.config/bunker/keys/%s bunker-%s@<host>:%s %s), or the sshfs mount ('bunker mount %s')",
		command, command, src, dest, pullArgs, agentID, agentID, remotePath, dest, agentID)
}

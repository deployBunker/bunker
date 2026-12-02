package cli

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// NewDeployCommand returns the `bunker deploy` cobra command.
func NewDeployCommand() *cobra.Command {
	var (
		serverName string
		sshPort    uint32
		sshKey     string
		sshHost    string
	)

	cmd := &cobra.Command{
		Use:   "deploy <local-dir> <agent-id>:/path",
		Short: "Deploy a directory to an agent's environment via a tar pipe over SSH",
		Long: `Copy an entire local directory recursively into an agent's container as a
single tar stream piped over the agent's SSH link.

The agent connection details (SSH user, host) are resolved from the bunkerd
API. The SSH host defaults to the hostname of the server config URL (the
address the client used to reach bunkerd) and can be overridden with
--ssh-host. The SSH key is read from ~/.bunker/keys/<agent-id> (saved at
spawn time) unless overridden with --ssh-key.

Unlike 'bunker cp', this command transfers the entire directory tree in ONE
streaming archive: the local tree is tarred on the fly and extracted
remotely (mkdir -p <dest> && tar -C <dest> -xpf -) over the same SSH
connection. Recursive scp spends roughly one round trip per file, which
dominated deploy time on a high-latency link (PERF-026: a 37-file tree took
scp ~14s over a ~77ms link; a tar pipe over the same link took ~1.3s). After
the copy, file ownership is set to the agent user.

If the transfer fails part-way, the destination holds only a PREFIX of the
tree. The CLI prints how many source files actually landed ("tar pipe failed:
X of Y files landed, destination may be incomplete") so a partial deploy is
never mistaken for a complete one.

Like 'bunker cp', this command is push-only (local → agent): pulling a file or
directory FROM an agent is NOT supported here. Use 'bunker pull --recursive
<agent-id> <remote-path> [local-dir]' (requires a build from HEAD: it shipped
after v0.2.0), or scp with the key saved at spawn
(~/.config/bunker/keys/<agent-id>); the sshfs mount ('bunker mount <agent-id>')
is the other read path. A pull-shaped invocation — '<agent-id>:<path>' as the
FIRST argument and a local path as the second — is refused and names those
remedies.

Examples:
  bunker deploy ./myapp abc12345:/home/bunker-abc12345/myapp
  bunker deploy ./configs def67890:/etc/app --ssh-port 2222
  bunker deploy . abc12345:/workspace --ssh-host 203.0.113.10`,

		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			localPath := args[0]
			dest := args[1]

			// Parse destination: <agent-id>:/path
			colonIdx := strings.Index(dest, ":")
			if colonIdx == -1 {
				// DF-BUNKER-97: mirror of `bunker cp` — a pull-shaped
				// invocation (agent source, local destination) gets the
				// remediation that names `bunker pull --recursive`, scp
				// with the agent's key, and the sshfs mount, instead of
				// a bare format error.
				if isPullShapedSource(localPath) {
					return pullUnsupportedError("bunker deploy", localPath, dest, true)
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

			// Validate local directory exists
			localInfo, err := os.Stat(localPath)
			if err != nil {
				return fmt.Errorf("local path %q: %w", localPath, err)
			}
			if !localInfo.IsDir() {
				return fmt.Errorf("%q is not a directory — use 'bunker cp' to copy a single file", localPath)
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

			// The tar pipe and the chown that follows it are long-lived
			// LOCAL children: they must not outlive this CLI (GAP-084).
			// Same shared contract as `bunker cp` (proc.go).
			childCtx, stopChildren := newChildSignalContext()
			defer stopChildren()

			// Execute the transfer as a tar stream piped over the same SSH
			// link (PERF-026): the local tree is archived in-process and
			// extracted remotely in ONE streaming connection, replacing
			// recursive per-file scp whose per-file round trips dominated
			// the deploy on a high-latency link (measured on the row:
			// ~13.7-15.1s for 37 files / 84KB over ~76.9ms RTT vs 1.29s
			// for a tar pipe over the same link). The copy's deadline
			// still scales with the tree: a flat 30s cap killed a
			// 290-file transfer after 41 files on a real link (GAP-144).
			sshUser := strings.SplitN(userAtHost, "@", 2)[0]
			sourceFiles, _ := countLocalSourceFiles(localPath)
			pipeCtx, cancelPipe := context.WithTimeout(childCtx, deployCopyBudget(sourceFiles))
			pipeErr := deployTarPipe(pipeCtx, cmd.OutOrStdout(), cmd.ErrOrStderr(), keyPath, port, userAtHost, localPath, remotePath)
			cancelPipe()
			if pipeErr != nil {
				if childCtx.Err() != nil {
					// Signalled: the group teardown already reaped the
					// transfer; report the interruption, not "context
					// canceled", and skip the probes.
					return fmt.Errorf("tar pipe: interrupted by a shutdown signal — the deploy was stopped")
				}
				// GAP-144: a transfer that dies part-way leaves a
				// PREFIX of the source tree at the destination
				// (measured live: 49 of 290 files). Count what actually
				// landed so the partial state is loud, not an rc-1 a
				// caller can ignore.
				reportDeployFailureState(cmd.ErrOrStderr(), keyPath, port, userAtHost, remotePath, localPath)
				// The streamed ssh stderr above already went to the user
				// and names no next step, so run ONE bounded probe over
				// the same SSH path to explain an existing host-owned
				// destination (the recursive-copy mirror of
				// DF-BUNKER-17). stat works on a directory, so the
				// destination itself is what gets probed. Best-effort: a
				// probe error/timeout only means "no hint". The raw
				// transfer error text is kept either way.
				if hint := cpDestinationHint(keyPath, port, userAtHost, remotePath, sshUser); hint != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "Hint: %s\n", hint)
				}
				return pipeErr
			}

			// Fix ownership: chown the directory recursively to the agent user
			chownCtx, cancelChown := context.WithTimeout(childCtx, copyChildBudget)
			chownCmd := newLongLivedCommand(chownCtx, "ssh",
				"-o", "StrictHostKeyChecking=no",
				"-o", "UserKnownHostsFile=/dev/null",
				"-o", "LogLevel=ERROR",
				"-o", "ConnectTimeout=10",
				"-o", "IdentitiesOnly=yes",
			)
			chownCmd.Args = append(chownCmd.Args, sshMultiplexArgs(keyPath, port, userAtHost)...)
			chownCmd.Args = append(chownCmd.Args,
				"-i", keyPath,
				"-p", fmt.Sprintf("%d", port),
				userAtHost,
				fmt.Sprintf("chown -R %s:%s %s", sshUser, sshUser, remotePath),
			)
			chownCmd.Stdout = cmd.OutOrStdout()
			chownCmd.Stderr = cmd.ErrOrStderr()

			chownErr := runDetachedChildCommand(chownCmd)
			cancelChown()
			if chownErr != nil {
				if childCtx.Err() != nil {
					return fmt.Errorf("chown after deploy: interrupted by a shutdown signal")
				}
				return fmt.Errorf("chown after deploy: %w", chownErr)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "Deployed %s to %s:%s\n", localPath, agentID, remotePath)
			return nil
		},
	}

	cmd.Flags().StringVar(&serverName, "server", "", "Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default)")
	cmd.Flags().Uint32Var(&sshPort, "ssh-port", 0, "SSH port (default: 22)")
	cmd.Flags().StringVar(&sshKey, "ssh-key", "", "SSH private key path (default: ~/.bunker/keys/<agent-id>)")
	cmd.Flags().StringVar(&sshHost, "ssh-host", "", "SSH host override (default: hostname from server config URL)")

	return cmd
}

// ── PERF-026: the deploy tar pipe ───────────────────────────────────────────
//
// `bunker deploy` used to ship the tree with recursive scp, which spends
// roughly one round trip per file and measured ~13.7-15.1s for a 37-file /
// 84KB tree over a ~76.9ms link (PERF-026) while a tar pipe over the SAME
// SSH link took 1.29s. The transfer is now one streaming archive: written
// in-process (no local tar binary), fed to ssh as its stdin over the same
// connection options, and extracted remotely with `mkdir -p <dest> &&
// tar -C <dest> -xpf -`. Everything the scp path guaranteed is kept: the
// GAP-144 identity pair and connection options, the tree-scaled deadline,
// the post-transfer chown, and the loud partial-tree failure report.

// buildTarPipeSSHArgs constructs the ssh argv that RECEIVES the deploy's tar
// stream: the same connection options as buildSCPArgs (same key/port/
// userAtHost, same IdentitiesOnly guard — GAP-144), with a remote
// mkdir-and-extract instead of a transfer. The destination is created with
// mkdir -p (scp created it implicitly) and the archive is extracted INTO it,
// so the destination ends up holding the source tree's contents at exactly
// the path the caller named. The remote path is single-quoted for the remote
// POSIX shell. -xpf preserves the file modes carried in the archive, as
// recursive scp did.
func buildTarPipeSSHArgs(keyPath string, port uint32, userAtHost, remotePath string) []string {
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
		fmt.Sprintf("mkdir -p %s && tar -C %s -xpf -", quotePOSIX(remotePath), quotePOSIX(remotePath)),
	)...)
}

// deployTarPipe streams localPath as a tar archive over the agent's SSH link,
// extracting it at remotePath. The ssh child runs under the caller's context
// with the long-lived-child contract (GAP-084) and receives the archive on
// stdin from an in-process writer, so the only local child is ssh itself and
// a shutdown signal breaks the pipe, ending the writer with it.
//
// Failures are attributed: an error while BUILDING the local archive is the
// root cause (the remote only ever sees a truncated stream) and is reported
// as such; a broken pipe with a dead ssh is the ssh half's failure.
func deployTarPipe(ctx context.Context, stdout, stderr io.Writer, keyPath string, port uint32, userAtHost, localPath, remotePath string) error {
	sshCmd := newLongLivedCommand(ctx, "ssh", buildTarPipeSSHArgs(keyPath, port, userAtHost, remotePath)...)
	sshCmd.Stdout = stdout
	sshCmd.Stderr = stderr

	// StdinPipe (not Stdin-as-reader): the writer goes straight to the OS
	// pipe, so if ssh dies mid-stream the very next write fails with EPIPE
	// and the writer ends immediately instead of blocking on a reader that
	// will never come back.
	stdin, err := sshCmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("tar pipe: %w", err)
	}

	var tarErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, tarErr = writeDeployTarStream(stdin, localPath)
		// EOF for the remote tar on success; the close error (if any) is
		// already captured in tarErr.
		_ = stdin.Close()
	}()

	sshErr := runDetachedChildCommand(sshCmd)
	if sshErr != nil {
		// The ssh end is gone (it failed, died, or never started):
		// closing stdin unblocks the archive writer instead of leaving
		// it blocked on a pipe nobody reads. Harmless if the writer
		// already finished.
		_ = stdin.Close()
	}
	<-done

	if tarErr != nil {
		if sshErr != nil && isPipeWriteError(tarErr) {
			// The writer only saw the pipe break — the ssh half is the
			// root cause (auth refusal, remote tar failure, timeout).
			return fmt.Errorf("tar pipe over ssh: %w", sshErr)
		}
		return fmt.Errorf("local tar archive: %w", tarErr)
	}
	if sshErr != nil {
		return fmt.Errorf("tar pipe over ssh: %w", sshErr)
	}
	return nil
}

// writeDeployTarStream writes the tree at root as a tar archive to w and
// returns how many regular files it archived. The archive holds the tree's
// CONTENTS (paths relative to root), which is what lands at the destination.
// Directories, regular files and symlinks are archived; symlinks are NOT
// followed — the same convention countLocalSourceFiles documents, so the
// partial-tree denominator stays what the transfer actually moves. Other
// entry kinds (sockets, devices) are skipped, as scp leaves them. Any
// unreadable entry aborts the archive loudly: a truncated stream is exactly
// the partial-tree case the deploy failure report exists to make loud
// (GAP-144).
func writeDeployTarStream(w io.Writer, root string) (int, error) {
	tw := tar.NewWriter(w)
	files := 0

	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		info, err := d.Info() // lstat semantics: WalkDir never follows symlinks
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if rel == "." {
			return nil // the archive holds the tree's contents, not its root name
		}
		name := filepath.ToSlash(rel)

		switch {
		case d.IsDir():
			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			hdr.Name = name + "/"
			if err := tw.WriteHeader(hdr); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		case info.Mode().IsRegular():
			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			hdr.Name = name
			if err := tw.WriteHeader(hdr); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			f, err := os.Open(path)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			_, copyErr := io.Copy(tw, f)
			closeErr := f.Close()
			if copyErr != nil {
				return fmt.Errorf("%s: %w", path, copyErr)
			}
			if closeErr != nil {
				return fmt.Errorf("%s: %w", path, closeErr)
			}
			files++
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			hdr, err := tar.FileInfoHeader(info, link)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			hdr.Name = name
			if err := tw.WriteHeader(hdr); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		default:
			// sockets, devices, …: skipped, as the scp path left them.
		}
		return nil
	})
	if walkErr != nil {
		return files, walkErr
	}
	if err := tw.Close(); err != nil {
		return files, err
	}
	return files, nil
}

// isPipeWriteError reports whether err is the artifact of writing into a
// pipe whose reader is gone (ssh died, was killed, or never started), as
// opposed to a real local failure to build the archive. It is what lets
// deployTarPipe attribute a dual failure to the ssh half.
func isPipeWriteError(err error) bool {
	return errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, os.ErrClosed)
}

// reportDeployFailureState is the deploy-side mirror of reportSCPFailureState
// (cp.go), kept local with tar-pipe-accurate wording so the `bunker cp` path
// is untouched (PERF-026). Like the original it never fails the caller: the
// transfer error is what gets returned, and this only adds the context that
// turns "exit status 1" into "49 of 290 files landed".
//
// The landed figure comes from the same transport-agnostic probe the scp
// path used (ssh `find | wc -l` over the same link), and is bounded by the
// source count: a destination that already held files can report more
// entries than the source has, and the probe cannot tell which of them are
// new — the degraded, honest number is the source total, with the warning
// still printed.
func reportDeployFailureState(w io.Writer, keyPath string, port uint32, userAtHost, remotePath, localSource string) {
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
	_, _ = fmt.Fprintf(w, "tar pipe failed: %s — remove it or re-run the deploy before using it\n", detail)
}

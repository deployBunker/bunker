package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/deployBunker/bunker/internal/mountdriver"
	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// sshfsMaxAttempts is the total number of sshfs attempts (first try plus
// retries) before the mount command gives up. It bounds the sshfs driver's
// retry loop (MOUNT-006: the sshfs-shaped durability layer is the sshfs
// driver's declared behaviour, not a default other drivers inherit).
const sshfsMaxAttempts = 3

// sshfsAttemptTimeout bounds each individual sshfs attempt: every attempt gets
// its own fresh deadline so a signal-aware parent context cannot turn a bounded
// retry loop into a sequence of unbounded attempts. Package-level var (not a
// const) so tests can shrink it — the hang-bounding contract is only testable
// if a test can reach the deadline without waiting 30 real seconds per attempt.
var sshfsAttemptTimeout = 30 * time.Second

// sshfsRetryDelay is the wait between sshfs attempts. Package-level so
// tests can zero it out (no real sleeps).
var sshfsRetryDelay = 2 * time.Second

// sshfsPatchedVersion is the sshfs release that fixes CVE-2026-47187
// (symlink escape — a rogue SFTP server gains local file read/write on the
// client) and CVE-2026-48711 (argument injection — local command execution).
// Everything below it is in the affected range. See docs/mount-drivers.md §1
// and docs/sshfs-3.7.6-deployment.md for the deployment record.
const sshfsPatchedVersion = "3.7.6"

// sshfsProbeTimeout bounds the one-time `sshfs --version` probe. The probe is
// cheap when the binary is healthy; the bound exists so a wedged wrapper
// script cannot stall every mount for minutes. Package-level var so tests can
// shrink it and actually reach the deadline.
var sshfsProbeTimeout = 5 * time.Second

// sshfsVersionProbe runs `<sshfsPath> --version` and returns its combined
// output. Package-level seam (mirrors sshfsRun) so tests can inject a fake
// probe and stay hermetic — no real sshfs, no network.
//
// Even though a version print is short-lived, the child goes through the
// shared long-lived-child contract (own process group + group-wide teardown +
// WaitDelay): an sshfs wrapper script can start descendants of its own, and a
// bare exec.CommandContext would kill only the leader on timeout and orphan
// the rest — the GAP-084 subprocess fixtures do exactly that, and the probe
// must not be the leak the contract exists to prevent.
var sshfsVersionProbe = func(ctx context.Context, path string) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, sshfsProbeTimeout)
	defer cancel()
	cmd := newLongLivedCommand(probeCtx, path, "--version")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := runDetachedChildCommand(cmd)
	return out.String(), err
}

// sshfsVersionRE matches the version number in sshfs --version output.
// Upstream prints "SSHFS version 3.7.6"; some distro builds and wrappers
// lowercase it or print a bare "X.Y.Z", so the pattern accepts either shape
// and captures X.Y or X.Y.Z.
var sshfsVersionRE = regexp.MustCompile(`(?i)SSHFS version (\d+\.\d+(?:\.\d+)?)|(\d+\.\d+\.\d+)`)

// parseSSHFSVersion extracts the sshfs version from --version output.
// Returns the X.Y[.Z] string and whether a version was found at all.
func parseSSHFSVersion(out string) (string, bool) {
	m := sshfsVersionRE.FindStringSubmatch(out)
	if m == nil {
		return "", false
	}
	if m[1] != "" {
		return m[1], true
	}
	return m[2], true
}

// sshfsVersionLess reports whether version a < b using a numeric component
// comparison ("3.7" < "3.7.5" < "3.8"), not a string comparison (where
// "3.10" < "3.7"). Unparsable components compare as 0.
func sshfsVersionLess(a, b string) bool {
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var ai, bi int
		if i < len(as) {
			ai, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bi, _ = strconv.Atoi(bs[i])
		}
		if ai != bi {
			return ai < bi
		}
	}
	return false
}

// sshfsAffected reports whether a PARSED sshfs version is in the affected
// range (< sshfsPatchedVersion). An unparsable probe result is never called
// "affected" here: callers handle unknown versions as their own case.
func sshfsAffected(parsed string) bool {
	if parsed == "" {
		return false
	}
	return sshfsVersionLess(parsed, sshfsPatchedVersion)
}

// errSSHFSVersionUnverified names the unparseable-output case so the refusal
// and the warning say the same thing.
var errSSHFSVersionUnverified = errors.New("sshfs version could not be verified (probe output unparsable)")

// guardSSHFSVersion is the refuse-fast version guard (MOUNT-009). It probes
// the sshfs binary ONCE per command invocation — before any mount attempt —
// and:
//
//   - patched or newer: silent proceed;
//   - affected (< sshfsPatchedVersion): WARNING naming the CVEs and the range,
//     then proceed (default); with requirePatched, a named error BEFORE any
//     sshfs exec or mountpoint creation;
//   - probe failure or unparseable output: WARNING (never blocks) by default;
//     with requirePatched, a refusal — an operator who demands a patched
//     sshfs must not be silently satisfied by an unverifiable one.
//
// It sits on the shared code path before the retry loop, so every sshfs
// attempt the command could make is covered while the probe itself runs once.
func guardSSHFSVersion(ctx context.Context, sshfsPath string, requirePatched bool) error {
	out, probeErr := sshfsVersionProbe(ctx, sshfsPath)
	parsed, ok := "", false
	if probeErr == nil {
		parsed, ok = parseSSHFSVersion(out)
	}
	if probeErr == nil && ok && !sshfsAffected(parsed) {
		return nil
	}

	switch {
	case probeErr != nil:
		if requirePatched {
			return fmt.Errorf("--sshfs-require-patched: sshfs version probe failed (%v) — refusing to mount: an unprobeable sshfs may be in the affected range (< %s) for CVE-2026-47187 / CVE-2026-48711 — install sshfs >= %s (see docs/mount-drivers.md §1)", probeErr, sshfsPatchedVersion, sshfsPatchedVersion)
		}
		fmt.Fprintf(os.Stderr, "bunker: WARNING: sshfs version probe failed (%v) — cannot confirm sshfs >= %s (CVE-2026-47187 / CVE-2026-48711); continuing (pass --sshfs-require-patched to refuse instead)\n", probeErr, sshfsPatchedVersion)
		return nil
	case !ok:
		if requirePatched {
			return fmt.Errorf("--sshfs-require-patched: %w — refusing to mount: an unverifiable sshfs may be in the affected range (< %s) for CVE-2026-47187 / CVE-2026-48711 — install sshfs >= %s (see docs/mount-drivers.md §1)", errSSHFSVersionUnverified, sshfsPatchedVersion, sshfsPatchedVersion)
		}
		fmt.Fprintf(os.Stderr, "bunker: WARNING: %v — cannot confirm sshfs >= %s (CVE-2026-47187 / CVE-2026-48711); continuing (pass --sshfs-require-patched to refuse instead)\n", errSSHFSVersionUnverified, sshfsPatchedVersion)
		return nil
	default:
		if requirePatched {
			return fmt.Errorf("--sshfs-require-patched: refusing to mount: sshfs %s is in the affected range (< %s) for CVE-2026-47187 (symlink escape) / CVE-2026-48711 (argument injection) — upgrade to sshfs >= %s (see docs/mount-drivers.md §1)", parsed, sshfsPatchedVersion, sshfsPatchedVersion)
		}
		fmt.Fprintf(os.Stderr, "bunker: WARNING: sshfs %s is in the affected range (< %s) for CVE-2026-47187 (symlink escape — a rogue SFTP server gains local file read/write) / CVE-2026-48711 (argument injection) — continuing, but only mount agents you would let write to your local filesystem (pass --sshfs-require-patched to refuse instead)\n", parsed, sshfsPatchedVersion)
		return nil
	}
}

// sshfsRun runs the sshfs binary with args, streaming its combined output
// to the terminal (os.Stdout/os.Stderr) exactly as before while also
// forwarding it to the caller-provided capture writers. Package-level
// seam so tests can stub the execution.
//
// The child is run through the shared long-lived-child contract
// (runDetachedChildCommand, proc.go): it gets its own process group, so the
// context cancellation that ends an attempt (its own timeout, or a signal)
// reaps the whole attempt — sshfs and the ssh/sftp helpers it spawns — instead
// of leaving them behind as orphans (GAP-084).
var sshfsRun = func(ctx context.Context, path string, args []string, stdout, stderr io.Writer) error {
	cmd := newLongLivedCommand(ctx, path, args...)
	cmd.Stdout = io.MultiWriter(stdout, os.Stdout)
	cmd.Stderr = io.MultiWriter(stderr, os.Stderr)
	return runDetachedChildCommand(cmd)
}

// sshfsMaxOutputTail bounds the captured-output tail embedded in error text.
const sshfsMaxOutputTail = 500

// sshfsPermanentFragments/sshfsTransientFragments and classifySSHFSFailure
// moved to internal/mountdriver (MOUNT-006): the fragments and their
// precedence are now the sshfs DRIVER's declared failure classifier, so a
// future driver cannot silently inherit (or silently skip) them.
// classifySSHFSFailure delegates to the sshfs driver's classifier and keeps
// the pre-seam signature for the existing callers/tests.

// classifySSHFSFailure inspects the captured sshfs output and the process
// error and returns a class ("permanent", "transient", or "unknown") plus a
// short human-readable reason, exactly as before the seam. It resolves the
// driver through the registry so the classifier under test is the one the
// registry actually serves for sshfs.
func classifySSHFSFailure(output string, err error) (string, string) {
	d, derr := mountdriver.Resolve(mountdriver.DefaultDriver)
	if derr != nil || d.Classify == nil {
		// Unreachable while the sshfs driver is registered (the registry
		// invariant test pins both halves); classify as unknown rather
		// than panicking a diagnostic path.
		return "unknown", ""
	}
	class, reason := d.Classify(output, err)
	return string(class), reason
}

// trimSSHFSOutput trims captured sshfs output to a sane tail for embedding
// in error text.
func trimSSHFSOutput(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(none)"
	}
	if len(s) > sshfsMaxOutputTail {
		s = "...(truncated) " + s[len(s)-sshfsMaxOutputTail:]
	}
	return s
}

// NewMountCommand returns the `bunker mount` cobra command.
func NewMountCommand() *cobra.Command {
	var (
		serverName          string
		mountPoint          string
		sshKey              string
		remotePath          string
		expectWorkspace     string
		sshfsRequirePatched bool
		fuseDriver          string
	)

	cmd := &cobra.Command{
		Use:   "mount <agent-id> [mountpoint]",
		Short: "Mount an agent's home directory via SSHFS",
		Long: `Mount an agent's home directory to a local path using SSHFS.

If mountpoint is omitted, a default under /mnt/bunker/<agent-id> is used.
The stored SSHFS command from the server is rewritten for this client: the
daemon-local key path is replaced with the client-local key saved at spawn
time (~/.bunker/keys/<agent-id>, or --ssh-key) and the daemon hostname is
resolved to the server address this client actually connects to.

Examples:
  bunker mount abc12345
  bunker mount abc12345 /tmp/bunker-mnt
  bunker mount abc12345 --ssh-key ~/.ssh/custom_key
  bunker mount abc12345 --sshfs-require-patched
  bunker mount abc12345 --driver=fuse            # plain FUSE transport, never probes
  bunker mount abc12345 --driver=fuse-iouring    # require the io_uring transport

sshfs older than 3.7.6 is vulnerable to CVE-2026-47187 / CVE-2026-48711; by
default the version is probed once and an affected or unverifiable sshfs only
produces a warning. Pass --sshfs-require-patched to refuse instead of warning.

--driver selects the FUSE transport (how the kernel talks to the filesystem),
not the mount driver (sshfs vs rclone, which the agent's MountSpec carries).
auto is the default and only uses the io_uring transport when this host can
actually provide it (libfuse3 built with it, kernel >= 6.14, and the fuse
module parameter enable_uring enabled); otherwise it mounts exactly as it did
before the flag existed.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			// MOUNT-008: the transport flag is validated before anything else
			// — before the config load, the server call, the preflight and any
			// exec — so a typo is a cheap named refusal rather than a mount
			// that goes half-way and then fails.
			if !isValidFuseDriver(fuseDriver) {
				return errInvalidFuseDriver(fuseDriver)
			}

			agentID := args[0]
			if len(args) > 1 {
				mountPoint = args[1]
			}

			// 1. Load CLI config
			cfg, err := LoadCLIConfig()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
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

			// The mountpoint is resolved AFTER the server binding on purpose:
			// the path is namespaced by server (GAP-113) so that two bunkers
			// each having an agent named `dev` do not collide on one
			// mountpoint. Resolving it first — as this command used to — is
			// how that collision became possible.
			if mountPoint == "" {
				resolvedMount, err := defaultMountPointForServer(serverName, agentID)
				if err != nil {
					return err
				}
				mountPoint = resolvedMount
			}

			// 2. Retrieve the SSHFS mount command from the server for the agent.
			client := newBunkerdClient(entry)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			req := connect.NewRequest(&v1.GetAgentRequest{AgentId: agentID})
			token := resolveToken(entry)
			if token != "" {
				req.Header().Set("Authorization", "Bearer "+token)
			}
			info, err := client.GetAgent(ctx, req)
			if err != nil {
				return fmt.Errorf("get agent %s: %w", agentID, err)
			}
			// MOUNT-006: dispatch per driver. The server stamps an explicit
			// driver identity (MountSpec) next to the legacy opaque command
			// string; a pre-seam server (or a legacy record) reports no
			// MountSpec, which means the sshfs default — the exact old
			// behaviour. An UNKNOWN driver name is a loud named refusal,
			// never a silent sshfs fallback.
			mountSpec := info.Msg.GetAgent().GetMountSpec()
			mountCmd := info.Msg.GetAgent().GetSshfsMount()
			if mountSpec != nil && mountSpec.GetCommand() != "" {
				mountCmd = mountSpec.GetCommand()
			}
			mountDriverName := mountdriver.DefaultDriver
			if mountSpec != nil && mountSpec.GetDriver() != "" {
				mountDriverName = mountSpec.GetDriver()
			}
			mountDriver, driverErr := mountdriver.Resolve(mountDriverName)
			if driverErr != nil {
				return fmt.Errorf("mount refused: %w — this client does not support that driver; upgrade `bunker` or re-spawn the agent with --mount-driver %s", driverErr, mountdriver.DefaultDriver)
			}
			if mountCmd == "" {
				return fmt.Errorf("agent %s has no %s mount command; ensure it was spawned with mount support", agentID, mountDriver.Name)
			}

			// MOUNT-007: an agent whose MountSpec names the rclone driver mounts
			// through the rclone arm and never reaches the sshfs-shaped steps
			// below (user@host parsing, sshfs version guard, -o option surgery,
			// the sshfs classifier retry loop — none of which parse or apply to
			// an `rclone mount :sftp:...` command). The steps already shared —
			// server binding, server-namespaced mountpoint resolution, the
			// MountSpec dispatch with the loud unknown-driver refusal — ran
			// above. rclone's stored command carries --daemon, so the CLI does
			// not block on the VFS loop.
			if mountDriver.Name == mountdriver.DriverRclone {
				// MOUNT-008: the io_uring transport selection belongs to the
				// sshfs arm, which is where the option is understood and where
				// this CLI owns the argv. Asking for it against the rclone
				// driver is a named refusal rather than an option silently
				// dropped (rclone builds its own mount call). `auto` and
				// `fuse` are unaffected — an rclone mount still never probes
				// this host, exactly as before.
				if fuseDriver == FuseTransportFuseIOUring {
					return fmt.Errorf("--driver=%s is not supported with the %s mount driver (this CLI does not build that driver's argv): re-run with --driver=%s, or spawn the agent with --mount-driver %s",
						FuseTransportFuseIOUring, mountDriver.Name, FuseTransportFuse, mountdriver.DefaultDriver)
				}
				return runRcloneMountCommand(cmd.Context(), mountCmd, entry, agentID, mountPoint, sshKey)
			}

			// 3. Resolve the client-side connection details. The stored
			// command is generated on the daemon host: it embeds the
			// daemon-local key path (/etc/bunkerd/ssh/<agent-id>) and the
			// daemon's own hostname, neither of which is usable from a
			// remote client. `bunker ssh` and `bunker cp` already solve
			// this — mount reuses the same helpers: the host is resolved
			// from the server entry URL (the address this client actually
			// used to reach bunkerd) and the key is the client-local copy
			// saved at spawn time (~/.bunker/keys/<agent-id>).
			userAtHost, err := resolveUserAtHost(entry, mountCmd, "")
			if err != nil {
				return fmt.Errorf("resolve agent host: %w", err)
			}
			_, resolvedHost, _ := strings.Cut(userAtHost, "@")
			serverHost := sshHostFromMount(mountCmd)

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

			// Default the remote path BEFORE the preflight (DF-BUNKER-39).
			// --path is the WORKSPACE axis: mounting a repo inside the home
			// rather than the whole home. When the operator did not ask for a
			// specific subdirectory, fall back to the source path the daemon
			// embedded in the stored sshfs command (the argument before the
			// mountpoint — the agent's home as the daemon recorded it), then
			// to "." (the agent's home).
			//
			// ORDERING CONTRACT: this resolution must precede remotePathCheck.
			// The preflight refuses an empty path ("mount preflight: no remote
			// path to check"), and --path defaults to "", so running the
			// preflight first made the DOCUMENTED default form
			// `bunker mount <agent-id>` fail on every invocation — it could
			// never reach the mount attempt. Resolving first means the
			// preflight verifies the same path the mount will actually use.
			// TestMountDefaultPath_PreflightReceivesResolvedPath pins this
			// ordering.
			if remotePath == "" {
				if fromCmd := lastRemoteSourcePath(mountCmd); fromCmd != "" {
					remotePath = fromCmd
				} else {
					remotePath = "."
				}
			}

			// 3b. Preflight the remote path BEFORE mounting (GAP-103). Without
			// this, mounting an agent whose home is empty (a re-created agent)
			// or a --path that does not exist SUCCEEDS and presents an empty
			// tree that looks correct -- so an editor writes into nothing. The
			// check is bounded and names which of the two causes it hit.
			//
			// BUNKER_SKIP_MOUNT_PREFLIGHT exists for subprocess-based tests that
			// cannot inject the remotePathCheck seam (the preflight shells out to
			// a real host). It is deliberately explicit and loud rather than a
			// silent fallback: an operator who sets it is choosing to mount
			// without the empty-tree guarantee.
			if os.Getenv("BUNKER_SKIP_MOUNT_PREFLIGHT") != "" {
				fmt.Fprintln(os.Stderr, "bunker: WARNING: mount preflight skipped (BUNKER_SKIP_MOUNT_PREFLIGHT set) — an empty or missing remote path will mount as an empty tree")
			} else {
				// remotePath is guaranteed non-empty here: the resolution
				// above defaults it before this call (DF-BUNKER-39).
				ident, err := remotePathCheck(userAtHost, keyPath, remotePath)
				if err != nil {
					return err
				}
				// Workspace identity: refuse when the tree is not the one the
				// operator said they expected, so aiming at the wrong project
				// is detectable instead of silent. An empty expectation never
				// refuses — the check exists for a STATED expectation.
				if !ident.MatchesExpected(expectWorkspace) {
					return fmt.Errorf(
						"mount refused: workspace identity does not match --expect-workspace %q\n  resolved: %s\n"+
							"  pass the correct --path, or drop --expect-workspace if any tree is acceptable",
						expectWorkspace, ident.Describe())
				}
				fmt.Printf("Workspace: %s\n", ident.Describe())
			}

			// 3c. Refuse-fast sshfs version guard (MOUNT-009). This runs ONCE,
			// on the shared code path, BEFORE the mountpoint is created and
			// before any sshfs exec — including every attempt the retry loop
			// below could make. Default is warn-and-proceed (a version probe
			// must never block a working mount); --sshfs-require-patched turns
			// an affected or unverifiable sshfs into a named refusal here.
			//
			// The stored command's first field is the sshfs binary the mount
			// will exec — the client rewrite below touches only key/host
			// arguments, never field 0 — so the guard probes exactly the
			// binary the mount path uses.
			mountFields := strings.Fields(mountCmd)
			if len(mountFields) == 0 {
				return fmt.Errorf("invalid SSHFS mount command: %s", mountCmd)
			}
			// The probe shells out to the host's sshfs binary, so it honours the
			// same explicit subprocess-test skip as the mount preflight (which
			// shells out to a real host for the same reason): a subprocess
			// harness whose PATH carries process-group fixtures (proc_lifecycle
			// tests) premised exactly ONE sshfs exec per CLI run, and a probe
			// would consume — and group-kill — that fixture first.
			if os.Getenv("BUNKER_SKIP_MOUNT_PREFLIGHT") != "" {
				fmt.Fprintln(os.Stderr, "bunker: note: sshfs version probe skipped (BUNKER_SKIP_MOUNT_PREFLIGHT set)")
			} else if err := guardSSHFSVersion(cmd.Context(), mountFields[0], sshfsRequirePatched); err != nil {
				return err
			}

			// 3d. Transport selection (MOUNT-008). Resolved HERE — after every
			// validation step (key, workspace preflight, sshfs version) and
			// before any side effect — so:
			//
			//   - `--driver=fuse-iouring` on a host that cannot provide the
			//     transport is a named refusal that creates no mountpoint and
			//     executes nothing;
			//   - `--driver=auto` (default) adds the io_uring option only when
			//     the probe says this host supports it (libfuse3 exposes the
			//     transport AND kernel >= 6.14 AND enable_uring is on), and on
			//     a host without support prints nothing and changes nothing;
			//   - `--driver=fuse` never probes the host at all.
			//
			// The argv mutation itself happens at step 5b, once the argv is
			// otherwise final, which is what makes "plain transport" a
			// byte-for-byte identical argv.
			transport, terr := resolveFuseTransport(fuseDriver)
			if terr != nil {
				return terr
			}
			iouringActive := transport.ioUringActive()
			if iouringActive {
				fmt.Fprintf(os.Stderr, "bunker: FUSE io_uring transport: will pass `-o %s` to sshfs — %s\n",
					iouringMountOption, transport.Capability.String())
			}

			// 4. Ensure mount point exists (private to this user).
			if err := os.MkdirAll(mountPoint, 0o700); err != nil {
				return fmt.Errorf("create mount point %s: %w", mountPoint, err)
			}
			if err := checkWritableDir(mountPoint); err != nil {
				return err
			}

			// 5. Build the SSHFS command: rewrite the stored command for
			// this client (client-local key + resolved host), then
			// substitute the mount point. The stored command ends with the
			// daemon default mount point; replace it with the
			// user-provided one so the same command works for arbitrary
			// paths.
			clientMountCmd := rewriteSSHFSMount(mountCmd, serverHost, resolvedHost, keyPath)
			parts := strings.Fields(clientMountCmd)
			if len(parts) < 2 {
				return fmt.Errorf("invalid SSHFS mount command: %s", clientMountCmd)
			}
			parts[len(parts)-1] = mountPoint

			// 5. Durability + resource-safety options. These are constructed
			// by the CLIENT rather than inherited from the daemon-stored
			// command string (GAP-107): the stored command carries only the
			// identity/mount basics, so a mount that survives a transport blip,
			// detects a dead peer, bounds its own connect time and releases the
			// mountpoint when the process dies has to be asked for here.
			//
			// Note on allow_other: the daemon's stored command may request it
			// for cross-user sharing. In this CLI's default-user mode sshfs
			// defaults to allow_other OFF for a good reason -- the mountpoint is
			// created 0700, so only this user can enter it, while allow_other
			// would let EVERY local user read the agent's files. The flag cannot
			// be un-done safely at mount time, so every flag whose name starts
			// with allow is refused below with a named cause instead of silently
			// producing a world-readable mount. (A future opt-in can support it
			// by creating a 0755/1777 mountpoint and setting user_allow_other.)
			sshfsArgs := durableSSHFSArgs()
			// Append everything except the leading `sshfs` and trailing mount
			// point, then the mount point last.
			sshfsArgs = append(sshfsArgs, parts[1:len(parts)-1]...)
			sshfsArgs = append(sshfsArgs, parts[len(parts)-1])

			// The daemon's stored command always requests allow_other (see
			// manager_spawn.go:583), which widens the agent's files to every
			// local user. This CLI creates a PRIVATE (0700) mountpoint, so the
			// flag is both useless and harmful here: strip it and say so,
			// rather than either refusing (which would break every real mount)
			// or silently passing it through.
			if stripped, offender, found := stripAllowOption(sshfsArgs); found {
				sshfsArgs = stripped
				fmt.Fprintf(os.Stderr, "bunker: note: dropped %q from the agent's stored SSHFS command — this mountpoint is private (0700) to your user, so the option would gain nothing and would expose the agent's files to other local users\n", offender)
			}

			// 5b. Transport application (MOUNT-008): the argv is final except
			// for this, so `-o io_uring` is the last option added and the
			// plain transport stays byte-identical to the pre-MOUNT-008 argv.
			if iouringActive {
				sshfsArgs = withFuseIOUringOption(sshfsArgs)
			}

			// 6. Run sshfs with bounded retry. Transient failures
			// (connection resets and similar) are retried with backoff
			// while permanent causes fail immediately. The final
			// exhausted-retry message reports the CLASSIFIED cause from
			// the captured output: the session-limit hint is only shown
			// when the captured output actually contains the transient
			// fragments that indicate it (previously the hint was
			// asserted unconditionally, misdiagnosing e.g. auth or
			// reachability failures as sshd MaxStartups limiting).
			var combined bytes.Buffer
			var lastErr error
			var lastClass, lastReason string
			// Each sshfs ATTEMPT is a long-lived local child and must not
			// outlive this CLI (GAP-084): the attempts run under ONE
			// signal-aware context (SIGINT/SIGTERM/SIGHUP cancels it, and the
			// shared contract in proc.go reaps the in-flight attempt's process
			// group), while every attempt still gets its OWN fresh timeout
			// derived from it — a signal-aware context must not turn a bounded
			// retry loop into a sequence of unbounded attempts.
			mountCtx, stopMountSignals := newChildSignalContext()
			defer stopMountSignals()

			for attempt := 1; attempt <= sshfsMaxAttempts; attempt++ {
				combined.Reset()
				stdoutCap := &bytes.Buffer{}
				stderrCap := &bytes.Buffer{}
				// MOUNT-008: the io_uring attempt is also the transport's
				// ACCEPTANCE probe — the kernel's real answer to "does this
				// host mount over io_uring?" — so it runs under its own named
				// deadline (iouringAcceptanceProbeTimeout) rather than being
				// allowed to sit on the sshfs attempt budget. Bounded either
				// way; never a hang.
				attemptTimeout := sshfsAttemptTimeout
				if iouringActive {
					attemptTimeout = iouringAcceptanceProbeTimeout
				}
				attemptCtx, attemptCancel := context.WithTimeout(mountCtx, attemptTimeout)
				err := sshfsRun(attemptCtx, parts[0], sshfsArgs, stdoutCap, stderrCap)
				attemptCancel()
				_, _ = combined.Write(stdoutCap.Bytes())
				_, _ = combined.Write(stderrCap.Bytes())
				if err == nil {
					lastErr = nil
					break
				}
				if mountCtx.Err() != nil {
					// Signalled while the attempt ran (Ctrl-C, SIGTERM from a
					// manager): the attempt's group was already reaped, so
					// report the interruption and never retry.
					return fmt.Errorf("sshfs: interrupted by a shutdown signal — the mount attempt was stopped (last output: %s)", trimSSHFSOutput(combined.String()))
				}
				// MOUNT-008: a failure whose output names the io_uring
				// transport is PERMANENT, and its remedy is a different
				// transport rather than another attempt. Explicitly
				// requested (`--driver=fuse-iouring`): stop here with a named
				// bounded error that suggests the fallback — one attempt, its
				// own named deadline, no hang and no retry storm. `auto`: warn
				// and continue on the plain transport (the mount then behaves
				// exactly as it would have without this row).
				if iouringActive {
					if named, reason := classifyIOUringMountFailure(combined.String()); named {
						if fuseDriver != FuseTransportAuto {
							return fmt.Errorf("--driver=%s: the mount attempt with `-o %s` failed and the output names that transport — %s (output: %s). Not retrying: the transport, not the attempt, is the problem. Re-run with --driver=%s to mount over the plain FUSE transport (%s)",
								FuseTransportFuseIOUring, iouringMountOption, reason,
								trimSSHFSOutput(combined.String()), FuseTransportFuse, enableCondition())
						}
						fmt.Fprintf(os.Stderr, "bunker: WARNING: the FUSE io_uring mount attempt failed (%s) — falling back to the plain FUSE transport for the remaining attempts\n", reason)
						sshfsArgs = withoutFuseIOUringOption(sshfsArgs)
						iouringActive = false
						lastErr = err
						lastClass, lastReason = classifySSHFSFailure(combined.String(), err)
						continue
					}
				}
				lastErr = err
				lastClass, lastReason = classifySSHFSFailure(combined.String(), err)
				if lastClass != "transient" {
					// Permanent or unknown cause: retrying cannot help. Keep
					// the original cause and do NOT hint at session limiting.
					return fmt.Errorf("sshfs failed: %w (last output: %s)", err, trimSSHFSOutput(combined.String()))
				}
				if attempt < sshfsMaxAttempts {
					fmt.Fprintf(os.Stderr, "bunker: sshfs attempt %d/%d failed (%s); retrying in %s\n",
						attempt, sshfsMaxAttempts, lastReason, sshfsRetryDelay)
					time.Sleep(sshfsRetryDelay)
				}
			}
			if lastErr != nil {
				if lastReason == "" {
					lastClass, lastReason = classifySSHFSFailure(combined.String(), lastErr)
				}
				msg := fmt.Sprintf("sshfs failed after %d attempts (%s)", sshfsMaxAttempts, lastReason)
				if lastClass == "transient" && mountdriver.ContainsAnyFragment(combined.String(), mountdriver.TransientFragmentsSSHFS()) {
					msg += " — agent host may be limiting parallel SSH sessions; try again or close other tunnels"
				}
				return fmt.Errorf("%s: %w (last output: %s)", msg, lastErr, trimSSHFSOutput(combined.String()))
			}

			fmt.Printf("Mounted %s at %s\n", agentID, mountPoint)
			// The do-not-build guard's physical half: a marker at the mountpoint
			// root that the build-entry wrapper detects. Best effort -- a
			// filesystem that refuses the write still mounts, but the operator
			// is told the guard is blind here.
			if ok, err := WriteMountMarker(mountPoint); !ok {
				fmt.Fprintf(os.Stderr, "bunker: WARNING: could not write the do-not-build marker at %s (%v) — a local build inside this mount will NOT be refused\n", mountPoint, err)
			}
			// SURF-014: the mount is an EDIT channel — after a successful
			// mount, surface where bulk belongs. The mount cannot observe
			// individual file sizes, so this prints the threshold-anchored
			// form of the routing decision, on stderr only: exit codes and
			// machine-parsed stdout are untouched, and nothing prints when
			// bulk_transfer_uses_bunker_cp is off.
			if w := LargeFileMountWarning(BulkTransferThresholdBytes, bulkTransferUsesBunkerCP()); w != "" {
				fmt.Fprintln(os.Stderr, w)
			}
			fmt.Printf("Unmount with: bunker umount %s\n", agentID)
			return nil
		},
	}

	cmd.Flags().StringVar(&serverName, "server", "", "Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default)")
	cmd.Flags().StringVar(&sshKey, "ssh-key", "", "SSH private key path (default: ~/.bunker/keys/<agent-id>)")
	cmd.Flags().StringVar(&remotePath, "path", "", "Remote path inside the agent to mount (default: the agent's home)")
	cmd.Flags().StringVar(&expectWorkspace, "expect-workspace", "", "Refuse to mount unless the resolved workspace matches this git remote (e.g. deployBunker/bunker)")
	cmd.Flags().BoolVar(&sshfsRequirePatched, "sshfs-require-patched", false, "Refuse to mount (before any mount attempt) when the local sshfs is older than "+sshfsPatchedVersion+" or its version cannot be verified — CVE-2026-47187 / CVE-2026-48711. Default: warn and proceed")
	cmd.Flags().StringVar(&fuseDriver, "driver", FuseTransportAuto, "FUSE transport for this mount: "+FuseTransportAuto+" (use the io_uring transport when this host supports it, otherwise mount exactly as before), "+FuseTransportFuse+" (always the plain FUSE transport — the pre-MOUNT-008 behaviour, never probes the host), or "+FuseTransportFuseIOUring+" (require the io_uring transport; refuse with a named error when this host cannot provide it). This selects the FUSE TRANSPORT only — not the sshfs-vs-rclone mount driver, which comes from the agent's MountSpec")
	return cmd
}

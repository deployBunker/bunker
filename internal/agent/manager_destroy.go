// Package agent manages agent lifecycle: create users, generate SSH keys, start dockerd.
package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/deployBunker/bunker/internal/config"
	"github.com/deployBunker/bunker/internal/resource"
	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// StatusHomeRetained is the destroy-path response status for a destroy that
// REFUSED to delete: the agent's home could not be archived and verified, so
// the Linux user, the home directory, the tracker record and the allocated
// port range were all kept (DF-BUNKER-33). Losing the home is the one
// unacceptable outcome; a retained agent can be retried or cleaned up later.
const StatusHomeRetained = "home_retained"

// StatusLiveProcesses is the destroy-path response status for a destroy that
// REFUSED to run userdel because the agent's uid still owns live processes
// (DF-BUNKER-34). Nothing was deleted: the user, the home, the tracker record
// and the port range all survive, and the error names every live process. The
// historical alternative was the partial state userdel -rf leaves when it
// fails on a busy home — user record gone, processes orphaned, the destroy
// reporting not_found (the cube-las-00 incident).
const StatusLiveProcesses = "live_processes"

// ── DF-BUNKER-81: archive SCOPE and archive BUDGET ──────────────────────────
//
// Two defects live in this section, on the same step of the destroy path:
//
//   - SCOPE. A rootless-docker agent's data-root is INSIDE its home
//     ($HOME/.local/share/docker — 442M of a 688M home on the dogfood host).
//     It is runtime state (container/overlay layers the daemon rebuilds on
//     demand), so archiving it bloats the artifact with hundreds of MB of
//     layers AND is what made the archive slow enough to be killed. It is
//     excluded here, by anchored path, from every destroy archive.
//   - BUDGET. The archive used to draw a generic compensating-step budget
//     (rollbackStepTimeout, 15s) — before that, the CLI's fixed 30s deadline.
//     Either way a ~688M home's tar+gzip was SIGKILLed mid-stream (~28s on the
//     live run), the fail-closed gate correctly refused the delete, and the
//     destroy was UNFINISHABLE: attempt after attempt, agent still running.
//     The archive now draws its own context from the SIZE of the home it is
//     about to write (config.ArchiveBudgetForHomeSize) and — like every other
//     compensating action (BNK-DF-001) — detached from the request
//     cancellation, so a disconnecting client cannot kill it half-written.

// archiveExcludedHomeSubdirs lists the home-relative directories that are NOT
// part of the destroy archive. They are RUNTIME STATE, not user data: the
// rootless docker data-root (container + overlay layers, image store) is
// rebuilt on demand by whatever runs next, while the archive exists to
// preserve what cannot be rebuilt (cloned repos, unmerged work, dotfiles,
// tooling — the DF-BUNKER-33 incident).
//
// Paths are home-relative and platform-separated (filepath.Join), so the walk
// (homeArchiveBytes) and the tar patterns (archiveExcludePatterns) derive from
// ONE spelling and cannot drift apart.
func archiveExcludedHomeSubdirs() []string {
	return []string{filepath.Join(".local", "share", "docker")}
}

// archiveExcludePatterns renders the `--exclude` patterns for a tar run of the
// form `tar czf <archive> -C <parent> <base>`. GNU tar stores the members of a
// named operand as `<base>/<path>`, so every pattern is ANCHORED at the
// archived base: a bare `.local/share/docker` pattern would also drop a user's
// project directory of the same name anywhere in the tree. Both the bare and
// the `./`-prefixed spelling are emitted — GNU tar 1.35 matches the bare one
// (measured), other implementations store `./`-prefixed members for the same
// invocation.
//
// A trailing-slash spelling is deliberately NOT emitted: measured on GNU tar
// 1.35, `--exclude=<base>/.local/share/docker/` does NOT match, and the whole
// data-root lands in the archive.
func archiveExcludePatterns(homeBase string) []string {
	var patterns []string
	for _, rel := range archiveExcludedHomeSubdirs() {
		slashed := filepath.ToSlash(rel)
		patterns = append(patterns, homeBase+"/"+slashed, "./"+homeBase+"/"+slashed)
	}
	return patterns
}

// archiveExcludeArgs renders archiveExcludePatterns as tar arguments.
func archiveExcludeArgs(homeBase string) []string {
	patterns := archiveExcludePatterns(homeBase)
	args := make([]string, 0, len(patterns))
	for _, p := range patterns {
		args = append(args, "--exclude="+p)
	}
	return args
}

// homeArchiveBytes returns the number of bytes the archive will actually read
// from homeDir: every file's size with the excluded directories skipped
// entirely, so the figure sizes the ARCHIVE rather than the directory tree. It
// is best-effort and read-only — an unreadable path contributes 0, and the
// caller treats 0 as "unknown size" (the floor budget), because an
// unmeasurable home must never block its own destroy.
func homeArchiveBytes(homeDir string) int64 {
	excluded := archiveExcludedHomeSubdirs()
	var total int64
	_ = filepath.WalkDir(homeDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // best-effort: skip what cannot be read
		}
		rel, rerr := filepath.Rel(homeDir, path)
		if rerr != nil {
			return nil
		}
		if d.IsDir() {
			for _, ex := range excluded {
				if rel == ex {
					return fs.SkipDir
				}
			}
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// archiveExecContextFn builds the context the archive `tar` runs under.
// Package-level seam: tests capture the budget handed to the archive — the
// property DF-BUNKER-81 is about — without waiting out a production budget.
//
// The context is DETACHED from the request cancellation
// (context.WithoutCancel: a client that gives up must not SIGKILL the archive)
// and bounded by the home's own size (config.ArchiveBudgetForHomeSize).
// Production never swaps this.
var archiveExecContextFn = func(requestCtx context.Context, homeBytes int64) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(requestCtx), config.ArchiveBudgetForHomeSize(homeBytes))
}

// userdelRunner runs ONE `userdel -rf <username>`. Package-level seam
// (QA-BUNKER-61) mirroring archiveExecContextFn: tests inject a stub so the
// transient-failure retry path is provable without root or a real host user;
// production code never swaps it. Call semantics are unchanged from the
// inline exec it replaced.
var userdelRunner = func(ctx context.Context, username string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, userManagementCommand("userdel"), "-rf", username)
	return cmd.CombinedOutput()
}

// DestroyOption customizes ONE destroy invocation. Options are variadic so
// every existing caller (the TTL reaper, reconciliation, the lifecycle paths
// and their tests) keeps its exact call shape.
type DestroyOption func(*destroyOptions)

// destroyOptions is the resolved option set of one Destroy call.
type destroyOptions struct {
	// skipArchive is the operator's per-request archive opt-out
	// (DF-BUNKER-81 criterion 4): the home is deleted with NO copy, exactly as
	// the daemon-wide `destroy_home_policy: purge` policy does.
	skipArchive bool
}

// destroyCallerKey carries the destroy's caller identity through the request
// context (QA-BUNKER-103) instead of a DestroyOption: the DF-BUNKER-81
// contract pins the option surface ("default destroy passes no option"),
// so labeling the caller must not touch it.
type destroyCallerKey struct{}

// WithDestroyCallerCtx returns a context labeling the code path invoking
// this destroy. The label lands in every destroy-path structured log line
// (caller field). Unlabeled contexts resolve to "unknown".
func WithDestroyCallerCtx(ctx context.Context, caller string) context.Context {
	return context.WithValue(ctx, destroyCallerKey{}, caller)
}

// destroyCallerFromCtx resolves the caller label of this destroy.
func destroyCallerFromCtx(ctx context.Context) string {
	if v, ok := ctx.Value(destroyCallerKey{}).(string); ok && v != "" {
		return v
	}
	return "unknown"
}

// SkipHomeArchive returns the option that skips the fail-closed home archive
// for this destroy. It is the per-request equivalent of
// `agent.destroy_home_policy: purge`, and it is IRREVERSIBLE: userdel -rf then
// deletes the home with no copy anywhere. Callers must surface it as an
// explicit operator choice (the CLI's --archive=false / --purge).
func SkipHomeArchive() DestroyOption {
	return func(o *destroyOptions) { o.skipArchive = true }
}

// archiveAgentHome tars homeDir into archiveDir and VERIFIES the archive
// before the caller is allowed to delete anything. The verification is the
// whole point of the step (DF-BUNKER-33): an archive that does not exist,
// is zero bytes, or lists no real entries is treated as NO archive, and the
// caller must fail closed instead of running userdel -rf behind it.
//
// Invariant (INT-CI-050): a *.tar.gz file that EXISTS in archiveDir is a
// complete, verified archive. Any failure after the tar started — a non-zero
// exit, a SIGKILL from a cancelled request context, a verification failure —
// removes the file it produced, so a truncated tarball can never be mistaken
// for a backup (or count against the retention window).
func (m *AgentManager) archiveAgentHome(execCtx context.Context, homeDir, archiveDir string) (string, error) {
	base := filepath.Base(homeDir)
	if err := os.MkdirAll(archiveDir, 0o700); err != nil {
		return "", fmt.Errorf("create archive dir %s: %w", archiveDir, err)
	}
	archivePath := filepath.Join(archiveDir, base+"-"+time.Now().UTC().Format("20060102T150405Z")+".tar.gz")
	if _, err := os.Stat(archivePath); err == nil {
		return "", fmt.Errorf("archive %s already exists (second destroy within the same second?); refusing to overwrite", archivePath)
	}
	// execCtx is the CALLER'S budgeted step context (BNK-DF-001): the tar is
	// a compensating exec and must not borrow the (already cancelled)
	// request deadline. The caller sizes that budget from the home itself
	// (config.ArchiveBudgetForHomeSize) — see archiveExecContextFn.
	//
	// DF-BUNKER-81 (criterion 3): the agent's own rootless docker data-root is
	// EXCLUDED — it is runtime state (container/overlay layers), not user data.
	args := append([]string{"czf", archivePath}, archiveExcludeArgs(base)...)
	args = append(args, "-C", filepath.Dir(homeDir), base)
	cmd := exec.CommandContext(execCtx, "tar", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		// INT-CI-050: an interrupted archive must never leave a truncated
		// tarball behind. `tar` can be SIGKILLed mid-stream by anything that
		// cancels the request context (os/exec kills the child when the ctx
		// the handler handed it is done — the shape that produced
		// `archive home …: signal: killed` at 25s on CI), and a partial
		// .tar.gz is worse than no file: it sits in the archive dir, counts
		// against destroy_archive_keep/max_bytes as a real backup, and an
		// operator's restore fails on it. The path is provably ours — the
		// pre-existing-archive check above refuses otherwise — so removing it
		// is unambiguous. A removal failure is reported (the refusal below
		// still holds and the home is still retained).
		if rerr := os.Remove(archivePath); rerr != nil && !os.IsNotExist(rerr) {
			return "", fmt.Errorf("archive home %s: %w (output: %s; partial archive %s could NOT be removed: %v)",
				homeDir, err, strings.TrimSpace(string(out)), archivePath, rerr)
		}
		return "", fmt.Errorf("archive home %s: %w (output: %s)", homeDir, err, strings.TrimSpace(string(out)))
	}
	if err := verifyArchiveFile(archivePath); err != nil {
		// Same invariant on the verification path: an archive that did not
		// verify is not a backup, so it must not stay in the archive dir
		// looking like one. The home is retained either way (the caller
		// refuses the destroy), so nothing is lost by dropping the file.
		if rerr := os.Remove(archivePath); rerr != nil && !os.IsNotExist(rerr) {
			return "", fmt.Errorf("%w (unverified archive %s could NOT be removed: %v)", err, archivePath, rerr)
		}
		return "", err
	}
	return archivePath, nil
}

// pruneArchiveDir bounds the archive directory's retention (INFRA-BACKUP-01).
// Only files matching the archiveAgentHome naming convention (*.tar.gz under
// archiveDir) are considered; anything else in the directory is never
// touched. keep > 0 keeps the newest keep archives (mtime descending,
// filename as the tiebreaker — the names embed the UTC timestamp) and
// deletes the rest. maxBytes > 0 additionally deletes OLDEST-first until the
// total size of the remaining archives is at or under the cap, never pruning
// down to zero (the single newest archive always survives — it is the one
// the destroy that just succeeded relies on). Removal errors are reported in
// the returned list/log, not aggravated: the caller treats pruning as
// best-effort — losing an old archive is acceptable, failing a destroy is
// not.
func (m *AgentManager) pruneArchiveDir(archiveDir string, keep int, maxBytes int64) (removed []string, err error) {
	if keep <= 0 && maxBytes <= 0 {
		return nil, nil
	}
	entries, err := os.ReadDir(archiveDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	type archive struct {
		path    string
		name    string
		size    int64
		modTime time.Time
	}
	var archives []archive
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		info, serr := e.Info()
		if serr != nil {
			m.logger.Warn("archive prune: stat failed (leaving file alone)",
				"dir", archiveDir, "file", e.Name(), "error", serr)
			continue
		}
		archives = append(archives, archive{
			path:    filepath.Join(archiveDir, e.Name()),
			name:    e.Name(),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
	}
	if len(archives) == 0 {
		return nil, nil
	}
	var remaining int64
	for _, a := range archives {
		remaining += a.size
	}
	// Newest first: mtime descending, filename as the deterministic
	// tiebreaker (archived names embed the UTC timestamp, so a name
	// descending order alone is already a reasonable approximation).
	sort.Slice(archives, func(i, j int) bool {
		if !archives[i].modTime.Equal(archives[j].modTime) {
			return archives[i].modTime.After(archives[j].modTime)
		}
		return archives[i].name > archives[j].name
	})
	remove := func(a archive) {
		if rerr := os.Remove(a.path); rerr != nil {
			// Best-effort: a file we cannot remove simply survives this
			// pass; report it in the log and the removal list so an
			// operator can see the accounting.
			m.logger.Warn("archive prune: remove failed (leaving file alone)",
				"dir", archiveDir, "file", a.name, "error", rerr)
		}
		remaining -= a.size
	}
	// Keep pass: delete everything beyond the newest `keep` archives.
	candidates := archives
	if keep > 0 {
		if keep < len(archives) {
			for _, a := range archives[keep:] {
				m.logger.Info("archive prune: removing old archive beyond keep limit",
					"dir", archiveDir, "file", a.name, "keep", keep)
				remove(a)
				removed = append(removed, a.name)
			}
		}
		candidates = archives[:min(keep, len(archives))]
	}
	// Size pass: still over the cap? Delete OLDEST-first (candidates is
	// newest-first, so the oldest is the last index) until under it,
	// always retaining at least the single newest archive (stop at index
	// 1 — index 0 is the newest and is never removed by the size pass).
	if maxBytes > 0 && len(candidates) > 1 {
		for i := len(candidates) - 1; i >= 1 && remaining > maxBytes; i-- {
			a := candidates[i]
			m.logger.Info("archive prune: removing old archive over size cap",
				"dir", archiveDir, "file", a.name, "max_bytes", maxBytes)
			remove(a)
			removed = append(removed, a.name)
		}
	}
	return removed, nil
}

// verifyArchiveFile is the DF-BUNKER-33 gate between "an archive file was
// produced" and "the home may be deleted": the file must exist, be
// non-empty, and `tar tzf` must list at least one entry. For GNU tar a
// directory argument always lists at least the archived directory itself
// (trailing slash preserved), so a literally empty listing means something
// is genuinely broken with the artifact; an empty HOME also produces a
// faithful root-only listing (nothing to lose) — it is the destroy path's
// non-empty probe, not this verifier, that routes empty homes away from
// archiving altogether.
func verifyArchiveFile(archivePath string) error {
	info, err := os.Stat(archivePath)
	if err != nil {
		return fmt.Errorf("verify archive %s: %w", archivePath, err)
	}
	if info.Size() == 0 {
		return fmt.Errorf("verify archive %s: archive is empty", archivePath)
	}
	list, err := exec.Command("tar", "tzf", archivePath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("verify archive %s: listing failed: %w (output: %s)", archivePath, err, strings.TrimSpace(string(list)))
	}
	entries := 0
	for _, line := range strings.Split(string(list), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && line != archivePath {
			entries++
		}
	}
	if entries == 0 {
		return fmt.Errorf("verify archive %s: archive lists no entries", archivePath)
	}
	return nil
}

// disableUserUnit runs `systemctl --user disable <unit>` and returns its
// combined output. Package-level seam: tests inject fake systemctl results
// so the destroy path is exercised without touching ambient host state;
// production code never swaps it. execCtx is the CALLER'S budgeted step
// context (BNK-DF-001) — destroy hands a rollback-budget context, not the
// request context.
var disableUserUnit = func(execCtx context.Context, unit string) ([]byte, error) {
	return exec.CommandContext(execCtx, "systemctl", "--user", "disable", unit).CombinedOutput()
}

// normalizeUnitOutput lowercases systemctl output and strips `$` characters
// so needles written against plain variable names match both the `$FOO` and
// bare `FOO` spellings, in whatever case systemd prints them (DF-BUNKER-5
// attempt 1 matched a test paraphrase instead of this output class).
func normalizeUnitOutput(out []byte) string {
	return strings.ReplaceAll(strings.ToLower(string(out)), "$", "")
}

// noUserManagerFailure reports whether a failed `systemctl --user disable`
// is the well-known "this caller has no user session bus" class, which is
// non-actionable for a transient per-agent unit whose user is removed in
// the next step of Destroy.
//
// Matching is on normalised output (see normalizeUnitOutput) and on the
// environment-variable NAMES alone where possible, so the class stays
// robust across systemd versions rewording the sentence around them.
// Verbatim variants observed live (DF-BUNKER-5):
//
//	A (bunker-las-01): Failed to connect to user scope bus via local
//	  transport: $DBUS_SESSION_BUS_ADDRESS and $XDG_RUNTIME_DIR not
//	  defined (consider using --machine=<user>@.host --user ...)
//	B (bunker-mvp):    Failed to connect to bus: No medium found
//	C (dogfood note):  Failed to connect to bus: DBUS_SESSION_BUS_ADDRESS
//	  and XDG_RUNTIME_DIR not defined
func noUserManagerFailure(out []byte) bool {
	o := normalizeUnitOutput(out)
	for _, sig := range []string{
		"dbus_session_bus_address",
		"xdg_runtime_dir",
		"failed to connect to user scope bus",
		"failed to connect to bus",
		"no medium found",
		"has not been booted with systemd",
	} {
		if strings.Contains(o, sig) {
			return true
		}
	}
	return false
}

// unitAbsenceFailure reports whether a failed disable is just systemd
// reporting the unit as absent from the user manager. The per-agent unit is
// the agent's `systemd-run --user` TRANSIENT unit, so it is never "enabled"
// anywhere — "nothing to disable" is the same non-actionable outcome as the
// no-bus class (reproduced live on a destroy whose daemon DID have a bus).
func unitAbsenceFailure(out []byte) bool {
	o := normalizeUnitOutput(out)
	for _, sig := range []string{
		"does not exist",
		"not loaded",
		"is transient or generated",
	} {
		if strings.Contains(o, sig) {
			return true
		}
	}
	return false
}

// lookupUser resolves a username through the system user database. Package-
// level seam: tests inject a fake so destroy never inspects the ambient
// /etc/passwd; production code never swaps it.
var lookupUser = func(username string) (*user.User, error) {
	return user.Lookup(username)
}

// disableLinger runs `loginctl disable-linger <username>` and returns its
// combined output. Package-level seam (mirrors disableUserUnit above): tests
// inject a fake loginctl so the destroy path is exercised without touching
// the host's systemd state; production code never swaps it.
var disableLinger = func(execCtx context.Context, username string) ([]byte, error) {
	return exec.CommandContext(execCtx, "loginctl", "disable-linger", username).CombinedOutput()
}

// disableAgentLinger runs `loginctl disable-linger <username>` and returns
// whether the call was attempted. It is skipped when username is empty or the
// user is already gone — there is no linger entry to disable for a user that
// does not resolve, and loginctl would only report the absence. Callers treat
// every outcome as best-effort: an error is logged (WARN) and the destroy
// proceeds exactly as before (INT-HOST-001).
func disableAgentLinger(execCtx context.Context, username string, logger *slog.Logger) bool {
	if username == "" {
		return false
	}
	if _, err := lookupUser(username); err != nil {
		logger.Debug("skipping linger disable: user absent",
			"username", username, "error", err)
		return false
	}
	out, err := disableLinger(execCtx, username)
	if err != nil {
		logger.Warn("loginctl disable-linger failed (continuing destroy)",
			"username", username, "error", err, "output", string(out))
	} else {
		logger.Debug("disabled linger for agent user", "username", username)
	}
	// Belt and braces (INT-HOST-001): systemd implements enable-linger as
	// exactly the marker file, so if it is still in place after the loginctl
	// exec (loginctl missing, busy, or its reply lost while the file exists),
	// remove it directly. Best-effort like the exec above: a removal failure
	// is logged (WARN) and never fails the destroy.
	marker := lingerMarkerPath(username)
	if _, serr := os.Stat(marker); serr == nil {
		if rerr := os.Remove(marker); rerr != nil {
			logger.Warn("linger marker file still present after disable-linger and could not be removed (continuing destroy)",
				"username", username, "marker", marker, "error", rerr)
		} else {
			logger.Debug("removed residual linger marker file",
				"username", username, "marker", marker)
		}
	}
	return true
}

// agentKillSlicePath resolves the agent user slice's cgroup v2 path through
// the SAME fixture-overridable function the metrics readers use
// (resource.agentUserSliceFn), so tests can point the kill step at a fixture
// directory and the production layout has exactly one spelling.
// Production code never swaps it.
var agentKillSlicePath = func(uid int) string {
	return resource.AgentUserKillSlicePath(uid)
}

// startKilledUserManager re-arms the system service, not the caller's user bus.
// Tests replace this seam to avoid operating on the host's systemd.
var startKilledUserManager = func(ctx context.Context, unit string) ([]byte, error) {
	return exec.CommandContext(ctx, "systemctl", "start", unit).CombinedOutput()
}

// killAgentCgroupSubtree writes "1" to the agent user slice's cgroup.kill
// (GAP-120), atomically SIGKILLing EVERY process the agent owns — the
// rootless dockerd unit, its containers and proxy children, and every SSH
// session scope — BEFORE the stop/userdel sequence runs. This closes the
// destroy race where an orphaned docker-proxy forked between the stop
// stages and the process probe keeps a mapped port open and the home busy,
// leaving userdel to fail (or --force to paper over the error).
//
// The slice also contains user@<uid>.service and its user-managed children;
// killing them is part of that blast radius. Re-start the system user manager
// immediately after the kill so surviving system-unit dockerd processes can
// use the user bus again. The later normal teardown may stop the manager;
// re-arming does not restore killed workloads and failures remain best-effort.
//
// Best-effort BY DESIGN, every outcome logged, none fatal:
//
//   - nil: subtree killed; the following steps see an already-quiet uid.
//   - resource.ErrCgroupKillUnavailable: no cgroup v2 on this host (older
//     kernel) — WARN and fall through to the existing path, never silently.
//   - other error: slice absent (already torn down / unknown uid) or the
//     write was refused — WARN and continue; the existing stop/userdel
//     sequence and the DF-34 live-process gate remain the correctness
//     backstops.
//
// The uid is looked up through the shared lookupUser seam; an unresolvable
// user skips the kill (nothing owns a slice). The path is the agent's OWN
// user slice (resource.AgentUserKillSlicePath) — never the host root cgroup.
// Called from Destroy BEFORE stopDockerdDirect/userdel, so the write is
// ordered before the delete.
func (m *AgentManager) killAgentCgroupSubtree(execCtx context.Context, username, agentID string, logger *slog.Logger) {
	if _, err := lookupUser(username); err != nil {
		// User record gone: no uid owns a slice — the idempotent path.
		logger.Debug("skipping cgroup.kill: user absent",
			"agent_id", agentID, "username", username, "error", err)
		return
	}
	uidNum, ok := resolveUsernameUID(username)
	if !ok {
		logger.Warn("cgroup.kill skipped: uid of agent user unresolvable (continuing destroy)",
			"agent_id", agentID, "username", username)
		return
	}
	slice := agentKillSlicePath(int(uidNum))
	if err := resource.KillCgroup(slice); err != nil {
		if errors.Is(err, resource.ErrCgroupKillUnavailable) {
			logger.Warn("cgroup.kill unavailable (no live cgroup v2 directory for the agent uid); falling back to the stop/userdel destroy sequence",
				"agent_id", agentID, "uid", uidNum, "error", err)
			return
		}
		logger.Warn("cgroup.kill failed; continuing destroy through the existing stop/userdel sequence",
			"agent_id", agentID, "username", username, "uid", uidNum, "slice", slice, "error", err)
		return
	}
	logger.Info("agent cgroup subtree killed atomically (cgroup.kill)",
		"agent_id", agentID, "username", username, "uid", uidNum, "slice", slice)
	unit := fmt.Sprintf("user@%d.service", uidNum)
	if out, err := startKilledUserManager(execCtx, unit); err != nil {
		logger.Warn("user manager re-arm failed after cgroup.kill (continuing destroy)",
			"agent_id", agentID, "uid", uidNum, "unit", unit, "error", err, "output", string(out))
	} else {
		logger.Info("user manager re-armed after cgroup.kill", "agent_id", agentID, "uid", uidNum, "unit", unit)
	}
}

func (m *AgentManager) Destroy(ctx context.Context, agentID string, force bool, opts ...DestroyOption) (response *v1.DestroyAgentResponse, destroyErr error) {
	archived := false
	skippedArchive := false
	defer func() {
		if response != nil {
			switch response.Status {
			case StatusLiveProcesses:
				m.destroyRefused.Add(1)
			case StatusHomeRetained:
				m.destroyRefused.Add(1)
			case StatusUserdelFailed:
				m.destroyRefused.Add(1)
			case "destroyed":
				switch {
				case archived:
					m.destroyArchived.Add(1)
				case skippedArchive:
					m.destroySkippedArchive.Add(1)
				default:
					m.destroyOK.Add(1)
				}
			default:
				m.destroyError.Add(1)
			}
		} else {
			m.destroyError.Add(1)
		}
	}()
	// DF-BUNKER-81: the resolved options of THIS destroy (today: the
	// operator's archive opt-out). Zero value = today's behaviour.
	var dOpts destroyOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&dOpts)
		}
	}
	caller := destroyCallerFromCtx(ctx)

	// BNK-DF-001: the compensating actions of a destroy must never borrow the
	// request deadline. The server hands Destroy the RPC request context,
	// which chi's middleware.Timeout (config request_timeout, default 300s)
	// cancels on slow destroys — and every exec below ran on that ctx, so on
	// an already-cancelled context exec.CommandContext REFUSED to start the
	// command at all: `userdel -rf` silently never ran, the destroy still
	// reported success from the registry's view, and the bunker-<id> user +
	// home survived ssh-able. This is the compensating-action side of the
	// DF-BUNKER-21 spawn-rollback defect class, so it uses the SAME machinery:
	// every compensating stage below draws its own context from the rollback
	// budget (rb) — detached from the request cancellation, bounded on its
	// own, and never already expired (the reserved rollbackStepFloor keeps
	// the late steps, userdel above all, ATTEMPTED). Error handling, logging,
	// force/non-force semantics and evidence paths are unchanged: this is a
	// context-wiring change, not a behavior redesign.
	//
	// Deliberately NOT re-wired: destroyFailureEvidence and the DF-34 gate's
	// process probe (destroyProcessProbe → listUserProcesses) read /proc and
	// the user database directly — they take no context and spawn no
	// processes, so cancellation cannot stop them. The pgrep-based dockerd
	// probe lives INSIDE stopDockerdDirect, which runs on its own budget
	// step below. The DF-63 force kill escalation
	// (m.forceKillUserProcessesFn) already ran on context.Background()
	// before this change (manager.go) — already detached.
	rb := newRollbackBudget(ctx)

	// Step 0: validate agent_id
	if agentID == "" || !validAgentID.MatchString(agentID) {
		// Free is unconditional and idempotent (no-ops for IDs that never
		// held a range); calling it on every early return keeps the
		// "no destroy path leaks a port range" invariant structural
		// (QA-BUNKER-4).
		if m.portAlloc != nil {
			m.portAlloc.Free(agentID)
		}
		return &v1.DestroyAgentResponse{AgentId: agentID, Status: "error"},
			fmt.Errorf("invalid agent_id %q", agentID)
	}

	m.logger.Info("destroying agent", "agent_id", agentID, "caller", caller, "force", force)

	// Step 0.4: Stop and remove the agent's own container through ONLY that
	// agent's rootless socket — BEFORE the dockerd stop below, so no
	// container leaks past the daemon (specs/container-mode.md §4). Best-
	// effort: a daemon that already died has nothing to clean up. Budgeted
	// step (BNK-DF-001): the docker stop/rm CLI calls are compensating execs
	// that used to no-op on a dead request ctx, leaking the container.
	cctx, ccancel, _ := rb.step()
	if cctx == nil || ccancel == nil {
		cctx, ccancel = context.WithoutCancel(ctx), func() {}
		m.logger.Warn("destroy rollback budget unavailable; container cleanup runs detached", "agent_id", agentID)
	}
	if err := cleanupAgentContainers(cctx, agentID, force, m.logger); err != nil {
		m.logger.Warn("agent container cleanup incomplete", "agent_id", agentID, "error", err)
	}
	ccancel()

	// Step 0.5: Remove user slice cgroup drop-in so stale limits don't
	// accumulate after the agent is destroyed. Budgeted: the daemon-reload
	// inside is a compensating exec too (BNK-DF-001).
	if sctx, scancel, _ := rb.step(); scancel != nil {
		removeUserSliceLimits(sctx, agentID, m.logger)
		scancel()
	}

	// Step 0.6 (GAP-075): unmount and remove the bounded shared-scratch
	// directory and the private-/tmp instance directory. Idempotent, so a
	// partially provisioned agent still destroys cleanly. Best-effort here
	// (the spawn rollback is the caller that records the outcome). Budgeted:
	// the unmount/removal host commands are compensating execs (BNK-DF-001).
	if ictx, icancel, _ := rb.step(); icancel != nil {
		if err := m.removeIsolation(ictx, agentID); err != nil {
			m.logger.Warn("isolation removal incomplete", "agent_id", agentID, "error", err)
		}
		icancel()
	}

	// Step 1: Stop the dockerd systemd user unit
	unitName := "bunker-docker-" + agentID
	username := "bunker-" + agentID

	// Look up the UID before userdel so we can clean up the actual rootless socket
	// created under /run/user/<uid>.
	var uid string
	userPresent := true
	if u, err := lookupUser(username); err == nil {
		uid = u.Uid
	} else {
		userPresent = false
		m.logger.Warn("cannot lookup user before destroy", "username", username, "error", err)
	}

	// Step 0.7 (GAP-134): remove the agent's egress chain while the uid is
	// still resolvable (the chain is keyed on the uid, so a post-userdel
	// removal could no longer name it). The user's processes are already
	// stopped, so no outbound traffic raced the removal. Best-effort
	// compensating step: a failure is logged and the periodic sweep is the
	// backstop (a stale chain keeps enforcing against a uid that no longer
	// exists — fail safe, never fail open).
	if _, ecancel, _ := rb.step(); ecancel != nil {
		if err := m.egressRemove(username); err != nil {
			m.logger.Warn("egress chain removal incomplete", "agent_id", agentID, "error", err)
		} else {
			m.logger.Info("egress chain removed", "agent_id", agentID)
		}
		ecancel()
	}

	// Step 0.75 (GAP-120): kill the agent's ENTIRE cgroup subtree BEFORE any
	// stop/userdel step. cgroup.kill atomically SIGKILLs every process in the
	// user-<uid>.slice subtree — the rootless dockerd, its containers and
	// docker-proxy children, and every exec session scope — so no process can
	// fork its way past the teardown and hold a mapped port or a busy home
	// against the userdel below. Best-effort and additive: an unavailable or
	// refused kill is warned and the historical destroy sequence proceeds
	// unchanged (the stop stages and the DF-34 gate stay the backstops).
	if kctx, kcancel, _ := rb.step(); kcancel != nil {
		m.killAgentCgroupSubtree(kctx, username, agentID, m.logger)
		kcancel()
	}

	// BNK-DF-001: stopDockerdDirect is SHARED with the spawn rollback
	// (manager_spawn.go resetStaleDockerdUnit) and the lifecycle stop path
	// (manager_lifecycle.go terminateAgentProcesses), so its signature and
	// semantics are unchanged — destroy hands it a properly-budgeted context
	// instead of the request context.
	bctx, bcancel, _ := rb.step()
	if bctx == nil || bcancel == nil {
		bctx, bcancel = context.WithoutCancel(ctx), func() {}
		m.logger.Warn("destroy rollback budget unavailable; dockerd stop runs detached", "unit", unitName)
	}
	defer bcancel()

	// The dockerd unit was started via systemd-run --user, so it runs under
	// the agent's user session. systemctl --user from the root foreman session
	// targets the wrong user manager. We must either:
	//   (a) use systemctl --user --machine=<user>@.host, or
	//   (b) find the dockerd PID and kill it directly.
	// Option (b) is simpler and avoids DBus/machined dependencies.
	if err := stopDockerdDirect(bctx, username, unitName, m.logger); err != nil {
		m.logger.Warn("direct dockerd stop failed", "unit", unitName, "error", err)
		// Fallback: try systemctl --user (may work if user linger is enabled).
		// Budgeted step (BNK-DF-001): on a dead request ctx this exec used to
		// be silently refused.
		sctx, scancel, _ := rb.step()
		if sctx == nil || scancel == nil {
			m.logger.Warn("destroy budget unavailable; systemctl stop skipped", "unit", unitName)
		} else {
			cmd := exec.CommandContext(sctx, "systemctl", "--user", "stop", unitName)
			if out, err := cmd.CombinedOutput(); err != nil {
				m.logger.Warn("systemctl stop failed (may not exist)", "unit", unitName, "error", err, "output", string(out))
			}
			scancel()
		}
	}

	// Step 2: Disable the unit (prevent auto-restart). The unit is the
	// agent's `systemd-run --user` TRANSIENT unit: when the caller has no
	// user session bus (the normal case for the root bunkerd daemon), the
	// disable exits non-zero and the transient unit is destroyed together
	// with the agent's user manager anyway — the very next steps remove
	// the Linux user (userdel -rf below) and the socket. Both known
	// non-actionable outcomes — no user session bus, and the unit being
	// absent/not-loaded/transient from the caller's manager — are logged
	// at Debug with the raw output preserved; a genuine disable failure
	// (permission denied, operation not permitted, anything unrecognised)
	// still Warns.
	if out, err := disableUserUnit(ctx, unitName); err != nil {
		switch {
		case noUserManagerFailure(out):
			m.logger.Debug("agent user manager unreachable; transient unit disable skipped",
				"unit", unitName, "reason", "no user session bus",
				"error", err, "output", string(out))
		case unitAbsenceFailure(out):
			m.logger.Debug("transient unit absent from user manager; disable skipped",
				"unit", unitName, "reason", "unit absent, not loaded, or transient",
				"error", err, "output", string(out))
		default:
			m.logger.Warn("systemctl disable failed", "unit", unitName, "error", err, "output", string(out))
		}
	}

	// Step 2b: Wait for the agent's rootless processes to actually exit.
	// userdel -rf refuses to remove a user that still owns running processes,
	// and stopDockerdDirect only SIGKILLs the pids from its first scan —
	// stragglers (an orphaned dockerd reparented after rootlesskit died, or
	// respawned children) can still be alive here. Waiting keeps the non-force
	// path below from treating a slow-shutdown agent as not_found. Budgeted
	// step (BNK-DF-001): the pgrep probes and the kill -KILL reap inside are
	// compensating execs that used to no-op on a dead request ctx.
	if wctx, wcancel, _ := rb.step(); wcancel != nil {
		waitAgentProcessesExit(wctx, username, m.logger)
		wcancel()
	}

	// Step 2b.05 (DF-BUNKER-56): end the agent's systemd user session BEFORE
	// the live-process gate. Spawn enables linger, so the uid always owns its
	// own "systemd --user" + "(sd-pam)" pair; without this step the DF-34
	// gate refused EVERY healthy agent's destroy (CI run 35998446840:
	// TestConcurrency cleanup + the regression battery's "destroy regr-alpha"
	// all refused because the pair was alive). Best-effort: a logind without
	// the session only warns, the gate's pair absorption below is the
	// load-bearing tolerance, and any operator process still refuses loudly.
	// Budgeted step (BNK-DF-001): the loginctl terminate-user exec is
	// compensating and used to be silently refused on a dead request ctx.
	if tctx, tcancel, _ := rb.step(); tcancel != nil {
		terminateAgentUserManager(tctx, username, m.logger)
		tcancel()
	}

	// Step 2b.06 (DF-BUNKER-66): stop the rootless login session's OWN
	// default.target services (dbus-daemon, pipewire, wireplumber,
	// mpris-proxy, …) BEFORE the live-process gate counts them. The user
	// manager is what respawns them, so the terminate above runs FIRST —
	// with the manager gone a stop sticks, and whatever survives the
	// bounded grace is SIGKILLed by pid. Without this step the gate refused
	// on session infrastructure no agent-side remedy could clear (dogfood
	// run 20, docs/dogfood/2026-09-25c): `bunker exec` cannot stop the
	// services (the exec's session close reaps its children) and a detached
	// stop inside the agent is respawned. Best-effort: every failure is
	// logged and the destroy proceeds — the gate remains the backstop, and
	// a real operator process still refuses exactly as before. Budgeted
	// step (BNK-DF-001): the sweep's execs are compensating and used to
	// have no home on the request ctx at all.
	if sctx, scancel, _ := rb.step(); scancel != nil {
		m.stopRootlessSessionServices(sctx, username, m.logger)
		scancel()
	}

	// Step 2b.1 (DF-BUNKER-34): verify the agent's uid is process-free before
	// anything destructive. waitAgentProcessesExit only SIGKILLs the dockerd
	// and rootlesskit pids its first scan saw; ANY other process still running
	// under the agent's uid (a service the agent's operator installed — a
	// scheduler daemon, a node server, a cron job) survives both the stop
	// stages and this reap, and userdel -rf then fails on the busy home while
	// userdel STILL removes the user record. That exact partial state is the
	// cube-las-00 incident: user record gone, ~35 uid processes alive for 20+
	// hours, one of them holding port 3000 and shadowing the next agent's
	// daemon, and the destroy reporting not_found while a "healthy" fleet kept
	// ticking against a deleted workdir. The gate fails LOUDLY instead: the
	// error names the uid, every live process and the remedy. Processes the
	// normal reap could not kill are evidence, not something to paper over. The
	// agent uid's OWN systemd session pair is absorbed by the gate
	// (DF-BUNKER-56) — it is lifecycle infrastructure every lingered agent
	// legitimately owns.
	//
	// DF-BUNKER-63: with force=true the operator has an exit hatch — the
	// foreign processes are terminated with a bounded SIGTERM → SIGKILL
	// escalation (the kill list is logged), the home is archived FIRST, and
	// then the destroy proceeds over the normal path. Without force today's
	// refusal semantics are byte-identical: status live_processes, every pid
	// named, nothing deleted, and (now) the refusal is recorded for the
	// reaper's backoff.
	// The gate records the refusal itself (live_processes on the durable
	// record for the reaper's backoff) and, in force mode, runs the bounded
	// kill escalation internally before returning nil — see its own contract
	// below.
	if gerr := m.gateDestroyOnLiveProcesses(ctx, agentID, username, m.logger, force); gerr != nil {
		return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusLiveProcesses}, gerr
	}

	// Step 2c (INT-HOST-001): disable systemd linger so the per-agent linger
	// file goes away WITH the agent. spawn enables linger on every create and
	// no destroy path ever disabled it: every destroyed agent left
	// /var/lib/systemd/linger/<user> behind forever (8024 entries for 2 live
	// users on the demo host; user-manager starts starved host-wide). This
	// must run BEFORE userdel -rf (Step 3) because the username must still
	// resolve, and it is best-effort: a failure is logged (WARN) and the
	// destroy proceeds exactly as before. Budgeted step (BNK-DF-001): the
	// loginctl disable-linger exec is compensating and used to be silently
	// refused on a dead request ctx.
	if lctx, lcancel, _ := rb.step(); lcancel != nil {
		disableAgentLinger(lctx, username, m.logger)
		lcancel()
	}

	// Step 2.5 (DF-BUNKER-33): archive the agent home BEFORE userdel -rf.
	// The cube-las-00 incident: a scheduled renewal destroyed an agent whose
	// home held an unmerged product repo (4 git worktrees), .ssh and host
	// tooling, and `userdel -rf` deleted all of it with no copy anywhere.
	// DEFAULT policy "archive": tar the home, verify the archive (exists,
	// non-empty, lists real entries), and only then allow the delete.
	// "purge" preserves the historical userdel-only behavior. An archive or
	// verification failure is FAIL-CLOSED: the user, home, tracker record
	// and port range all survive and the response status is home_retained —
	// losing the home is the one unacceptable outcome.
	homeDir := filepath.Join(agentHomeRoot, username)
	homeExists := false
	if st, serr := os.Stat(homeDir); serr == nil && st.IsDir() {
		if entries, derr := os.ReadDir(homeDir); derr == nil && len(entries) > 0 {
			homeExists = true
		}
	}
	// DF-BUNKER-81: the ARCHIVE decision combines the daemon policy with the
	// operator's per-request opt-out (--archive=false / --purge). Splitting it
	// out here keeps one place where "no archive happened" is decided, so a
	// skipped archive can never be reported as an archived one.
	archiveHome := homeExists &&
		!dOpts.skipArchive &&
		m.cfg.Agent.DestroyHomePolicyOrDefault() == config.DestroyPolicyArchive
	switch {
	case archiveHome:
		archiveDir := m.cfg.Agent.DestroyArchiveDirOrDefault()
		// DF-BUNKER-81 criterion 1: the archive's budget is derived from the
		// SIZE of the home it is about to write, not from a fixed
		// compensating-step budget (rollbackStepTimeout, 15s) or a fixed
		// client deadline (30s). homeArchiveBytes excludes exactly what tar
		// excludes, so the figure sizes the ARTIFACT and not the tree.
		homeBytes := homeArchiveBytes(homeDir)
		actx, acancel := archiveExecContextFn(ctx, homeBytes)
		m.logger.Info("archiving agent home before delete",
			"agent_id", agentID,
			"policy", config.DestroyPolicyArchive,
			"home", homeDir,
			"archive_dir", archiveDir,
			"home_bytes", homeBytes,
			"archive_budget", config.ArchiveBudgetForHomeSize(homeBytes).String(),
			"excluded", strings.Join(archiveExcludedHomeSubdirs(), string(filepath.ListSeparator)))
		archivePath, aerr := m.archiveAgentHome(actx, homeDir, archiveDir)
		acancel()
		if aerr != nil {
			if strings.Contains(aerr.Error(), "verify archive") || strings.Contains(aerr.Error(), "archive lists no entries") || strings.Contains(aerr.Error(), "archive is empty") {
				m.archiveFailuresVerify.Add(1)
			} else {
				m.archiveFailuresArchive.Add(1)
			}
			m.logger.Error("agent home archive failed; home RETAINED, userdel NOT run",
				"agent_id", agentID,
				"policy", config.DestroyPolicyArchive,
				"home", homeDir,
				"archive_dir", archiveDir,
				"error", aerr)
			// DF-BUNKER-63: home_retained is a destroy REFUSAL — the TTL
			// reaper must back off instead of retrying every minute. The
			// refusal is recorded on the durable registry record.
			if m.recordDestroyRefusalFn != nil {
				m.recordDestroyRefusalFn(agentID, StatusHomeRetained,
					fmt.Errorf("destroy aborted: agent home %s could not be archived to %s (home retained, nothing deleted)", homeDir, archiveDir))
			}
			return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusHomeRetained},
				fmt.Errorf("destroy aborted: agent home %s could not be archived to %s: %w (home retained, nothing deleted)", homeDir, archiveDir, aerr)
		}
		m.logger.Info("agent home archived and verified",
			"agent_id", agentID,
			"policy", config.DestroyPolicyArchive,
			"archive_path", archivePath)
		archived = true
		// INFRA-BACKUP-01: with the archive VERIFIED and this destroy on
		// the success path, prune old archives so the archive dir has real
		// retention. Best-effort: a prune failure is logged, never allowed
		// to fail a destroy that already succeeded — losing an old archive
		// is acceptable, failing a destroy is not. keep=0 (explicit
		// opt-out) and maxBytes=0 disable their respective passes.
		if removed, perr := m.pruneArchiveDir(archiveDir,
			m.cfg.Agent.DestroyArchiveKeepOrZero(),
			m.cfg.Agent.DestroyArchiveMaxBytes); perr != nil {
			m.archiveFailuresPrune.Add(1)
			m.logger.Warn("archive prune failed (archive dir may grow unbounded)",
				"archive_dir", archiveDir, "error", perr)
		} else if len(removed) > 0 {
			m.logger.Info("archive prune removed old archives",
				"archive_dir", archiveDir, "removed", len(removed))
		}
	case homeExists && dOpts.skipArchive:
		skippedArchive = true
		// DF-BUNKER-81 criterion 4: the operator chose to skip the archive.
		// This is IRREVERSIBLE and it is logged at Warn for that reason — the
		// next thing that happens to the home is `userdel -rf`.
		m.logger.Warn("destroy archive SKIPPED by operator request; the home will be deleted with NO copy",
			"agent_id", agentID,
			"policy", m.cfg.Agent.DestroyHomePolicyOrDefault(),
			"home", homeDir,
			"force", force)
	case homeExists:
		m.logger.Info("destroy_home_policy purge: deleting agent home WITHOUT archiving",
			"agent_id", agentID,
			"policy", config.DestroyPolicyPurge,
			"home", homeDir)
	}

	// Step 3: Remove the Linux user. Budgeted step (BNK-DF-001): THIS is the
	// defect's headline site — on the request ctx, a destroy whose request
	// deadline had expired handed userdel a dead context, exec.CommandContext
	// refused to start it, the destroy still reported success, and the
	// bunker-<id> user + home survived ssh-able. On its own budget step the
	// userdel is always ATTEMPTED and reports its real outcome.
	uctx, ucancel, ufloored := rb.step()
	if ufloored {
		m.logger.Info("destroy rollback anchor spent: userdel runs on the reserved floor",
			"agent_id", agentID, "floor", rollbackStepFloor)
	}
	if uctx == nil || ucancel == nil {
		// Unreachable today (rollbackBudget.step never returns nils), but
		// the non-force path must not userdel without a live context —
		// treat it exactly like a userdel failure with absent evidence.
		m.logger.Error("userdel skipped: destroy rollback budget unavailable", "agent_id", agentID)
		if m.portAlloc != nil {
			m.portAlloc.Free(agentID)
			m.logger.Info("freed port range", "agent_id", agentID)
		}
		m.tracker.Unregister(agentID)
		if perr := m.persistDestroy(agentID); perr != nil {
			m.logger.Warn("registry destroy append failed", "agent_id", agentID, "error", perr)
		}
		m.removeAgentSSHKeyBestEffort(agentID, m.logger)
		return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusUserdelFailed},
			fmt.Errorf("destroy of %s failed: userdel not attempted (destroy rollback budget unavailable)", agentID)
	}
	out, uerr := userdelRunner(uctx, username)
	userdelRecovered := false
	if uerr != nil {
		ucancel()
		// DF-BUNKER-34: a userdel failure that is NOT "the user is already
		// gone" means the host is in exactly the partial state this row
		// exists to prevent — userdel -rf fails on a busy home (processes
		// still hold it) and may have removed the user record while the
		// directory and every process under the uid SURVIVE. That state must
		// surface as a hard error carrying the surviving-process evidence,
		// not as a not_found (the cube-las-00 shape: a "healthy" fleet for
		// 20+ hours ticking against a deleted workdir). The check is
		// evidence-based, not string-matched: re-probe the uid for live
		// processes; anything found rides the error.
		if !destroyUserAbsentOutput(out) {
			evidence := m.destroyFailureEvidence(username)
			if force {
				// REV-BUNKER-003: force mode used to keep a silent
				// continue-on-failure semantic — the failure was logged at
				// Error and execution FELL THROUGH to the normal success
				// path, so a force destroy reported "destroyed" while the
				// user + home survived (exactly the leak shape this file
				// exists to prevent, reached through the --force and the
				// reconcile orphan walk, which always destroys with
				// force=true). Force now runs the SAME bounded recovery the
				// non-force path has (QA-BUNKER-61's single reap + retry),
				// and when the retry ALSO fails it fails VISIBLE: refusal
				// on the durable record, teardown, hard userdel_failed
				// error — never a fall-through to success. Recovery is
				// appropriate for force, not redundant: the force gate's
				// kill escalation has already run by the time userdel is
				// reached, so a force userdel failure is precisely the
				// transient class (busy home, EBUSY, a straggler that died
				// between the probe and the userdel) the retry exists for.
				if rerr := m.retryUserdelOnceAfterReap(rb, agentID, username, out, uerr); rerr == nil {
					// The retry removed the user: flow into the NORMAL
					// success path (Step 4 cleanup, tracker teardown,
					// "destroyed") — not an error return.
					m.logger.Info("userdel retry succeeded; continuing destroy on the normal success path",
						"agent_id", agentID, "username", username)
					userdelRecovered = true
				} else {
					m.logger.Error("userdel failed in force mode; retry failed; destroy refused",
						"username", username, "error", uerr, "retry_error", rerr,
						"output", string(out), "evidence", evidence)
					// REV-BUNKER-003 give-up path — the mirror of the
					// non-force block below. The residue must be VISIBLE
					// before the teardown folds the records away: the
					// refusal goes on the durable registry record (the
					// destroy append below deletes the folded view; the
					// refusal EVENT survives in the journal for replay) so
					// the reaper backs off and `bunker list` shows the
					// leak instead of a completed destroy.
					if m.recordDestroyRefusalFn != nil {
						m.recordDestroyRefusalFn(agentID, StatusUserdelFailed,
							fmt.Errorf("destroy of %s failed: userdel error: %v (output: %s). %s",
								agentID, uerr, strings.TrimSpace(string(out)), evidence))
					}
					// Free the port range first — the in-memory allocator
					// leaks permanently if a destroy path returns without
					// releasing it (the bunker-las-03 pool exhaustion). Free
					// is unconditional and idempotent — it no-ops for IDs
					// with no allocated range.
					if m.portAlloc != nil {
						m.portAlloc.Free(agentID)
						m.logger.Info("freed port range", "agent_id", agentID)
					}
					m.tracker.Unregister(agentID)
					if perr := m.persistDestroy(agentID); perr != nil {
						m.logger.Warn("registry destroy append failed", "agent_id", agentID, "error", perr)
					}
					m.removeAgentSSHKeyBestEffort(agentID, m.logger)
					return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusUserdelFailed},
						fmt.Errorf("destroy of %s failed: userdel error: %v (output: %s). %s",
							agentID, uerr, strings.TrimSpace(string(out)), evidence)
				}
			} else {
				m.logger.Error("userdel failed; destroy aborted with evidence",
					"username", username, "error", uerr, "output", string(out), "evidence", evidence)
				// QA-BUNKER-61: ONE transient userdel failure (busy home, a
				// straggler the teardown's grace missed, EBUSY) used to go
				// straight to the leak path below — agent unregistered + port
				// freed, user + home leaked with NO registry record,
				// invisible to `bunker list`, never reaped (the 4fd101f3
				// incident). Bounded recovery first: reap the uid's
				// stragglers and retry userdel EXACTLY ONCE on a fresh
				// budget step.
				if rerr := m.retryUserdelOnceAfterReap(rb, agentID, username, out, uerr); rerr == nil {
					// The retry removed the user: flow into the NORMAL
					// success path (Step 4 cleanup, tracker teardown,
					// "destroyed") — not an error return.
					m.logger.Info("userdel retry succeeded; continuing destroy on the normal success path",
						"agent_id", agentID, "username", username)
					userdelRecovered = true
				} else {
					m.logger.Error("userdel retry failed; destroy aborted with evidence",
						"username", username, "retry_error", rerr, "evidence", evidence)
					// The residue must be VISIBLE before the teardown folds
					// the records away: the refusal goes on the durable
					// registry record (which still exists here — the destroy
					// append below is what deletes the folded view; the
					// refusal EVENT survives in the journal for replay) and
					// on the tracker status (which still exists here — the
					// Unregister below removes it), so the reaper backs off
					// and `bunker list` shows the leak instead of nothing.
					if m.recordDestroyRefusalFn != nil {
						m.recordDestroyRefusalFn(agentID, StatusUserdelFailed,
							fmt.Errorf("destroy of %s failed: userdel error: %v (output: %s). %s",
								agentID, uerr, strings.TrimSpace(string(out)), evidence))
					}
					// Free the port range first — the in-memory allocator leaks
					// permanently if a destroy path returns without releasing it.
					// The TTL reaper hit this on bunker-las-03: userdel failed
					// against a still-running rootless dockerd, the tracker slot
					// was freed, and the range stayed allocated until the whole
					// pool was exhausted. Free is unconditional and idempotent —
					// it no-ops for IDs with no allocated range.
					if m.portAlloc != nil {
						m.portAlloc.Free(agentID)
						m.logger.Info("freed port range", "agent_id", agentID)
					}
					m.tracker.Unregister(agentID)
					if perr := m.persistDestroy(agentID); perr != nil {
						m.logger.Warn("registry destroy append failed", "agent_id", agentID, "error", perr)
					}
					m.removeAgentSSHKeyBestEffort(agentID, m.logger)
					return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusUserdelFailed},
						fmt.Errorf("destroy of %s failed: userdel error: %v (output: %s). %s",
							agentID, uerr, strings.TrimSpace(string(out)), evidence)
				}
			}
		} else if destroyMailSpoolWarningOutput(out) && destroyDeleteConfirmedOnHost(username) {
			// MON-MONITORING-USERDELHOME-001 (A): Debian/Ubuntu `userdel -rf`
			// exits NONZERO with "userdel: <user> mail spool not found" even
			// when the user + home removal SUCCEEDED — a success-with-warning,
			// not the absent-user class. The discriminator is the HOST, not the
			// wording: the user record is gone (lookupUser fails) AND the home
			// directory is gone (stat on agentHomeRoot/<username> fails), so
			// the delete actually happened regardless of the exit code. The
			// destroy continues on the normal success path instead of the
			// "user already gone" fallback. A still-existing home can never
			// land here — the probe requires it gone — and the branches below
			// refuse any absent-class outcome while the home survives.
			m.logger.Info("userdel exited nonzero with the mail-spool warning but the host probe confirms the delete succeeded; continuing on the success path",
				"agent_id", agentID, "username", username,
				"output", strings.TrimSpace(string(out)))
		} else if !force {
			// The historical "user already gone" path (idempotent destroy or
			// not_found) — unchanged.
			// Free the port range first — the in-memory allocator leaks
			// permanently if a destroy path returns without releasing it.
			// The TTL reaper hit this on bunker-las-03: userdel failed
			// against a still-running rootless dockerd, the tracker slot
			// was freed, and the range stayed allocated until the whole
			// pool was exhausted. Free is unconditional and idempotent —
			// it no-ops for IDs with no allocated range.
			if m.portAlloc != nil {
				m.portAlloc.Free(agentID)
				m.logger.Info("freed port range", "agent_id", agentID)
			}
			if rerr := m.refuseDestroyResidue(agentID, username, caller); rerr != nil {
				return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusUserdelFailed}, rerr
			}
			m.tracker.Unregister(agentID)

			// MON-MONITORING-USERDELHOME-001 (B): this branch used to treat
			// every absent-class userdel failure as "the user is already gone"
			// and return success (idempotent destroy) or a tidy not_found
			// WITHOUT re-probing whether the home directory still exists. When
			// the kill-timer SIGKILLed userdel mid-run on a large home, the
			// passwd entry was gone but /home/bunker-<id> (up to 15G, incl the
			// rootless docker data) SURVIVED — and the destroy reported
			// success: the exact "home outlives its user" leak
			// internal/cli/homes.go documents. Before this branch may return
			// ANY success-shaped answer, the home must be proven gone; a
			// surviving home refuses the destroy (userdel_failed + a recorded
			// refusal) so the reaper backs off and the operator reclaims it.
			if rerr := m.refuseDestroySurvivingHome(agentID, username, uerr, out, caller); rerr != nil {
				if perr := m.persistDestroy(agentID); perr != nil {
					m.logger.Warn("registry destroy append failed", "agent_id", agentID, "error", perr)
				}
				m.removeAgentSSHKeyBestEffort(agentID, m.logger)
				return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusUserdelFailed}, rerr
			}

			// GAP-070 idempotent destroy: the system user is gone AND the
			// durable lifecycle store already knew this agent, so this is a
			// repeat destroy (TTL reaper retry, CLI retry, reconcile
			// cleanup) and it succeeds. A never-seen ID still reports
			// not_found below, which is what makes the two cases
			// distinguishable after a restart or a compaction.
			if !userPresent && m.knownAgent(agentID) {
				if perr := m.persistDestroy(agentID); perr != nil {
					m.logger.Warn("registry destroy append failed", "agent_id", agentID, "error", perr)
				}
				// DF-BUNKER-24: this branch returns BEFORE Step 4.5, so the
				// persisted key has to be removed here too. It is the branch
				// the TTL reaper lands on whenever the agent's system user is
				// already gone (post-restart reap), and skipping it left
				// cfg.Agent.SSHDir/<id> behind forever.
				m.removeAgentSSHKeyBestEffort(agentID, m.logger)
				m.logger.Info("agent already absent; destroy succeeded idempotently",
					"agent_id", agentID, "username", username)
				return &v1.DestroyAgentResponse{AgentId: agentID, Status: "destroyed"}, nil
			}
			// Raw userdel output stays in the server log for diagnostics;
			// the user-facing error must stay clean so the CLI can present
			// a tidy "agent not found" without leaking command output.
			// QA-BUNKER-61: the surviving-state evidence rides the same line
			// — a leak in this class ("user record REMOVED ... home still
			// exists") is diagnosable from the journal alone.
			m.logger.Warn("userdel failed, treating agent as not found",
				"username", username, "error", uerr, "output", string(out),
				"evidence", m.destroyFailureEvidence(username))
			// DF-BUNKER-24: a never-seen ID with a persisted key means the
			// registry is unavailable (or compacted) while the host state is
			// already gone — the reported not_found must still not leave a
			// credential under cfg.Agent.SSHDir/<id> for the next agent that
			// reuses the id. Removal is scoped by removeAgentSSHKey.
			m.removeAgentSSHKeyBestEffort(agentID, m.logger)
			return &v1.DestroyAgentResponse{AgentId: agentID, Status: "not_found"},
				fmt.Errorf("agent %q not found", agentID)
		} else {
			// Force mode, user-absent class: historical behavior. The force
			// branch falls through to the normal success path, so a surviving
			// home here is exactly the leak MON-MONITORING-USERDELHOME-001
			// (B) closed on the non-force side — the destroy would log
			// "agent destroyed" while /home/bunker-<id> survives. The same
			// refusal guard applies: a surviving home can never complete.
			if rerr := m.refuseDestroySurvivingHome(agentID, username, uerr, out, caller); rerr != nil {
				if perr := m.persistDestroy(agentID); perr != nil {
					m.logger.Warn("registry destroy append failed", "agent_id", agentID, "error", perr)
				}
				m.removeAgentSSHKeyBestEffort(agentID, m.logger)
				return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusUserdelFailed}, rerr
			}
			m.logger.Warn("userdel failed in force mode (user absent)", "username", username, "error", uerr, "output", string(out))
		}
	}
	if !userdelRecovered {
		// The first userdel attempt's step context is released on the
		// success path too. The retry-success path skips this: its fresh
		// step context is cancelled inside the retry helper.
		ucancel()
	}

	// Step 4: Clean up /run/bunker/<id>/ directory
	runDir := fmt.Sprintf("/run/bunker/%s", agentID)
	if err := os.RemoveAll(runDir); err != nil && !os.IsNotExist(err) {
		m.logger.Warn("failed to remove run dir", "dir", runDir, "error", err)
	}
	if err := m.refuseDestroyResidue(agentID, username, caller); err != nil {
		return &v1.DestroyAgentResponse{AgentId: agentID, Status: StatusUserdelFailed}, err
	}

	// Step 4a: Clean up the actual rootless socket under /run/user/<uid>. A stale
	// socket here would prevent the next agent that reuses this UID from binding.
	if uid != "" {
		actualSock := fmt.Sprintf("/run/user/%s/docker.sock", uid)
		if err := os.Remove(actualSock); err != nil && !os.IsNotExist(err) {
			m.logger.Warn("failed to remove actual docker socket", "path", actualSock, "error", err)
		}
	}

	// Step 4b (DF-BUNKER-72): remove the uid's RootlessKit state dir
	// (<userRuntimeBaseDir>/<uid>/dockerd-rootless — lock, netns, pid files).
	//
	// Step 4a removes only the socket, and `userdel` removes only the user
	// RECORD: /run/user/<uid> is a tmpfs path that survives destroy, so the
	// next agent spawned on that recycled uid inherits a live-looking lock and
	// its docker.service dies with "[rootlesskit:parent] error: failed to lock
	// .../dockerd-rootless/lock, another RootlessKit is running with the same
	// state directory?". Closing it HERE means the gap is fixed at the source,
	// for every future occupant of the uid, instead of only being cleaned up
	// by the next spawn.
	//
	// Best-effort and never fatal (same contract as the spawn-path scrub): the
	// uid is deliberately checked for live processes first — this branch is
	// also reachable in force mode, and a rootlesskit still alive owns its
	// state dir. A failure is a WARN; the destroy has already succeeded.
	if uid != "" {
		if uidNum, perr := strconv.Atoi(uid); perr == nil {
			scrubStaleDockerdStateDir(ctx, uidNum, m.logger)
		}
	}

	// Step 4b.5 (INT-HOST-006): unload and remove the rootlesskit AppArmor
	// profile spawn installed for this agent
	// (/etc/apparmor.d/home.bunker-<id>.bin.rootlesskit, ensureRootlesskitAppArmor
	// in rootless.go). Every spawn writes and loads one; no destroy path ever
	// unloaded or removed it, so every spawn+destroy cycle leaked a profile
	// file plus a loaded kernel profile (18,043 orphans measured on
	// bunker-mvp vs ~120 baseline). Runs AFTER userdel (the profile names the
	// agent's home binary, but the kernel profile and the /etc file outlive
	// the user record) and beside the Step 4b rootlesskit scrub whose userns
	// the profile exists to allow. Best-effort and never fatal — the destroy
	// has already succeeded; the orphan-sweep class of follow-ups remains the
	// backstop for hosts that accumulated the pre-fix backlog. Budgeted step
	// (BNK-DF-001): the apparmor_parser exec is compensating and must never
	// no-op on a dead request ctx.
	if actx, acancel, _ := rb.step(); acancel != nil {
		if err := removeAgentAppArmorProfileCtx(actx, agentID); err != nil {
			m.logger.Warn("apparmor profile cleanup incomplete",
				"agent_id", agentID, "error", err)
		} else {
			m.logger.Info("apparmor profile removed", "agent_id", agentID)
		}
		acancel()
	}

	// Step 4.5: Clean up persisted SSH key (DF-BUNKER-24: the same helper is
	// also used by the two early returns above and by the reconcile purge, so
	// every path that concludes the agent is gone converges on the same state
	// through one scoped implementation).
	m.removeAgentSSHKeyBestEffort(agentID, m.logger)

	if m.tunnelMgr != nil {
		if err := m.tunnelMgr.Stop(agentID); err != nil {
			m.logger.Warn("tunnel stop failed", "agent_id", agentID, "error", err)
		}
	}

	if m.tailscaleMgr != nil {
		if err := m.tailscaleMgr.Stop(agentID); err != nil {
			m.logger.Warn("tailscale stop failed", "agent_id", agentID, "error", err)
		}
	}

	m.tracker.Unregister(agentID)

	if m.portAlloc != nil {
		m.portAlloc.Free(agentID)
		m.logger.Info("freed port range", "agent_id", agentID)
	}

	// GAP-070: the agent is gone from the host — record that durably so a
	// restart does not resurrect it, and so a repeated destroy of the same
	// ID stays idempotent. The destroy itself already succeeded, so a failed
	// append is logged rather than failing the caller (the next replay would
	// otherwise report a live agent that no longer exists, which
	// reconciliation then purges).
	if err := m.persistDestroy(agentID); err != nil {
		m.logger.Warn("registry destroy append failed", "agent_id", agentID, "error", err)
	}

	m.logger.Info("agent destroyed", "agent_id", agentID)
	return &v1.DestroyAgentResponse{AgentId: agentID, Status: "destroyed"}, nil
}

// gateDestroyOnLiveProcesses verifies the agent user's uid owns NO live
// process before destroy may run userdel -rf (DF-BUNKER-34, criterion 2).
// It runs AFTER the dockerd/rootlesskit reap, the user-manager terminate and
// the rootless session-service stop (DF-BUNKER-66), so the processes it
// finds are exactly the ones the normal teardown could not kill — long-lived
// OPERATOR services the agent's operator installed (a scheduler daemon, a
// node server, a forward script), which survive SIGTERM/SIGKILL rounds aimed
// at the docker stack and keep the home busy. The session infrastructure
// every rootless agent legitimately carries — the systemd session pair
// (DF-BUNKER-56) and the rootless login session's default.target services
// (DF-BUNKER-66) — is absorbed, never counted.
//
// The refusal is loud and complete: the error names the username, the uid,
// every live process (pid + command head) and the remedy. No deletion has
// happened when it fires — the caller returns StatusLiveProcesses with the
// user, home, tracker record and port range intact.
//
// The probe is seam-isolated (destroyProcessProbe) so a unit test drives
// the refusal without touching the host's /proc, and a user that no longer
// resolves skips the gate entirely (the idempotent-destroy path owns that
// case; there is no uid to check for an already-gone user).
//
// DF-BUNKER-63 exit hatch: with force=true the gate no longer refuses on the
// foreign processes — it terminates them with a bounded SIGTERM → SIGKILL
// escalation (kill list logged, the destroy's own process excluded) and
// returns whatever the post-escalation probe shows; the caller then proceeds
// over the normal destroy path (archive home first, then userdel). The
// refusal-status return is the force path's HONESTY channel: processes that
// survived even the escalation come back as (refused, uid, nil) so the
// caller can still refuse loudly instead of userdel'ing into a busy uid.
// With force=false the refusal semantics are byte-identical to pre-DF-63
// behaviour, and the refusal is additionally recorded on the durable
// registry record for the TTL reaper's backoff.
//
//	Return contract: err == nil → the uid is process-free (or the user record
//	is gone) and the destroy may proceed. err != nil → refusing (caller
//	returns StatusLiveProcesses), including in force mode when the escalation
//	could not clear the uid or the post-escalation state is unobservable —
//	force never trades evidence for momentum.
func (m *AgentManager) gateDestroyOnLiveProcesses(_ context.Context, agentID, username string, logger *slog.Logger, force bool) error {
	procs, uid, ok, err := destroyProcessProbe(username)
	if err != nil {
		// The probe could not run (e.g. /proc unreadable). "Cannot look" must
		// never read as "nothing there" — but it also must not wedge every
		// destroy on an environment without /proc: the gate REFUSES, and the
		// refusal names the probe failure so the operator knows the destroy
		// was blocked by an unobservable host, not by live processes.
		// DF-BUNKER-63: force does NOT bypass an unobservable probe — a
		// forced userdel with no evidence would be exactly the cube-las-00
		// partial state. The refusal is recorded either way.
		refusal := fmt.Errorf("destroy refused: cannot verify that user %s owns no live processes: %v", username, err)
		logger.Error("destroy refused: cannot verify that the user owns no live processes",
			"username", username, "probe_error", err.Error(), "force", force)
		if m.recordDestroyRefusalFn != nil {
			m.recordDestroyRefusalFn(agentID, StatusLiveProcesses, refusal)
		}
		return refusal
	}
	if !ok {
		return nil // user record already gone: no uid to check
	}
	if len(procs) == 0 {
		return nil
	}
	// DF-BUNKER-56 + DF-BUNKER-66: the agent uid's OWN session
	// infrastructure is absorbed — the systemd session pair (DF-56) and the
	// rootless login session's default.target services (DF-66: the
	// dbus/pipewire/wireplumber/mpris-proxy set every rootless-docker agent
	// legitimately carries and the destroy path stops at the source in step
	// 2b.06). Whatever survives the grace windows is lifecycle
	// infrastructure, not an orphanable operator process; ONLY the
	// remainder refuses the destroy.
	_, foreign := splitSessionAndForeign(procs)
	if len(foreign) == 0 {
		logger.Debug("destroy proceeding: only the agent's own session infrastructure remains",
			"username", username, "uid", uid)
		return nil
	}
	if force {
		// DF-BUNKER-63 exit hatch: bounded SIGTERM → SIGKILL escalation over
		// the foreign processes, then re-probe. The escalation's kill list is
		// logged inside killUserProcessesForce.
		if m.forceKillUserProcessesFn != nil {
			m.forceKillUserProcessesFn(username, uid, foreign)
		}
		remaining, _, pok, perr := destroyProcessProbe(username)
		if perr != nil || !pok {
			// Post-escalation state unobservable (probe failure, or the user
			// record vanished mid-escalation): refuse rather than userdel
			// blind — the gate never trades evidence for momentum.
			cause := perr
			if cause == nil {
				cause = fmt.Errorf("user record %s no longer resolves after the escalation", username)
			}
			refusal := fmt.Errorf("destroy --force: post-escalation probe failed; refusing to userdel an unobservable uid for %s (uid %d): %v", username, uid, cause)
			logger.Error("destroy --force: post-escalation probe failed; refusing to userdel an unobservable uid",
				"username", username, "uid", uid, "probe_error", cause.Error())
			if m.recordDestroyRefusalFn != nil {
				m.recordDestroyRefusalFn(agentID, StatusLiveProcesses, refusal)
			}
			return refusal
		}
		_, survivors := splitSessionAndForeign(remaining)
		if len(survivors) > 0 {
			// The escalation could not clear the uid: refuse loudly, exactly
			// like the non-force path (nothing has been deleted yet — the
			// archive and userdel both run after this gate).
			summary := (&orphanUIDCheck{UID: uid, UIDKnown: true, UserExists: true, Processes: survivors}).Describe()
			logger.Error("destroy --force: uid still owns live processes after the SIGTERM/SIGKILL escalation",
				"username", username, "uid", uid, "processes", len(survivors), "evidence", summary)
			refusal := fmt.Errorf("destroy refused: user %s (uid %d) still owns live processes that survived the destroy --force escalation (SIGTERM, then SIGKILL). %s. "+
				"Nothing was deleted. These survived the escalation; stop them by hand and retry: "+
				"bunker ssh %s -- pkill -9 -U %d  (agent user %s still exists, so this reaches the host)",
				username, uid, summary, username, uid, username)
			if m.recordDestroyRefusalFn != nil {
				m.recordDestroyRefusalFn(agentID, StatusLiveProcesses, refusal)
			}
			return refusal
		}
		logger.Info("destroy --force cleared the agent uid's live processes; proceeding with teardown",
			"username", username, "uid", uid)
		return nil
	}
	// Non-force: today's refusal, byte-identical, plus the durable refusal
	// record for the reaper's backoff (DF-BUNKER-63 limb 3).
	summary := (&orphanUIDCheck{UID: uid, UIDKnown: true, UserExists: true, Processes: foreign}).Describe()
	logger.Error("destroy refused: agent uid still owns live processes",
		"username", username,
		"uid", uid,
		"processes", len(foreign),
		"evidence", summary)
	refusal := fmt.Errorf("%s", buildDestroyLiveProcessRefusal(username, uid, foreign))
	if m.recordDestroyRefusalFn != nil {
		m.recordDestroyRefusalFn(agentID, StatusLiveProcesses, refusal)
	}
	return refusal
}

// terminateUserManagerGrace bounds the wait for the session pair to exit
// after loginctl terminate-user. Package var so tests keep the suite fast.
var terminateUserManagerGrace = 2 * time.Second

// terminateAgentUserManager asks logind to end the agent user's session so
// its own "systemd --user" + "(sd-pam)" pair does not wedge the DF-34
// live-process gate (DF-BUNKER-56). terminate-user failing (no logind seat,
// session already gone, a container without logind) is NOT an error: the
// outcome is warned with the raw output and the destroy continues — the
// gate's pair absorption is the tolerance that keeps every environment
// working, the terminate is the fast path that makes the gate's probe come
// back empty instead of waiting out the grace window.
func terminateAgentUserManager(execCtx context.Context, username string, logger *slog.Logger) {
	out, err := exec.CommandContext(execCtx, "loginctl", "terminate-user", username).CombinedOutput()
	if err != nil {
		logger.Warn("loginctl terminate-user failed (continuing destroy; the live-process gate absorbs the session pair)",
			"user", username, "error", err, "output", strings.TrimSpace(string(out)))
	}
	deadline := time.Now().Add(terminateUserManagerGrace)
	for {
		procs, _, ok, perr := destroyProcessProbe(username)
		if perr != nil || !ok {
			return
		}
		_, remaining := splitSessionAndForeign(procs)
		if len(remaining) > 0 {
			// Non-session processes are none of this step's business: the
			// gate owns them. Stop waiting and let it refuse loudly.
			return
		}
		if len(procs) == 0 || time.Now().After(deadline) {
			return
		}
		select {
		case <-execCtx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// destroyProcessProbe is the seam behind the gate: it returns the live
// processes owned by the username's uid, the uid, ok=true when the user
// record resolved, and the probe error. Production resolves through the
// lookupUser seam and reads /proc; tests inject fakes.
var destroyProcessProbe = func(username string) (procs []userProcess, uid uint32, ok bool, err error) {
	u, uerr := lookupUser(username)
	if uerr != nil {
		return nil, 0, false, nil // user gone: the idempotent path, not this gate's case
	}
	v, perr := strconv.ParseUint(u.Uid, 10, 32)
	if perr != nil {
		return nil, 0, false, fmt.Errorf("parse uid of %s: %w", username, perr)
	}
	procs, lerr := listUserProcesses(uint32(v))
	if lerr != nil {
		return nil, 0, false, lerr
	}
	return procs, uint32(v), true, nil
}

// buildDestroyLiveProcessRefusal renders the operator-facing refusal for a
// uid that still owns live processes. It is the single construction for the
// gate error and the orphan report line, so the two surfaces cannot drift.
//
// MISCHIEF-DF-24: the remedy used to be the unreachable advice "stop those
// processes on the host, then retry" — no command, no key, no host, and the
// destroy path is the very thing about to remove the operator's access.
// The refusal now carries the EXACT kill command: at refusal time the agent
// user still exists, so `bunker ssh <agent> -- pkill -U <uid>` reaches the
// host with the operator's own spawn key (userdel — the step that removes
// that access — has NOT run). It also names `destroy --force`, the
// DF-BUNKER-63 exit hatch that IS kill-first: a bounded SIGTERM → SIGKILL
// escalation run server-side, with the home still archived first. Neither
// remedy weakens the orphan-safety guarantee: nothing is deleted here, and
// both leave the retry through the same gate.
func buildDestroyLiveProcessRefusal(username string, uid uint32, procs []userProcess) string {
	summary := (&orphanUIDCheck{UID: uid, UIDKnown: true, UserExists: true, Processes: procs}).Describe()
	return fmt.Sprintf(
		"destroy refused: user %s (uid %d) still owns live processes that userdel -rf would orphan. %s. "+
			"These are operator processes bunker destroy does not kill (a previous destroy that "+
			"orphaned them is exactly the failure this gate exists to prevent). The destroy path "+
			"already stops the rootless-docker session's own services (dbus/pipewire and the "+
			"systemd user manager) automatically — whatever remains was started by the agent's "+
			"operator. Nothing was deleted; kill the processes and retry: "+
			"bunker ssh %s -- pkill -U %d  (agent user %s still exists, so this reaches the host) — "+
			"or let the destroy kill them for you: bunker destroy <agent-id> --force "+
			"(SIGTERM, then SIGKILL escalation; the home is still archived first)",
		username, uid, summary, username, uid, username)
}

// StatusUserdelFailed is the destroy-path response status for a userdel -rf
// failure that is NOT the idempotent "user already gone" class (DF-BUNKER-34):
// the host is left in the partial state userdel produces when processes still
// hold the home — the user record may be gone while the directory and every
// uid process survive. The destroy reports it as a hard error carrying the
// surviving-process evidence instead of the historical silent not_found.
const StatusUserdelFailed = "userdel_failed"

// destroyUserAbsentOutput classifies userdel output as the benign
// "user does not exist" class. It is deliberately conservative: anything the
// classifier cannot PROVE is the absent-user case is treated as a real
// failure, because the historical misclassification (every failure read as
// not_found) is the bug. The accepted wordings cover the two shapes userdel
// prints for a missing account (name-based and uid-based); everything else —
// "error removing directory", "user ... is currently used by process",
// permission failures — falls through to the hard-error branch.
func destroyUserAbsentOutput(out []byte) bool {
	o := strings.ToLower(string(out))
	for _, sig := range []string{
		"does not exist",
		"no such user",
		"not found",
	} {
		if strings.Contains(o, sig) {
			return true
		}
	}
	return false
}

// destroyFailureEvidence probes the host state a failed userdel leaves behind
// and renders it as operator-facing evidence: whether the user record is
// still present, whether the uid still owns live processes, and whether the
// home still exists. It is evidence for the destroy error / force-mode log —
// read-only, best-effort, and honest about the parts it could not observe.
func (m *AgentManager) destroyFailureEvidence(username string) string {
	var parts []string
	_, lerr := lookupUser(username)
	switch {
	case lerr == nil:
		parts = append(parts, "user record still present")
	default:
		parts = append(parts, "user record REMOVED from the host while destroy failed")
	}
	if uid, ok := resolveUsernameUID(username); ok {
		procs, perr := listUserProcesses(uid)
		switch {
		case perr != nil:
			parts = append(parts, "process state unobservable: "+perr.Error())
		case len(procs) > 0:
			summary := (&orphanUIDCheck{UID: uid, UIDKnown: true, UserExists: lerr == nil, Processes: procs}).Describe()
			parts = append(parts, summary)
		default:
			parts = append(parts, fmt.Sprintf("no live processes remain under uid %d", uid))
		}
	} else if lerr == nil {
		parts = append(parts, "uid of "+username+" unresolvable")
	}
	home := filepath.Join(agentHomeRoot, username)
	if _, serr := os.Stat(home); serr == nil {
		parts = append(parts, "home directory "+home+" still exists")
	} else {
		parts = append(parts, "home directory "+home+" is gone")
	}
	return "surviving state: " + strings.Join(parts, "; ")
}

// runStateRoot is the per-agent runtime-state directory root ("/run/bunker").
// Package-level seam: tests point it at a temp dir so the residue refusal can
// be exercised without touching the live /run tree.
var runStateRoot = "/run/bunker"

// refuseDestroyResidue fails closed when any post-delete state remains or
// cannot be inspected. It preserves the registry record for retry.
func (m *AgentManager) refuseDestroyResidue(agentID, username, caller string) error {
	var residue []string
	if _, err := lookupUser(username); err == nil {
		residue = append(residue, "passwd entry still exists")
	} else {
		var absent user.UnknownUserError
		if !errors.As(err, &absent) {
			residue = append(residue, "passwd lookup unobservable: "+err.Error())
		}
	}
	for _, path := range []string{filepath.Join(agentHomeRoot, username), filepath.Join(runStateRoot, agentID)} {
		if _, err := os.Lstat(path); err == nil {
			residue = append(residue, path+" still exists")
		} else if !os.IsNotExist(err) {
			residue = append(residue, path+" unobservable: "+err.Error())
		}
	}
	if len(residue) == 0 {
		return nil
	}
	err := fmt.Errorf("destroy of %s refused: %s. %s", agentID, strings.Join(residue, "; "), m.destroyFailureEvidence(username))
	m.logger.Error("destroy refused: residual state", "agent_id", agentID, "caller", caller, "error", err)
	if m.recordDestroyRefusalFn != nil {
		m.recordDestroyRefusalFn(agentID, StatusUserdelFailed, err)
	}
	return err
}

// destroyMailSpoolWarningOutput recognizes the Debian/Ubuntu success-with-
// warning shape: `userdel -rf` removes the user and the home, then exits
// NONZERO with "userdel: <user> mail spool not found" because the mail
// spool file was already absent. Observed live on the production host of
// MON-MONITORING-USERDELHOME-001 (host journal). Deliberately narrow: it
// must NOT subsume the genuine absent-user wordings ("does not exist",
// "no such user"), which stay the destroyUserAbsentOutput class, and it is
// only ever consulted TOGETHER with the host probe below — the wording
// alone is never proof of anything.
func destroyMailSpoolWarningOutput(out []byte) bool {
	o := strings.ToLower(string(out))
	return strings.Contains(o, "mail spool") && strings.Contains(o, "not found")
}

// destroyDeleteConfirmedOnHost is the only thing allowed to turn a
// nonzero-exit userdel into a success classification: the USER RECORD is
// gone (lookupUser fails — the seam, so tests inject fakes) AND the HOME
// DIRECTORY is gone (stat on agentHomeRoot/<username> fails). Both must
// hold; a still-existing home can never confirm a delete. Exit codes and
// output text are never consulted here — that is the defect's lesson
// (MON-MONITORING-USERDELHOME-001 A).
func destroyDeleteConfirmedOnHost(username string) bool {
	_, err := lookupUser(username)
	var absent user.UnknownUserError
	if !errors.As(err, &absent) {
		return false // present or unobservable is not proof of deletion
	}
	home := filepath.Join(agentHomeRoot, username)
	_, err = os.Lstat(home)
	return os.IsNotExist(err)
}

// refuseDestroySurvivingHome is the destroy path's final guard against the
// "home outlives its user" leak (MON-MONITORING-USERDELHOME-001 B): it is
// called on every userdel-failure branch that historically returned a
// success-shaped answer (idempotent destroyed, tidy not_found, and the
// force-mode fall-through), and it refuses that answer when the home
// directory still exists on the host. The refusal is recorded on the
// durable registry record (StatusUserdelFailed, with the destroy's
// surviving-state evidence) so the reaper backs off and the operator path
// reclaims the home. A nil return means the home is gone and the caller's
// success-shaped answer is honest.
func (m *AgentManager) refuseDestroySurvivingHome(agentID, username string, uerr error, out []byte, caller string) error {
	home := filepath.Join(agentHomeRoot, username)
	if _, serr := os.Stat(home); serr != nil {
		return nil // home gone: the success-shaped answer is honest
	}
	evidence := m.destroyFailureEvidence(username)
	m.logger.Error("destroy refused: the user record is gone but the home directory SURVIVED on the host",
		"agent_id", agentID, "username", username, "caller", caller, "surviving_home", home,
		"userdel_error", uerr, "output", strings.TrimSpace(string(out)),
		"evidence", evidence)
	if m.recordDestroyRefusalFn != nil {
		m.recordDestroyRefusalFn(agentID, StatusUserdelFailed,
			fmt.Errorf("destroy of %s refused: user record gone but home directory %s still exists (userdel error: %v, output: %s). %s",
				agentID, home, uerr, strings.TrimSpace(string(out)), evidence))
	}
	return fmt.Errorf("destroy of %s failed: user record removed but home directory %s still exists (leaked home; manual reclamation required). %s",
		agentID, home, evidence)
}

// retryUserdelOnceAfterReap is the bounded recovery QA-BUNKER-61 adds to the
// destroy path (non-force, non-absent-output userdel failure only): reap the
// uid's stragglers with the bounded SIGTERM → SIGKILL escalation, then retry
// userdel EXACTLY ONCE on a fresh rollback-budget step. The budgets prevent
// "context canceled" userdel on today's code (BNK-DF-001), but the transient
// failure class — a busy home, a straggler process, EBUSY — went straight
// from ONE attempt to the leak path (agent unregistered, user + home left
// with no registry record). Bounded: at most one TERM/KILL pass and one
// extra userdel attempt per destroy; any second failure (or an unresolvable
// uid, or a re-scan that cannot prove the uid clear) returns the retry error
// and the caller keeps its hard-error behavior.
func (m *AgentManager) retryUserdelOnceAfterReap(rb *rollbackBudget, agentID, username string, firstOut []byte, firstErr error) error {
	// The stale-marker trap, the fail-closed way: "user is currently used by
	// process" in the FIRST attempt's output is NOT proof of live stragglers
	// (the field case — a stale report while the processes had already
	// exited) and its absence is not proof of none. The reap decision comes
	// from a FRESH uid scan, not from parsing attempt #1's output.
	uid, ok := resolveUsernameUID(username)
	if !ok {
		// Unresolvable uid (or the user record is already gone): the reap
		// is skipped, the retry runs anyway — userdel is idempotent on an
		// already-removed user and succeeds through the retry.
		m.logger.Warn("userdel failed once; uid unresolvable, retrying userdel without a reap",
			"agent_id", agentID, "username", username,
			"first_error", firstErr, "first_output", strings.TrimSpace(string(firstOut)))
	}
	if ok {
		procs, serr := listUserProcesses(uid)
		switch {
		case serr != nil:
			// "Cannot look" must never read as "nothing there": no reap
			// without a scan that can prove the uid clear.
			m.logger.Warn("userdel failed once; uid process re-scan failed, retrying WITHOUT a reap",
				"agent_id", agentID, "username", username, "uid", uid, "scan_error", serr)
		case len(procs) > 0:
			// A stale-marker failure without live processes skips the kill
			// pass entirely — one bounded pass only when processes remain.
			m.logger.Warn("userdel failed once; reaped stragglers and retrying on fresh budget step",
				"agent_id", agentID, "username", username, "uid", uid, "processes", len(procs))
			m.killUserProcessesForDestroyRetry(context.Background(), username, uid, procs)
		default:
			m.logger.Warn("userdel failed once; re-scan shows no uid processes, retrying without a kill pass",
				"agent_id", agentID, "username", username, "uid", uid)
		}
	}
	// The retry draws its own fresh step: detached from the request
	// cancellation (WithoutCancel) and never already-expired (the reserved
	// rollbackStepFloor) — the exact property the incident's first CLI
	// attempt violated on the request context.
	rctx, rcancel, _ := rb.step()
	if rctx == nil || rcancel == nil {
		return fmt.Errorf("userdel retry not attempted (destroy rollback budget unavailable)")
	}
	defer rcancel()
	_, err := userdelRunner(rctx, username)
	return err
}

// waitAgentProcessesExit polls until the agent user owns no rootlesskit or
// dockerd processes (up to ~10s), SIGKILLing stragglers as they are found.
// userdel -rf refuses to remove a user that still owns running processes, so
// destroy must not attempt userdel while rootless docker processes linger —
// a non-force failure there reports not_found, which used to strand the
// agent's port range until the whole pool was exhausted (QA-BUNKER-4).
// pgrep exits non-zero when nothing matches, so an unknown or already-deleted
// user returns immediately.
func waitAgentProcessesExit(execCtx context.Context, username string, logger *slog.Logger) {
	const pollInterval = 200 * time.Millisecond
	deadline := time.Now().Add(10 * time.Second)
	for {
		// pgrep -f treats the pattern as an extended regex: match the
		// dockerd daemon and its rootlesskit supervisor. execCtx is the
		// CALLER'S budgeted step context (BNK-DF-001).
		cmd := exec.CommandContext(execCtx, "pgrep", "-u", username, "-f", "dockerd|rootlesskit")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return // no matching processes — safe to userdel
		}
		pids := strings.Fields(string(out))
		if len(pids) == 0 {
			return
		}
		if time.Now().After(deadline) {
			logger.Warn("agent processes still running after 10s grace; proceeding to userdel",
				"user", username, "pids", strings.Join(pids, ","))
			return
		}
		for _, pid := range pids {
			// Anything still alive here already survived stopDockerdDirect's
			// SIGTERM and 5s grace, so escalate immediately.
			logger.Info("killing lingering agent process", "user", username, "pid", pid)
			_ = exec.CommandContext(execCtx, "kill", "-KILL", pid).Run()
		}
		select {
		case <-execCtx.Done():
			return
		case <-time.After(pollInterval):
		}
	}
}

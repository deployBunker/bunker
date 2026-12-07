// Package agent manages agent lifecycle: create users, generate SSH keys, start dockerd.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"

	"github.com/deployBunker/bunker/internal/config"
	"github.com/deployBunker/bunker/internal/imagespec"
	"github.com/deployBunker/bunker/internal/netmode"
	"github.com/deployBunker/bunker/internal/resource"
)

// agentHomeRoot is the root under which agent home directories live. "/home" in
// production; the spawn-failure regressions point it at a temp directory so the
// whole spawn path — authorized_keys, .profile, the rootless install directory,
// the port metadata — can be driven end to end without writing into the real
// /home of the machine running the tests. Declared as a var (not a const) purely
// as that test seam; production never writes it.
var agentHomeRoot = "/home"

// spawnRunRoot is the root of the per-agent runtime state the spawn creates:
// <root>/<agent_id>/docker.sock, <root>/<agent_id>/tmp and
// <root>/<agent_id>/run. "/run/bunker" in production; the same test seam as
// agentHomeRoot, so a regression can drive the spawn into the rootless stage
// without writing into the host's /run (which needs root, and would leave a
// directory behind on a machine that runs the tests as root).
var spawnRunRoot = filepath.Join("/run", "bunker")

func (m *AgentManager) Spawn(ctx context.Context, req *v1.SpawnAgentRequest) (response *v1.SpawnAgentResponse, spawnErr error) {
	defer func() {
		if spawnErr != nil {
			m.spawnError.Add(1)
		} else {
			m.spawnOK.Add(1)
		}
	}()

	// ── Step 1: Validate or generate agent_id ──────────────────────
	agentID := req.GetAgentId()
	if agentID != "" {
		if !validAgentID.MatchString(agentID) {
			return nil, spawnStageErr(ctx, agentID, StageValidate, fmt.Errorf("invalid agent_id %q: must match [a-z0-9-]{1,63}", agentID))
		}
	} else {
		uuid, err := generateUUIDv4()
		if err != nil {
			return nil, spawnStageErr(ctx, agentID, StageValidate, fmt.Errorf("generate agent_id uuid: %w", err))
		}
		// Use first segment of UUID as short ID.
		agentID = strings.SplitN(uuid, "-", 2)[0]
	}

	// DOGFOOD-015: from here on this spawn is observable. enterSpawnStage
	// records the stage this goroutine is EXECUTING (the same Stage* vocabulary
	// spawnStageErr reports on failure) so a client waiting minutes on a cold
	// host can read real progress instead of inferring it from silence, and the
	// deferred clear is the single exit hook for the progress map — success,
	// every stage failure and every rollback path leave through it, so no stale
	// mark can outlive its spawn.
	defer m.clearSpawnProgress(agentID)
	m.enterSpawnStage(agentID, StageValidate)

	// ── Step 1a: Validate TTL ─────────────────────────────────────
	// SURF-020 (SURF-010 AC3): the persist marking and an explicit TTL are
	// mutually exclusive. A persist-marked agent NEVER expires, so any
	// supplied TTL would be silently meaningless — refuse the conflict at
	// the validate stage, before any side effect.
	persist := req.GetPersist()
	if persist && req.GetTtl() != "" {
		return nil, spawnStageErr(ctx, agentID, StageValidate,
			fmt.Errorf("persist and ttl conflict: a persist-marked agent never expires, so an explicit ttl %q would be silently ignored — drop one", req.GetTtl()))
	}
	// Effective TTL: request > server default. Invalid TTLs are rejected
	// here, before any side effects (user creation, dockerd start), per
	// specs/api.md: TTL format \d+[hmd] (e.g. "6h", "24h", "7d").
	ttl := m.cfg.Agent.DefaultTTL
	if ttl <= 0 {
		ttl = 6 * time.Hour
	}
	if req.GetTtl() != "" {
		parsed, err := ParseAgentTTL(req.GetTtl())
		if err != nil {
			return nil, spawnStageErr(ctx, agentID, StageValidate, fmt.Errorf("invalid ttl %q: %w", req.GetTtl(), err))
		}
		ttl = parsed
	}

	// ── Step 1b: Resolve the safety preset BEFORE any side effect ──
	// GAP-116 precedence: per-spawn flag (req.SafetyPreset) > the
	// BUNKERD_SAFETY_PRESET env > the config global > the built-in default.
	// An unknown name from any source is a hard error (mapped to
	// CodeInvalidArgument by the server) — never a silent fallback. The
	// resolved name is stamped on the agent record so `bunker info` can
	// report the effective preset.
	preset, err := m.cfg.ResolveSafetyPreset(req.GetSafetyPreset())
	if err != nil {
		return nil, spawnStageErr(ctx, agentID, StageValidate, err)
	}
	m.logger.Info("resolved safety preset", "agent_id", agentID, "preset", preset)

	// ── Step 1c: Resolve the mount driver BEFORE any side effect ────
	// MOUNT-006: the requested driver (req.MountDriver, empty = the
	// sshfs default) must be registered on this server. An unknown name
	// REFUSES here — before user creation, port allocation, or dockerd
	// start — with a named error; it never silently falls back to sshfs.
	mountDriver, mountDriverErr := resolveMountDriver(req.GetMountDriver())
	if mountDriverErr != nil {
		return nil, spawnStageErr(ctx, agentID, StageValidate, mountDriverErr)
	}
	m.logger.Info("resolved mount driver", "agent_id", agentID, "driver", mountDriver.Name)

	// ── Step 1d: Resolve the network-isolation mode BEFORE any side effect ──
	// NET-BUNKER-010 (specs/network-isolation.md §5.2 refuse-loudly): the
	// requested mode (req.NetworkMode, empty = the daemon's agent.network_mode
	// config, then the declared default "shared") must be a mode this host can
	// provide. An unknown or unimplemented name REFUSES here — before user
	// creation, port allocation, dockerd start, or ANY systemd-run state —
	// with a named error carrying the offending value and the valid set. It
	// NEVER falls back to shared and reports success: a silent fallback is a
	// manufactured bound, which §5.2 forbids. The resolved mode is stamped on
	// the agent record so `bunker info`/`list` report the boundary actually
	// provided (§5.2 reporting law).
	networkMode, networkModeErr := m.cfg.ResolveNetworkMode(req.GetNetworkMode())
	if networkModeErr != nil {
		return nil, spawnStageErr(ctx, agentID, StageValidate, networkModeErr)
	}
	// NET-BUNKER-011 (specs/network-isolation.md §1.8/§5.2): the procvis
	// mode's boundary is kernel-dependent (mount namespaces + procfs that
	// honors hidepid), and a kernel without it would make the mode a SILENT
	// NO-OP. The host is therefore verified HERE, at the validate stage,
	// before any side effect (user, ports, unit state) — a failing host
	// refuses the spawn with the probe's named reason and NEVER degrades to
	// shared. The verdict is cached once per daemon process; the probe is a
	// read-only throwaway-namespace experiment.
	if networkMode == netmode.ModeProcVis {
		if perr := procVisVerified(m); perr != nil {
			return nil, spawnStageErr(ctx, agentID, StageValidate, perr)
		}
	}
	m.logger.Info("resolved network isolation mode", "agent_id", agentID, "mode", networkMode)

	// ── Step 1e: Resolve the egress policy BEFORE any side effect ────
	// GAP-134 (REQ-E1): the requested mode (req.EgressMode, empty = the
	// daemon's agent.egress.mode config, then the declared safe default
	// "open") must be a mode this build can enforce. An unknown name
	// REFUSES here — before user creation, ports, dockerd, or any firewall
	// state — with a named error carrying the offending value and the valid
	// set. It NEVER falls back to open: a silent fallback is a manufactured
	// bound (the netmode §5.2 law). The allowlist always rides the daemon
	// config (agent.egress.allowlist).
	egressPolicy, egressErr := m.egressResolve(req.GetEgressMode())
	if egressErr != nil {
		return nil, spawnStageErr(ctx, agentID, StageValidate, egressErr)
	}
	m.logger.Info("resolved egress policy", "agent_id", agentID, "mode", egressPolicy.Mode)

	// ── Step 1.7: Validate the image spec BEFORE any side effect ──
	// GAP-064: an invalid or disallowed image spec must fail with a
	// validation error (mapped to CodeInvalidArgument by the server) without
	// creating the user, allocating ports, starting dockerd, or building an
	// image. The parsed spec is carried through the rest of spawn; the nil
	// spec is the common no-customization case. When the feature is disabled
	// server-side, a supplied spec is likewise rejected up front.
	var imageSpec *imagespec.Spec
	if req.GetImageSpec() != nil {
		if m.imageBuilder == nil {
			return nil, spawnStageErr(ctx, agentID, StageValidate, fmt.Errorf("image spec support is not available on this server"))
		}
		spec, err := imagespec.FromProto(req.GetImageSpec())
		if err != nil {
			return nil, spawnStageErr(ctx, agentID, StageValidate, fmt.Errorf("invalid image spec: %w", err))
		}
		imageSpec = spec
	}

	// ── Step 1.5: Check capacity BEFORE allocating a port range ──
	// (allocating first leaks the range when capacity is full — the
	// allocator is in-memory and only freed on destroy)
	m.enterSpawnStage(agentID, StageCapacity)
	if !m.tracker.HasCapacity(1) {
		return nil, spawnStageErr(ctx, agentID, StageCapacity, fmt.Errorf("capacity full: %d/%d agents", m.tracker.Count(), m.tracker.MaxAgents()))
	}

	// ── Step 1.6: Allocate port range ────────────────────────────
	m.enterSpawnStage(agentID, StagePortAlloc)
	var portStart, portEnd uint32
	if m.portAlloc != nil {
		// FLEET-INFRA-1: mark the allocate-to-register window BEFORE
		// allocating. Until the tracker record lands at step 3 the
		// reservation has no tracker owner — the drift sweep's leak
		// signature — so the sweep (minute tick) must see this id as owned.
		// clearSpawnInFlight runs on every exit: the rollback closure and
		// the success path both clear it.
		m.markSpawnInFlight(agentID)
		var allocErr error
		portStart, portEnd, allocErr = m.portAlloc.Allocate(agentID)
		if allocErr != nil {
			m.clearSpawnInFlight(agentID)
			return nil, spawnStageErr(ctx, agentID, StagePortAlloc, fmt.Errorf("port range allocation: %w", allocErr))
		}
	} else {
		// Port allocator disabled — use full configured range as fallback.
		portStart = m.cfg.Agent.PortRangeStart
		portEnd = m.cfg.Agent.PortRangeEnd
	}
	m.logger.Info("allocated port range", "agent_id", agentID, "range", fmt.Sprintf("%d-%d", portStart, portEnd))

	m.logger.Info("spawning agent", "agent_id", agentID)

	// Track what we've created for the rollback on failure.
	var createdUser bool
	var createdUserSlice bool
	var keyFile string
	portRangeAllocated := m.portAlloc != nil

	// INT-CI-005 / DF-BUNKER-21: the rollback must survive request-context
	// cancellation AND must not let one slow compensating step starve the ones
	// after it. The server (internal/server/server.go) wraps the handler in chi
	// middleware.Timeout(cfg.Server.RequestTimeout, 300s by default); when a
	// spawn exceeds it, the request ctx is cancelled and every
	// exec.CommandContext(ctx, ...) in this closure used to die instantly —
	// userdel never ran and the half-created agent (user without key/registry
	// row) was left behind. Detaching the context (context.WithoutCancel) fixed
	// that but still gave every step ONE shared budget, so a step that consumed
	// it left the next ones holding a dead context and silently doing nothing
	// (QA-BUNKER-19: spawn cancelled during the rootless download, host left
	// with 11 orphan bunker-* users and 0 registered agents). Every compensating
	// action now draws its OWN fresh, detached, bounded context from the
	// rollback budget, and every outcome is recorded so the failure breadcrumb
	// can show a partially-rolled-back agent.
	rbRes := &rollbackResult{}
	rb := newRollbackBudget(ctx)
	rollback := func() {
		// Free the port range first — the in-memory allocator leaks
		// permanently if a failed spawn never releases it. No command, no
		// budget: this cannot be starved.
		if portRangeAllocated {
			m.portAlloc.Free(agentID)
			m.clearSpawnInFlight(agentID)
			rbRes.ok("port-range freed")
		}
		// Release the tracker slot defensively. The durable-persist gate below
		// unregisters before it calls this closure, but a rolled-back spawn
		// must never leave the in-memory registry holding an agent that does
		// not exist: capacity math and the reconcile sweep both read it.
		if m.tracker.Get(agentID) != nil {
			m.tracker.Unregister(agentID)
			rbRes.ok("tracker slot released")
		}
		if createdUserSlice {
			rb.runStep("slice-limits "+agentID, rbRes, func(ctx context.Context) {
				if sliceErr := removeUserSliceLimits(ctx, agentID, m.logger); sliceErr != nil {
					rbRes.err("slice-limits: " + sliceErr.Error())
					return
				}
				rbRes.ok("slice-limits removed")
			})
		}
		if createdUser {
			removeAgentUser(rb, agentID, m.logger, rbRes)
		}
		// Key files and the persisted SSH key are plain filesystem removals:
		// they need no context, so no budget can starve them.
		if keyFile != "" {
			os.Remove(keyFile)
			os.Remove(keyFile + ".pub")
		}
		// Remove persisted SSH key from config dir
		sshKeyPath := filepath.Join(m.cfg.Agent.SSHDir, agentID)
		os.Remove(sshKeyPath)
		// GAP-075: drop the scratch and private-/tmp instance directories so a
		// failed spawn cannot leave a provisioned exchange point or tmp
		// instance behind for an agent that does not exist.
		rb.runStep("isolation "+agentID, rbRes, func(ctx context.Context) {
			if isoErr := m.removeIsolation(ctx, agentID); isoErr != nil {
				// DF-BUNKER-21: reported, not swallowed. The rollback used to
				// claim "isolation removed" unconditionally, so a breadcrumb
				// could assert a teardown that had failed.
				rbRes.err("isolation: " + isoErr.Error())
				return
			}
			rbRes.ok("isolation removed")
		})
	}

	// INT-CI-005: every failure return from Spawn flows through this helper so
	// the error names the stage, the journal carries an operator-readable
	// breadcrumb, and slow-stage progress is attributable. `rollbackDone`
	// distinguishes the one failure path that already rolled back itself
	// (the durable-persist gate, which must also Unregister the tracker slot)
	// from every other failure, which is rolled back exactly here.
	var rollbackDone bool
	fail := func(stage string, cause error) error {
		if !rollbackDone {
			rollback()
		}
		err := spawnStageErr(ctx, agentID, stage, cause)
		m.logger.Error("spawn failed",
			"agent_id", agentID,
			"stage", stage,
			"error", err,
		)
		ran, failedRb := rbRes.snapshot()
		writeSpawnFailureBreadcrumb(m.logger, spawnBreadcrumb{
			AgentID: agentID,
			Stage:   stage,
			CtxErr:  ctxErrText(ctx),
			Error:   err.Error(),
			Ran:     ran,
			Failed:  failedRb,
			Notices: rbRes.noticeSnapshot(),
		})
		return err
	}

	// ── Step 2: Create Linux user ──────────────────────────────────
	// INT-CI-044: user creation and the DF-BUNKER-63 precheck run as ONE
	// BOUNDED uid-candidate walk. The first attempt is unchanged (useradd picks
	// the next free uid); when the precheck refuses that uid, the just-created
	// user is released and the walk pins the NEXT candidate explicitly, so a uid
	// carrying foreign live processes is SKIPPED instead of failing the spawn.
	// Nothing about the refusal is weakened: an unobservable scan still fails
	// closed at once, a pre-existing agent user is never touched, and an
	// exhausted walk still fails loudly with the DF-BUNKER-63 collision error.
	username := "bunker-" + agentID
	m.enterSpawnStage(agentID, StageUserCreate)
	var (
		u        *user.User
		uid, gid int
	)
	var walkedCandidates []uint32 // candidate uids this walk used, oldest first
	var pinUID uint32             // 0 = let useradd pick the next free uid
	var cmd *exec.Cmd
	for attempt := 0; ; attempt++ {
		m.logger.Info("creating user", "username", username, "uid_candidate", pinUID, "attempt", attempt+1)
		useraddArgs := []string{"-m", "-s", "/bin/bash"}
		if pinUID != 0 {
			useraddArgs = append(useraddArgs, "-u", strconv.FormatUint(uint64(pinUID), 10))
		}
		useraddArgs = append(useraddArgs, username)
		cmd = exec.CommandContext(ctx, userManagementCommand("useradd"), useraddArgs...)
		out, useraddErr := cmd.CombinedOutput()
		switch {
		case useraddErr == nil:
			createdUser = true
		case strings.Contains(string(out), "already exists"):
			// Idempotent re-registration: the agent user (home, rootless
			// dockerd data, running containers) survived a bunkerd restart /
			// registry wipe. Reuse it instead of failing — createdUser stays
			// false so failure cleanup never userdels an existing user.
			// The keypair + authorized_keys below are refreshed, so the
			// spawn response carries a working key for the same agent id.
			createdUser = false
			m.logger.Info("user already exists; reusing for re-registration", "username", username)
		case pinUID != 0 && isUseraddUIDTaken(out):
			// INT-CI-044: the pinned candidate is already an ACCOUNT on this
			// host (a uid hole above the lowest free one — the shape the walk
			// meets once a previous spawn has taken a uid). The account is
			// untouched and the walk moves to the next candidate.
			uidTaken := fmt.Errorf("useradd -u %d %s failed: %w (output: %s)",
				pinUID, username, useraddErr, strings.TrimSpace(string(out)))
			walkedCandidates = append(walkedCandidates, pinUID)
			next, ok := nextUIDCandidate(pinUID)
			if !ok || attempt >= uidCollisionCandidateRetryLimit() {
				return nil, fail(StageUserCreate, uidCandidatesExhaustedError(uidTaken, walkedCandidates))
			}
			pinUID = next
			continue
		default:
			return nil, fail(StageUserCreate, fmt.Errorf("useradd %s failed: %w (output: %s)", username, useraddErr, string(out)))
		}

		// ── Step 2.5: Provision the GAP-075 isolation boundary ─────────
		// The agent's membership in the isolation group must be in place BEFORE
		// its first login: supplementary groups come from the session and the
		// sshd pam_exec precondition verifies that membership, so an agent
		// without it has every session DENIED (it never falls back to the
		// host's shared /tmp). That step is therefore fatal — the spawn is
		// rolled back rather than leaving an agent that cannot open a session —
		// and the private-/tmp instance directory is created with explicit
		// ownership so the boundary exists before any session opens.
		var (
			lookupErr error
			atoiErr   error
		)
		u, lookupErr = lookupAgentUser(username)
		if lookupErr != nil {
			return nil, fail(StageIsolationProvision, fmt.Errorf("look up agent user %s for isolation provisioning: %w", username, lookupErr))
		}
		uid, atoiErr = strconv.Atoi(u.Uid)
		if atoiErr != nil {
			// DF-BUNKER-63: the collision precheck cannot verify a uid it cannot
			// parse, and scanning uid 0 would be nonsense — fail closed at the
			// collision stage rather than handing out an unverifiable identity.
			return nil, fail(StageUIDCollision, fmt.Errorf("uid of agent user %s is not numeric (%q): the uid-collision precheck cannot verify it (fail closed)", username, u.Uid))
		}
		gid, _ = strconv.Atoi(u.Gid)

		// ── Step 2.6 (DF-BUNKER-63): verify the new uid owns NO live process ──
		// The agent itself has no processes yet, so ANY hit is foreign — the
		// fad4b89a shape: the uid an unrelated production container still runs
		// as. Handing the uid out anyway would grant the agent same-uid signal
		// privilege over that process, breaking the per-user isolation promise.
		// Fail closed through the standard rollback: the just-created user is
		// removed, the spawn fails with a named stage error listing the
		// colliding pids, and the JSONL breadcrumb records it. The probe is
		// seam-isolated (spawnProcessScanner) so tests drive both branches
		// without root.
		m.enterSpawnStage(agentID, StageUIDCollision)
		collisionErr := m.checkSpawnUIDCollision(ctx, username, uint32(uid))
		if collisionErr == nil {
			break // a clean candidate: the precheck passed and the spawn proceeds
		}
		var refusal *uidCollisionRefusal
		if !errors.As(collisionErr, &refusal) || !createdUser {
			// Two refusals are NEVER retried: an UNOBSERVABLE scan (the
			// precheck could not look — fail closed on the spot) and a
			// PRE-EXISTING agent user (the idempotent re-registration path:
			// its uid is not ours to change and the account must never be
			// removed). Both keep the exact DF-BUNKER-63 behavior.
			return nil, fail(StageUIDCollision, collisionErr)
		}
		// INT-CI-044: the candidate that was just refused is recorded, and the
		// walk advances — the release below is what makes the retry possible,
		// so a failed release still refuses loudly, unchanged.
		walkedCandidates = append(walkedCandidates, uint32(uid))
		next, ok := nextUIDCandidate(uint32(uid))
		if !ok || attempt >= uidCollisionCandidateRetryLimit() {
			return nil, fail(StageUIDCollision, uidCandidatesExhaustedError(collisionErr, walkedCandidates))
		}
		if releaseErr := removeFreshAgentUser(ctx, username); releaseErr != nil {
			return nil, fail(StageUIDCollision, fmt.Errorf("%w (uid-candidate retry impossible: %v)", collisionErr, releaseErr))
		}
		createdUser = false
		m.logger.Info("uid candidate refused by the collision precheck; retrying with the next candidate uid",
			"agent_id", agentID,
			"refused_uid", uid,
			"next_uid", next,
			"attempt", attempt+1,
		)
		pinUID = next
	}

	m.enterSpawnStage(agentID, StageIsolationProvision)
	if err := m.provisionIsolation(ctx, agentID, username, uid, gid); err != nil {
		return nil, fail(StageIsolationProvision, fmt.Errorf("provision isolation boundary for %s: %w", agentID, err))
	}

	// ── Step 3: Generate SSH keypair ───────────────────────────────
	m.enterSpawnStage(agentID, StageKeygen)
	keyFile = keyFilePath(agentID)
	// INT-CI-042: a previous spawn of this id that was killed before its
	// rollback ran (CI step/job timeout SIGKILLs bunkerd) leaves the keyfile
	// pair at this deterministic path; ssh-keygen would then prompt
	// interactively on the daemon's closed stdin and the spawn dies at
	// stage keygen. Clear the STALE pair first — this agent's two files only.
	if err := preClearSpawnKeyFiles(agentID); err != nil {
		return nil, fail(StageKeygen, err)
	}
	m.logger.Info("generating SSH keypair", "keyfile", keyFile)
	cmd = newKeygenCmd(ctx, agentID)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fail(StageKeygen, fmt.Errorf("ssh-keygen failed: %w (output: %s)", err, string(out)))
	}
	pubKeyFile := keyFile + ".pub"

	// Read keys into memory.
	privKeyBytes, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fail(StageKeygen, fmt.Errorf("read private key %s: %w", keyFile, err))
	}
	pubKeyBytes, err := os.ReadFile(pubKeyFile)
	if err != nil {
		return nil, fail(StageKeygen, fmt.Errorf("read public key %s: %w", pubKeyFile, err))
	}

	// ── Step 4: Set up .ssh/authorized_keys with DOCKER_HOST env ──
	userHome := filepath.Join(agentHomeRoot, username)
	sshDir := filepath.Join(userHome, ".ssh")
	authKeysFile := filepath.Join(sshDir, "authorized_keys")
	dockerSockPath := filepath.Join(spawnRunRoot, agentID, "docker.sock")
	tmpDir := filepath.Join(spawnRunRoot, agentID, "tmp")

	m.enterSpawnStage(agentID, StageAuthorizedKeys)
	m.logger.Info("setting up authorized_keys", "user", username)
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		return nil, fail(StageAuthorizedKeys, fmt.Errorf("create .ssh dir %s: %w", sshDir, err))
	}
	// Chown the .ssh directory to the user.
	if out, err := exec.CommandContext(ctx, "chown", "-R", username, sshDir).CombinedOutput(); err != nil {
		return nil, fail(StageAuthorizedKeys, fmt.Errorf("chown .ssh dir: %w (output: %s)", err, string(out)))
	}

	// Prepend environment= to the public key line so Docker's SSH transport
	// finds the right socket (requires PermitUserEnvironment=yes in sshd_config).
	// The pubKeyBytes end with a newline from ssh-keygen; strip and re-append.
	//
	// GAP-075: TMPDIR points at /tmp, which an agent's SSH session sees as its
	// OWN private instance (pam_namespace binds the session's /tmp instance
	// there). tmpDir — /run/bunker/<id>/tmp — is still created as a legacy
	// per-agent scratch path but is no longer advertised as TMPDIR, because a
	// shared-namespace directory is not an isolation boundary.
	pubKeyLine := strings.TrimSpace(string(pubKeyBytes))
	envPrefix := fmt.Sprintf(`environment="DOCKER_HOST=unix://%s TMPDIR=%s"`, dockerSockPath, config.IsolationTmpDir)
	authKeysContent := envPrefix + " " + pubKeyLine + "\n"

	if err := os.WriteFile(authKeysFile, []byte(authKeysContent), 0600); err != nil {
		return nil, fail(StageAuthorizedKeys, fmt.Errorf("write authorized_keys: %w", err))
	}
	if out, err := exec.CommandContext(ctx, "chown", username, authKeysFile).CombinedOutput(); err != nil {
		return nil, fail(StageAuthorizedKeys, fmt.Errorf("chown authorized_keys: %w (output: %s)", err, string(out)))
	}

	// ── Step 4a: Provision host SSH key so bunkerd can SSH into the agent ──
	if err := provisionHostSSHKey(ctx, username, authKeysFile, m.logger); err != nil {
		m.logger.Warn("failed to provision host SSH key; agent operations requiring host-to-agent SSH may fail",
			"agent_id", agentID,
			"error", err,
		)
	}

	// ── Step 4b: Set up .profile with DOCKER_HOST + TMPDIR (interactive sessions) ──
	profilePath := filepath.Join(userHome, ".profile")
	profileContent := fmt.Sprintf("# bunker: per-agent Docker socket and enforced private /tmp\nexport DOCKER_HOST=unix://%s\nexport TMPDIR=%s\n", dockerSockPath, config.IsolationTmpDir)
	if err := os.WriteFile(profilePath, []byte(profileContent), 0644); err != nil {
		return nil, fail(StageAuthorizedKeys, fmt.Errorf("write .profile: %w", err))
	}
	if out, err := exec.CommandContext(ctx, "chown", username, profilePath).CombinedOutput(); err != nil {
		return nil, fail(StageAuthorizedKeys, fmt.Errorf("chown .profile: %w (output: %s)", err, string(out)))
	}

	// ── Step 4c: Persist private key to the server's SSH directory ──
	sshKeyPath := filepath.Join(m.cfg.Agent.SSHDir, agentID)
	if err := os.MkdirAll(m.cfg.Agent.SSHDir, 0700); err != nil {
		return nil, fail(StageAuthorizedKeys, fmt.Errorf("create ssh dir %s: %w", m.cfg.Agent.SSHDir, err))
	}
	if err := os.WriteFile(sshKeyPath, privKeyBytes, 0600); err != nil {
		return nil, fail(StageAuthorizedKeys, fmt.Errorf("write ssh private key to %s: %w", sshKeyPath, err))
	}
	m.logger.Info("persisted SSH private key", "path", sshKeyPath)

	// ── Step 5: Start rootless dockerd via systemd-run ─────────────
	// Agents are unprivileged Linux users. A privileged dockerd cannot run as
	// a non-root user, so we use Docker's rootless mode. The setup installs
	// rootlesskit, slirp4netns/vpnkit, and configures subuid/subgid for the
	// user, then starts dockerd-rootless.sh as a systemd user unit.
	dockerSockPath = filepath.Join(spawnRunRoot, agentID, "docker.sock")
	unitName := "bunker-docker-" + agentID
	m.logger.Info("starting rootless dockerd", "unit", unitName, "sock", dockerSockPath)

	m.enterSpawnStage(agentID, StageRootlessInstall)

	// ISO-002: enforce the /run/bunker PARENT before the first per-agent
	// directory is created underneath it — the MkdirAll(spawnRunRoot, …)
	// sites below (socket dir, legacy tmp, rootless runtime dir) would
	// otherwise create it implicitly at 0755, which is exactly why
	// `ls /run/bunker/` enumerated the tenant set for every agent (ISO-002,
	// demonstrated live — spec specs/network-isolation.md §1.8 "Path
	// visibility"). The Ensure repairs (re-mkdir + explicit chmod — the
	// case of a tmpfs /run whose mode resets over reboot) and FAILS, never
	// warns, if the repaired state cannot be asserted (the
	// ErrRunRootForeignMount refusal covers the one repair that must not be
	// attempted: a foreign filesystem mount owning the path). OWNER-UNIT
	// CONTRACT: bunkerd provisions agents as root by construction —
	// chown -R to arbitrary users, /etc/bunkerd, systemd --system units —
	// and the daemon's socket/symlink work here runs as root too, so a
	// 0700 root-owned parent (root bypasses DAC) is transparent to every
	// owner-unit path; what agents lose is enumerate/traverse on PEERS,
	// which is the design goal. Anchored to spec §1.8 — see
	// sockdir_root_linux.go for the full ownership-reasoning comment.
	if err := EnsureAgentRunRoot(spawnRunRoot); err != nil {
		return nil, fail(StageRootlessInstall, fmt.Errorf("enforce runtime root %s: %w", spawnRunRoot, err))
	}
	if err := AssertAgentRunRoot(spawnRunRoot); err != nil {
		return nil, fail(StageRootlessInstall, fmt.Errorf("runtime root %s failed the mode/root-ownership assertion: %w", spawnRunRoot, err))
	}
	// Create the socket directory.
	//
	// NET-BUNKER-007 (specs/network-isolation.md §6.1): this is the agent's
	// entire docker control channel. A `chown` does NOT set the mode, so the
	// 0700 mode is set EXPLICITLY here (never the umask), and the spawn
	// STATS THE MODE BACK before proceeding — a chmod that exited 0 is not
	// proof. Siblings were already 0700 (legacy tmp below, the rootless
	// runtime dir below that); this directory was the lone 0755, which is
	// exactly why ISO-002's `ls /run/bunker/` enumerates every tenant: 0755
	// let any agent list and traverse every other agent's runtime directory
	// and socket path. No caller needs broader access on this path: the
	// daemon does its socket/symlink work as root (spec §1.8) and the agent
	// itself needs only its OWN directory (owner rwx), so 0700 + chown to
	// the agent is the contract — group and world keep zero bits.
	sockDir := filepath.Dir(dockerSockPath)
	if err := EnsureAgentSocketDir(ctx, username, sockDir); err != nil {
		return nil, fail(StageRootlessInstall, fmt.Errorf("create docker sock dir %s: %w", sockDir, err))
	}
	if err := AssertAgentSocketDir(sockDir, uint32(uid)); err != nil {
		// The read-back is the ASSERTION (§6.3): ownership or mode not as
		// claimed is a failed spawn, never a warn-and-continue — a boundary
		// that was not verified is not a boundary (§5.2).
		return nil, fail(StageRootlessInstall, fmt.Errorf("socket dir %s failed the 0700/ownership assertion: %w", sockDir, err))
	}

	// Legacy per-agent scratch under /run/bunker/<id>/tmp (mode 0700) for
	// tools that still reference the path directly. GAP-075: this is NOT the
	// isolation boundary any more — the boundary is the enforced private /tmp
	// (pam_namespace per SSH session, PrivateTmp=yes per transient unit), and
	// TMPDIR no longer points here.
	if err := os.MkdirAll(tmpDir, 0700); err != nil {
		return nil, fail(StageRootlessInstall, fmt.Errorf("create tmp dir %s: %w", tmpDir, err))
	}
	if out, err := exec.CommandContext(ctx, "chown", username, tmpDir).CombinedOutput(); err != nil {
		return nil, fail(StageRootlessInstall, fmt.Errorf("chown tmp dir: %w (output: %s)", err, string(out)))
	}

	// Determine resource limits: use request limits or server defaults
	cpuQuota := m.cfg.Agent.DefaultCPUQuota
	memMax := m.cfg.Agent.DefaultMemoryBytes
	diskMax := m.cfg.Agent.DefaultDiskBytes
	maxProcs := m.cfg.Agent.DefaultMaxProcesses
	maxFiles := m.cfg.Agent.DefaultMaxOpenFiles
	maxDockerContainers := m.cfg.Agent.DefaultMaxDockerContainers
	if req.GetLimits() != nil {
		if req.GetLimits().GetCpuQuota() > 0 {
			cpuQuota = req.GetLimits().GetCpuQuota()
		}
		if req.GetLimits().GetMemoryMaxBytes() > 0 {
			memMax = req.GetLimits().GetMemoryMaxBytes()
		}
		if req.GetLimits().GetDiskMaxBytes() > 0 {
			diskMax = req.GetLimits().GetDiskMaxBytes()
		}
		if req.GetLimits().GetMaxDockerContainers() > 0 {
			maxDockerContainers = req.GetLimits().GetMaxDockerContainers()
		}
	}

	// Configure subuid/subgid so rootless Docker can map container root to the
	// agent user. Each agent gets a contiguous 65,536-ID range allocated from a
	// global pool under a host-wide lock, guaranteed disjoint from every other
	// name's range (GAP-140: the previous start=<own uid> scheme overlapped for
	// every pair of agents).
	if err := configureSubIDs(ctx, username); err != nil {
		return nil, fail(StageRootlessInstall, fmt.Errorf("configure subuid/subgid for %s: %w", username, err))
	}

	// Ensure an AppArmor profile exists for rootlesskit on Ubuntu 24.04+
	// where unprivileged user namespaces are restricted by AppArmor. This must
	// happen BEFORE running the rootless docker installer, otherwise the
	// installer fails with permission denied.
	if err := ensureRootlesskitAppArmor(ctx, username, m.logger); err != nil {
		m.logger.Warn("could not ensure rootlesskit AppArmor profile; rootless docker may fail",
			"agent_id", agentID, "error", err)
	}

	// Install the rootless Docker tooling into the agent's home directory.
	// This downloads the official docker-ce-rootless-extras installer when the
	// tools are not already present on the server.
	rootlessBin := filepath.Join(userHome, "bin", "dockerd-rootless.sh")
	if err := installRootlessDocker(ctx, username, userHome, m.logger); err != nil {
		return nil, fail(StageRootlessInstall, fmt.Errorf("install rootless docker for %s: %w", username, err))
	}

	// Ensure an AppArmor profile exists for rootlesskit on Ubuntu 24.04+
	// where unprivileged user namespaces are restricted by AppArmor.
	// (Already ensured above before installRootlessDocker; kept here as a
	// defensive re-check in case the first call failed transiently.)
	if err := ensureRootlesskitAppArmor(ctx, username, m.logger); err != nil {
		m.logger.Warn("could not ensure rootlesskit AppArmor profile; rootless docker may fail",
			"agent_id", agentID, "error", err)
	}

	// Build systemd-run args with cgroup resource limits.
	// Use --system (system-wide unit) with --uid/--gid so the unit runs as the
	// agent user without requiring a running systemd --user manager / D-Bus bus
	// for a freshly-created user. This also lets us apply CPUQuota/MemoryMax.
	//
	// Because the unit is a *user* unit created by systemd-run as the agent
	// user, the cgroup v2 controller files will live under:
	//   /sys/fs/cgroup/user.slice/user-<uid>.slice/user@<uid>.service/bunker-docker-<agentID>.service
	// Limits are enforced by systemd through CPUQuota/MemoryMax, not by writing
	// cgroup files directly. Read-back helpers in internal/resource use this
	// path for metrics verification.
	m.enterSpawnStage(agentID, StageDockerdStart)
	// perf024Residue-style hermetic spawns run against a stubbed user
	// database (the useradd PATH stub appends to a temp passwd file), so this
	// lookup rides the same seam convention as userLookup: production keeps
	// the real user.Lookup, tests swap it.
	u, err = dockerdStartUserLookup(username)
	if err != nil {
		return nil, fail(StageDockerdStart, fmt.Errorf("lookup user %s: %w", username, err))
	}

	// Rootless dockerd started via systemd-run --system --uid creates its Unix
	// socket under the systemd user runtime directory (/run/user/<uid>), not at
	// the custom XDG_RUNTIME_DIR we set. We keep the logical Bunker socket path
	// (/run/bunker/<id>/docker.sock) for authorized_keys, .profile, and the
	// docker tunnel command, and reconcile the two paths with a symlink once
	// dockerd is running.
	actualDockerSockPath := fmt.Sprintf("/run/user/%s/docker.sock", u.Uid)

	// rootlesskit checks that XDG_RUNTIME_DIR is set and writable. On systems
	// where systemd has not created /run/user/<uid>, point it at a per-agent
	// runtime directory under /run/bunker so dockerd-rootless.sh can start.
	// rootlesskit v1.1.1 also uses --copy-up=/etc and --copy-up=/run by
	// default, which requires a writable XDG_RUNTIME_DIR, and the socket
	// directory (/run/bunker/<id>) is chowned to the agent so dockerd can
	// create the socket there.
	rootlessRuntimeDir := filepath.Join(spawnRunRoot, agentID, "run")
	if err := os.MkdirAll(rootlessRuntimeDir, 0700); err != nil {
		return nil, fail(StageDockerdStart, fmt.Errorf("create rootless runtime dir %s: %w", rootlessRuntimeDir, err))
	}
	if out, err := exec.CommandContext(ctx, "chown", username, rootlessRuntimeDir).CombinedOutput(); err != nil {
		return nil, fail(StageDockerdStart, fmt.Errorf("chown rootless runtime dir: %w (output: %s)", err, string(out)))
	}

	// The unit argv (including the GAP-075 PrivateTmp=yes property) is built by
	// a pure function so it is pinned by unit tests rather than by a live host.
	// GAP-116: the limit property block is table-driven from the resolved
	// preset's knob set (identical values/order for every preset in this row).
	// GAP-118: the DoS-containment set resolves from the same preset through
	// the tier table (matrix verdicts) merged with the daemon's admin
	// overrides, and rides the slice drop-in (below) and the R2 landing check.
	unitKnobs, sliceKnobs := KnobsForPreset(preset, cpuQuota, memMax, diskMax, maxProcs, maxFiles)
	// GAP-119: the guarded/hostile opt-in unit-sandboxing set. OFF by default —
	// hardenedUnitKnobs returns nil and nothing below changes; ON adds the
	// measured-safe properties to the unit argv AND to the reported property set
	// (a bound that is not reported is not a bound). The set is resolved once
	// here and consumed by both surfaces, so the argv and `bunker info` can
	// never disagree.
	hardeningKnobs := hardenedUnitKnobs(m.cfg.Agent.HardenedUnitProperties)
	if len(hardeningKnobs) > 0 {
		m.logger.Info("hardened unit properties armed for spawn unit",
			"agent_id", agentID,
			"properties", hardenedUnitKnobNames(true),
		)
	}
	// Reported unit property set, in argv order: the sandbox boundary block
	// first (GAP-119), then the GAP-116 limit block.
	reportedUnitKnobs := append(append([]SystemdKnob{}, hardeningKnobs...), unitKnobs...)
	containment := resolveContainmentKnobs(preset, memMax, m.cfg.Agent)
	// INT-CI-37: the containment render is the FIRST thing that can fail for
	// knob reasons, and it must fail LOUD before systemd-run creates any
	// unit state: an explicit IOWriteBandwidthMax request whose whole-disk
	// device cannot be resolved is a StageSliceLimits failure naming the
	// knob — never a silently-omitted property (the R2 no-silent-no-op rule).
	containKnobs, containErr := sliceContainmentKnobs(containment)
	if containErr != nil {
		return nil, fail(StageSliceLimits, containErr)
	}
	sliceKnobs = append(sliceKnobs, containKnobs...)
	systemdArgs, rootlessEnv := buildRootlessDockerdArgs(dockerdUnitArgs{
		AgentID:        agentID,
		UnitName:       unitName,
		UID:            u.Uid,
		GID:            u.Gid,
		UserHome:       userHome,
		RuntimeDir:     rootlessRuntimeDir,
		DockerSockPath: dockerSockPath,
		RootlessBin:    rootlessBin,
		CPUQuota:       cpuQuota,
		MemoryMax:      memMax,
		DiskMax:        diskMax,
		MaxProcesses:   maxProcs,
		MaxOpenFiles:   maxFiles,
		UnitKnobs:      unitKnobs,
		// GAP-119: the opt-in unit-sandboxing set for this spawn (nil/off by
		// default → no argv element at all).
		HardenedUnitProperties: m.cfg.Agent.HardenedUnitProperties,
		// NET-BUNKER-010/002: the resolved network-isolation mode. "shared"
		// (and the empty zero value) leaves the argv byte-identical;
		// "systemd" adds --property=PrivateNetwork=yes (see
		// buildRootlessDockerdArgs for the mode's contract).
		NetworkMode: networkMode,
	})

	// Clear any leftover state from a previous unit with this name BEFORE
	// systemd-run creates it (see resetStaleDockerdUnit), and retry only
	// the specific transient unit-start timeout.
	out, err := startRootlessDockerd(ctx, unitName, username, systemdArgs, rootlessEnv, m.logger)
	if err != nil {
		return nil, fail(StageDockerdStart, fmt.Errorf("systemd-run rootless dockerd failed: %w (output: %s)", err, string(out)))
	}

	// ── Step 5b: Verify dockerd actually started ─────────────────────
	// systemd-run can return success while the unit fails immediately (missing
	// AppArmor profile, bad subuid mapping, etc.). Wait briefly, then check for
	// a dockerd process and the socket. If not present, capture unit status and
	// fail the spawn so the caller knows what went wrong.
	if err := waitForDockerd(ctx, username, dockerSockPath, actualDockerSockPath, unitName, m.logger); err != nil {
		m.logger.Error("dockerd failed to start; cleaning up agent", "agent_id", agentID, "error", err)
		return nil, fail(StageDockerdStart, err)
	}

	// Enforce maxDockerContainers by asking the *just-started* rootless dockerd
	// how many containers it already hosts. If it exceeds the configured limit,
	// fail the spawn before the tracker is populated and run cleanup.
	//
	// This is the ONLY enforcement point for max_docker_containers: systemd has
	// no per-user container property, and docker's daemon exposes no such limit,
	// so the cap is applied by the daemon at spawn time (the unit argv carries
	// no container-count property — see buildRootlessDockerdArgs).
	m.enterSpawnStage(agentID, StageContainerCap)
	if maxDockerContainers > 0 {
		capCountStarted := time.Now()
		containers, err := countAgentContainers(ctx, dockerSockPath)
		capCountElapsed := time.Since(capCountStarted)
		m.logger.Info("docker container cap counted",
			"agent_id", agentID,
			"containers", containers,
			"elapsed_ms", capCountElapsed.Milliseconds())
		if err != nil {
			return nil, fail(StageContainerCap, fmt.Errorf("count existing containers for %s: %w", username, err))
		}
		if containers >= maxDockerContainers {
			return nil, fail(StageContainerCap, fmt.Errorf("max docker containers exceeded for agent %s: %d >= %d", agentID, containers, maxDockerContainers))
		}
	}

	// ── Step 5b.5: Build the customized image (GAP-064) ────────────
	// When the spawn carries an image spec, build (or reuse from cache) the
	// customized image through this agent's rootless socket. Validation
	// already happened in Step 1.7 (before any side effect), so reaching
	// this point means the spec is valid.
	imageRef := ""
	if imageSpec != nil {
		m.enterSpawnStage(agentID, StageImageBuild)
		built, err := m.imageBuilder.BuildValidated(ctx, agentID, imageSpec)
		if err != nil {
			return nil, fail(StageImageBuild, fmt.Errorf("image spec build for %s: %w", agentID, err))
		}
		imageRef = built
		m.logger.Info("customized image ready", "agent_id", agentID, "image", imageRef)
	}

	// ── Step 5c: Apply cgroup limits to the user slice ─────────────
	// The systemd unit above (bunker-docker-<id>) only constrains the dockerd
	// process.  Non-docker commands (bunker exec <id> -- stress, dd, etc.) run
	// directly as the agent user with no cgroup limits.  To close this gap we
	// create a drop-in snippet for user.slice/user-<uid>.slice that applies the
	// same CPU, memory, disk, process-count, and file-descriptor limits to
	// *every* process owned by the agent user — containers and direct commands
	// alike.
	//
	// GAP-117: the drop-in properties resolve from the SAME tier knob table
	// (KnobsForPreset) as the unit argv — both enforcement points route through
	// one tier resolution, so a tier that narrows a knob can never narrow only
	// one surface.
	//
	// INT-CI-37: the apply step now carries the R2 containment landing check
	// with it — the slice drop-in write AND its daemon-reload MUST land before
	// verifyContainmentLanding reads the live cgroup. The pre-fix order
	// (check right after systemd-run, drop-in written minutes later) read
	// memory.swap.max = "max" off the untouched slice and failed EVERY root
	// spawn at StageSliceLimits (CI run 35835000060). The verify half re-reads
	// the cgroup a bounded number of times, so a systemd that consumes the
	// drop-in slightly after daemon-reload returns still converges — without
	// ever weakening the check: exhaustion reports requested-versus-observed
	// and fails the spawn.
	createdUserSlice = false
	// PERF-022: the slice-limits work is its OWN stage mark. Before this, the
	// drop-in write, the daemon-reload and the containment landing check all
	// ran with the spawn still marked at container-cap — measured on
	// bunker-las-03 (dogfood 2026-11-15): 9.71s of a 23.7s idle warm spawn sat
	// as an unlogged gap between the dockerd-start and session-probe marks,
	// with no way to attribute it from the log.
	m.enterSpawnStage(agentID, StageSliceLimits)
	dropinContent, sliceErr := m.applyUserSliceLimitsAndVerify(ctx, u, cpuQuota, memMax, diskMax, maxProcs, maxFiles, sliceKnobs, containment)
	// PERF-024 (AC3): a non-empty content return means the drop-in is ON
	// DISK — /etc/systemd/system/user-<uid>.slice.d/50-bunker.conf — no
	// matter how the apply+verify gate ended. Arm the rollback's slice
	// cleanup from the FILE FACT, not from the gate verdict: the old code
	// set createdUserSlice only on a fully converged gate, so a spawn whose
	// landing check failed rolled back EVERYTHING EXCEPT the written drop-in
	// and stranded it on the host (measured 3/3 on a scratch daemon,
	// 2026-11-22: /etc/systemd/system/user-1733.slice.d survived with its
	// full standard-preset conf). The cleanup step runs while the agent user
	// still exists (it precedes removeAgentUser), so its lookup and reload
	// behave exactly like the destroy path's.
	if dropinContent != "" {
		createdUserSlice = true
	}
	if sliceErr != nil {
		// The drop-in write itself failing stays the documented best-effort
		// degradation (agent user constrained by the dockerd unit only). But
		// a drop-in that WROTE and then failed its containment landing check
		// is a hard spawn failure at slice-limits — an unenforced containment
		// default must never pass silently.
		if !errors.Is(sliceErr, errSliceApplyWrite) {
			m.logger.Error("slice-limits stage failed; agent will not be reported ready",
				"agent_id", agentID, "stage", StageSliceLimits, "error", sliceErr)
			return nil, fail(StageSliceLimits, sliceErr)
		}
		m.logger.Warn("failed to apply user slice limits; agent user is unconstrained except for dockerd",
			"agent_id", agentID, "error", sliceErr)
	} else {
		createdUserSlice = true
	}

	// ── Step 5d.5: Install the egress policy (GAP-134) ──────────────
	// The agent's uid is known and dockerd is verified up, but the agent is
	// NOT yet registered or reported ready: a failed install in
	// allowlist/none mode fails the spawn HERE — the standard rollback
	// (user, keys, ports, isolation) runs — so an agent is never left
	// running unenforced while its config claims it is restricted
	// (requirement 4). In open mode Install is a no-op that performs ZERO
	// firewall invocations (pinned by TestEgressInstall_OpenModeZeroFirewallCalls).
	if egressPolicy.Enforced() {
		m.enterSpawnStage(agentID, StageEgress)
		installErr := m.egressInstall(egressPolicy, uint32(uid))
		if installErr != nil {
			return nil, fail(StageEgress, installErr)
		}
		m.logger.Info("egress policy installed",
			"agent_id", agentID, "mode", egressPolicy.Mode, "uid", uid)
	}

	// ── Clean up temporary key files (keys are in memory + authorized_keys) ──
	os.Remove(keyFile)
	os.Remove(pubKeyFile)

	// ── Register with tracker ────────────────────────────────────
	effectiveLimits := &v1.ResourceLimits{
		CpuQuota:            cpuQuota,
		MemoryMaxBytes:      memMax,
		DiskMaxBytes:        diskMax,
		MaxDockerContainers: maxDockerContainers,
	}

	// Effective TTL was validated and resolved in Step 1a; `ttl` is used
	// below for the agent record and response ExpiresAt.

	// Build the mount command for the SELECTED driver and the Docker SSH
	// tunnel command once we know the user, home directory, and hostname.
	// MOUNT-006: the sshfs default produces the byte-identical legacy
	// string (sshfsMount keeps feeding SshfsMount/MountSpec.Command).
	host, _ := os.Hostname()
	if host == "" {
		host = "localhost"
	}
	sshfsMount, mountCmdErr := buildMountCommand(mountDriver, sshKeyPath, username, host, userHome, agentID)
	if mountCmdErr != nil {
		return nil, fail(StageValidate, fmt.Errorf("build %s mount command: %w", mountDriver.Name, mountCmdErr))
	}
	mountSpec := &v1.MountSpec{Driver: mountDriver.Name, Command: sshfsMount}
	// Build the SSH tunnel command that forwards a local TCP port to the
	// agent's remote Docker socket.  Port 2376 is the conventional Docker TLS
	// port; on the rare occasion two agents are tunnelled from the same client
	// the user can pick a different local port with `bunker tunnel <id> <port>`.
	dockerHostTunnel := fmt.Sprintf(
		"ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o IdentitiesOnly=yes -i %s -L 2376:%s %s@%s -N",
		sshKeyPath, dockerSockPath, username, host,
	)

	// Persist the assigned port range to the agent's home directory so tools
	// and tests can discover it without querying the tracker.
	bunkerMetaDir := filepath.Join(userHome, ".bunker")
	if err := os.MkdirAll(bunkerMetaDir, 0755); err != nil {
		m.logger.Warn("failed to create .bunker meta dir", "agent_id", agentID, "error", err)
	} else {
		portFile := filepath.Join(bunkerMetaDir, "ports")
		portContent := fmt.Sprintf("%d-%d\n", portStart, portEnd)
		if err := os.WriteFile(portFile, []byte(portContent), 0644); err != nil {
			m.logger.Warn("failed to write port range file", "agent_id", agentID, "error", err)
		}
		// DF-BUNKER-18: stamp THIS daemon's instance identity next to the
		// port metadata, inside the same directory the chown below covers.
		// A second daemon on the same host reads it and leaves the agent
		// alone — the only reliable discrimination when the two pools
		// overlap or this agent's port metadata is unreadable. Best
		// effort, like the port file: spawn's success criteria must not
		// change, and the pool line is recorded for operators only, never
		// consulted by the ownership decision.
		if err := m.writeOwnerMarker(bunkerMetaDir); err != nil {
			m.logger.Warn("failed to write owner marker file", "agent_id", agentID, "error", err)
		}
		if out, err := exec.CommandContext(ctx, "chown", "-R", username+":", bunkerMetaDir).CombinedOutput(); err != nil {
			m.logger.Warn("failed to chown .bunker meta dir", "agent_id", agentID, "error", err, "output", string(out))
		}
	}

	// ── Step 5d: Prove the SSH session works BEFORE reporting ready ──
	// INT-DEMO-002: spawn used to register Status="running" on the strength
	// of the authorized_keys/dockerd stages alone. The INT-DEMO-001 outage
	// had the daemon reporting a RUNNING agent while every SSH session was
	// denied by PAM (ssh exit 254). The probe runs the exec path's exact
	// ssh target/options (single-token `whoami`), is hard-bounded per
	// attempt and capped at three tries, and fails CLOSED: no registration,
	// no persist, no ready response — the standard rollback runs.
	//
	// INT-CI-082: the per-attempt budget scales with the number of probes in
	// flight (a section-8 4-way burst gets 40s instead of the flat 10s that
	// expired on bunker-mvp while systemd-logind was not answering its bus),
	// and every attempt's wall time is logged on BOTH outcomes so a timeout
	// is attributable without a hand investigation.
	m.enterSpawnStage(agentID, StageSessionProbe)
	probeReport, probeErr := probeAgentSession(ctx, agentID, username, sshKeyPath)
	if probeErr != nil {
		m.logger.Error("session probe failed; agent will not be reported ready",
			"agent_id", agentID,
			"stage", StageSessionProbe,
			"attempts", probeReport.Attempts,
			"attempt_latencies_ms", probeReport.LatencyMillis(),
			"per_attempt_budget_ms", probeReport.Budget.Milliseconds(),
			"concurrent_probes", probeReport.Concurrent,
			"session_denied", probeReport.Denied,
			"error", probeErr,
		)
		return nil, fail(StageSessionProbe, probeErr)
	}
	m.logger.Info("session probe succeeded",
		"agent_id", agentID,
		"stage", StageSessionProbe,
		"attempts", probeReport.Attempts,
		"attempt_latencies_ms", probeReport.LatencyMillis(),
		"per_attempt_budget_ms", probeReport.Budget.Milliseconds(),
		"concurrent_probes", probeReport.Concurrent,
	)

	rec := &resource.AgentRecord{
		AgentID:   agentID,
		Status:    "running",
		Limits:    effectiveLimits,
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(ttl),
		// SURF-020: stamp the persist marking onto the live record — the
		// reaper reads this, and the registry persists it across restarts.
		Persistent:        persist,
		PortRangeStart:    portStart,
		PortRangeEnd:      portEnd,
		SshPrivateKeyPath: sshKeyPath,
		SshfsMount:        sshfsMount,
		DockerHostTunnel:  dockerHostTunnel,
		Image:             imageRef,
		// DOGFOOD-017: record what the spawn's image actually carries so
		// `bunker info` can report tools-readiness without entering the
		// agent. Counted from the spec that was just built (a plain spawn
		// has no spec → 0, because no image exists to carry rg/gopls);
		// toolsd is delivered separately by the CLI and is never counted.
		SpawnImageToolCount: spawnImageToolCount(imageSpec),
		// MOUNT-006: the selected mount driver rides the record so `bunker
		// info`/ListAgents can report an explicit identity and the mount
		// path can dispatch per driver instead of assuming sshfs.
		MountDriver: mountDriver.Name,
		// GAP-116: the effective safety preset and the knob set the agent was
		// actually spawned under — the unit argv's properties, and the slice
		// drop-in's when it was written. `bunker info` reports these as-is.
		SafetyPreset: preset,
		// GAP-119: the reported unit set carries the sandbox properties too
		// when they were armed, so `bunker info` shows the boundary the agent
		// was actually spawned under (empty/off = exactly the pre-GAP-119 set).
		UnitProperties:   systemdKnobsToProto(reportedUnitKnobs),
		SliceProperties:  systemdKnobsToProto(sliceKnobs),
		SliceDropIn:      dropinContent,
		SliceDropInState: sliceDropInState(createdUserSlice),
		// NET-BUNKER-010 §5.2 (the reporting law): the resolved mode and the
		// boundary it ACTUALLY provides ride the record so `bunker
		// info`/`list`/GetAgent can show them. A bound that is not reported
		// is not a bound. "requested" and "provided" differ only when the
		// spawn failed — this record exists only on success, so requested ==
		// provided here by construction.
		NetworkMode:      networkMode,
		NetworkIsolation: networkIsolationForSummary(networkMode),
		// GAP-134: the egress policy the agent was ACTUALLY spawned under.
		// Enforced modes reached here only after Install succeeded, so the
		// stamp is truthful; open is stamped as open (an affirmative
		// "no egress enforcement" report, never an absence).
		EgressMode: egressPolicy.Mode,
	}
	m.enterSpawnStage(agentID, StageRegister)
	if err := m.tracker.Register(rec); err != nil {
		// This shouldn't happen (we checked capacity above), but handle gracefully
		m.logger.Error("tracker register failed", "agent_id", agentID, "error", err)
	}
	// FLEET-INFRA-1: the reservation now has its tracker owner — the
	// in-flight window is closed. Cleared on success here; every failure
	// path clears through rollback()/the alloc-error return.
	m.clearSpawnInFlight(agentID)

	// ── Step 3.5: Persist the spawn durably (GAP-070) ──────────────
	// The registry is what survives a daemon restart, so a spawn that
	// cannot be persisted must NOT report success: roll back the user, the
	// SSH key, the port range and the tracker slot, and fail loudly.
	if err := m.persistSpawn(rec); err != nil {
		m.logger.Error("persisting agent spawn failed, rolling back", "agent_id", agentID, "error", err)
		m.tracker.Unregister(agentID)
		rollback()
		rollbackDone = true // this path already rolled back; fail() must not roll back twice
		return nil, fail(StageRegister, fmt.Errorf("persist agent spawn: %w", err))
	}

	// ── Build response ─────────────────────────────────────────────
	// hostname is already determined above for SSHFS/tunnel commands.

	var publicURL string
	if m.tunnelMgr != nil && req.GetNetwork() != nil && req.GetNetwork().GetTrycloudflare() {
		url, err := m.tunnelMgr.Start(ctx, agentID, portStart)
		if err != nil {
			m.logger.Warn("tunnel start failed, continuing without public URL", "agent_id", agentID, "error", err)
		} else {
			publicURL = url
			rec.PublicURL = publicURL
		}
	}

	// ── Start tailscale if network mode requests it ─────────────
	var tailnetIP string
	if m.tailscaleMgr != nil && req.GetNetwork() != nil && req.GetNetwork().GetMode() == v1.NetworkConfig_MODE_TAILSCALE {
		ip, err := m.tailscaleMgr.Start(ctx, agentID)
		if err != nil {
			m.logger.Warn("tailscale start failed, continuing without tailnet IP", "agent_id", agentID, "error", err)
		} else {
			tailnetIP = ip
			rec.TailnetIP = tailnetIP
		}
	}

	// ── Step 3.6: Refresh persisted connection metadata (GAP-070) ──
	// The durability gate above ran before the tunnel/tailscale starts, so
	// the public URL and tailnet IP are upserted here. This second append is
	// best-effort: the agent is already durable, and a lost URL only means a
	// replayed record lacks it until the next spawn.
	if publicURL != "" || tailnetIP != "" {
		if err := m.persistSpawn(rec); err != nil {
			m.logger.Warn("refreshing persisted agent metadata failed", "agent_id", agentID, "error", err)
		}
	}

	resp := &v1.SpawnAgentResponse{
		AgentId:          agentID,
		DockerHostSsh:    fmt.Sprintf("DOCKER_HOST=ssh://%s@%s?path=/run/bunker/%s/docker.sock", username, host, agentID),
		DockerHostTunnel: dockerHostTunnel,
		SshfsMount:       sshfsMount,
		Limits:           effectiveLimits,
		PortRangeStart:   portStart,
		PortRangeEnd:     portEnd,
		ExpiresAt:        time.Now().Add(ttl).Format(time.RFC3339),
		PublicUrl:        publicURL,
		TailnetIp:        tailnetIP,
		Image:            imageRef,
		// MOUNT-006: explicit driver identity ALONGSIDE the legacy opaque
		// sshfs_mount string (which keeps its field number and semantics,
		// so a client that ignores mount_spec still mounts via sshfs).
		MountSpec: mountSpec,
	}
	// GAP-128: the wire response carries private key material ONLY when the
	// caller explicitly opted in via return_ssh_private_key. The key itself
	// stays persisted server-side (SshPrivateKeyPath above), so opt-in
	// callers and the GetAgentKey RPC both read the same secret.
	if req.GetReturnSshPrivateKey() {
		resp.SshPrivateKey = string(privKeyBytes)
	}

	m.logger.Info("agent spawned successfully", "agent_id", agentID)
	return resp, nil
}

// Destroy tears down an agent: stops the dockerd systemd user unit,
// removes the Linux user with -r, cleans up /run/bunker/<id>/.
// Returns a DestroyAgentResponse with status "destroyed", "not_found", or "error".
// countAgentContainers runs `docker ps -q` against the per-agent docker socket
// and returns the number of running containers. It is an error if the docker
// CLI cannot be reached, because enforcement requires a working daemon.
//
// INT-CI-049: on the self-hosted CI runner, a five-way concurrent spawn burst
// left the fresh rootless daemons and the count helpers contending for
// CPU/memory/pids, and the host's OOM/pid pressure SIGKILLed helpers mid-run —
// `docker ps: signal: killed (output: )` (CI runs 36378260696 and earlier on
// 6a0aee0). The pre-fix code ran exactly ONE helper on the caller's context
// and treated that transient helper death as a daemon verdict, failing 4/5
// spawns at stage container-cap.
//
// Now each attempt runs on its own FRESH, DETACHED, BOUNDED context:
//
//   - detached (context.WithoutCancel): the count is a step of the spawn, not
//     the caller's request; a caller that already gave up must not turn the
//     enforcement read into an instant no-op (same lesson as the rollback
//     budget in spawn_failure.go, INT-CI-005);
//   - bounded per attempt (containerCapAttemptTimeout): one hung helper cannot
//     run away with the whole retry budget;
//   - retried ONLY for transient deaths (killed by a signal, or its own
//     attempt context expired). A docker CLI that EXITS with a status is a
//     real daemon verdict (connection refused, missing socket) and is
//     reported immediately — retrying it would mask a broken daemon.
//
// Enforcement stays FAIL-CLOSED: when every attempt dies the error names the
// attempt budget and preserves the last death, so the spawn still fails at
// stage container-cap (StageContainerCap attribution unchanged at the call
// site) with an operator-actionable message.
//
// The function and the three budgets below are vars (not consts/func) purely
// as test seams, matching the rollbackBudget convention in spawn_failure.go;
// production never writes them.
var (
	countAgentContainers = func(ctx context.Context, dockerSockPath string) (uint32, error) {
		return countAgentContainersImpl(ctx, dockerSockPath)
	}

	// containerCapAttempts is the bounded retry budget for transient helper
	// deaths. A var purely as a test seam; production never writes it.
	containerCapAttempts = 3
	// containerCapAttemptTimeout bounds ONE `docker ps` invocation.
	containerCapAttemptTimeout = 20 * time.Second
	// containerCapAttemptWaitBase is the base backoff for exponential backoff
	// between transient-death retries (1s, 2s, 4s for attempts 2, 3, 4).
	containerCapAttemptWaitBase = 1 * time.Second
)

// isTransientHelperDeath reports whether err looks like the helper was killed
// from the outside (signal death) or its own attempt context expired — the
// two shapes worth retrying. An exec.ExitError that carries a normal exit
// status is a real daemon/CLI verdict and is never transient.
func isTransientHelperDeath(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		ws, ok := exitErr.Sys().(syscall.WaitStatus)
		return ok && ws.Signaled()
	}
	return false
}

func countAgentContainersImpl(ctx context.Context, dockerSockPath string) (uint32, error) {
	var lastErr error
	for attempt := 1; attempt <= containerCapAttempts; attempt++ {
		if attempt > 1 {
			// Exponential backoff: 1s, 2s, 4s
			backoff := containerCapAttemptWaitBase * time.Duration(1<<(attempt-2))
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				// The caller gave up between attempts; report the last
				// helper death instead of spinning out the backoff.
				return 0, fmt.Errorf("docker ps: %w (after %d attempts)", lastErr, attempt-1)
			}
		}
		// Fresh, detached, bounded context per attempt (see doc comment).
		attemptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), containerCapAttemptTimeout)
		cmd := exec.CommandContext(attemptCtx, "docker", "--host", "unix://"+dockerSockPath, "ps", "-q")
		out, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			lines := strings.Fields(string(out))
			return uint32(len(lines)), nil
		}
		lastErr = fmt.Errorf("docker ps: %w (output: %s)", err, strings.TrimSpace(string(out)))
		if !isTransientHelperDeath(err) {
			// A real daemon verdict: report it immediately, never retry.
			return 0, lastErr
		}
	}
	return 0, fmt.Errorf("%w (after %d attempts)", lastErr, containerCapAttempts)
}

// resetStaleDockerdUnit clears leftover state from a previous unit with the
// same name before systemd-run creates it:
//
//   - a loaded or failed transient unit makes `systemd-run --unit=` fail with
//     "already loaded", so the unit is stopped, disabled and reset;
//   - an orphaned dockerd process keeps the socket and the runtime dir busy, so
//     any surviving process is killed directly (systemctl --user targets the
//     wrong user manager for a systemd-run --system --uid unit).
//
// It is a named function (rather than four inline best-effort calls) so the
// sequence is covered by a regression test — losing it makes every re-spawn of
// a stale agent fail with "already loaded".
func resetStaleDockerdUnit(ctx context.Context, unitName, username string, logger *slog.Logger) {
	_ = exec.CommandContext(ctx, "systemctl", "stop", unitName).Run()
	_ = exec.CommandContext(ctx, "systemctl", "disable", unitName).Run()
	_ = exec.CommandContext(ctx, "systemctl", "reset-failed", unitName).Run()
	_ = stopDockerdDirect(ctx, username, unitName, logger)
}

// transientSystemdRunFailure reports whether err is the specific transient
// systemd-run unit-start timeout observed in CI run 47098896624: exit status 1
// whose combined output contains the exact phrase "Failed to start transient
// service unit: Connection timed out".
func transientSystemdRunFailure(err error, out []byte) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return false
	}
	return strings.Contains(string(out), "Failed to start transient service unit: Connection timed out")
}

// startRootlessDockerd runs `systemd-run --system --unit=<unitName> ...` and
// returns its combined output. Only the specific transient unit-start timeout
// is retried: before each retry leftover unit state is cleared with
// resetStaleDockerdUnit so a half-created transient unit cannot poison the
// next attempt.
func startRootlessDockerd(ctx context.Context, unitName, username string, systemdArgs, rootlessEnv []string, logger *slog.Logger) ([]byte, error) {
	const maxAttempts = 3
	var lastOut []byte
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		resetStaleDockerdUnit(ctx, unitName, username, logger)
		cmd := exec.CommandContext(ctx, "systemd-run", systemdArgs...)
		cmd.Env = append(os.Environ(), rootlessEnv...)
		out, err := cmd.CombinedOutput()
		lastOut = out
		lastErr = err
		if !transientSystemdRunFailure(err, out) {
			return out, err
		}
		if attempt < maxAttempts {
			logger.Warn("transient systemd-run unit-start timeout; retrying",
				"agent_unit", unitName, "attempt", attempt, "max", maxAttempts)
		}
	}
	return lastOut, lastErr
}

// stopDockerdDirect finds the dockerd process running under the given user
// and sends it SIGTERM, then SIGKILL after a grace period. This avoids the
// systemctl --user session mismatch because the dockerd was started via
// systemd-run --user under the agent's user session, not the root session.
func stopDockerdDirect(ctx context.Context, username, unitName string, logger *slog.Logger) error {
	// Try pgrep first: find dockerd processes owned by the agent user.
	cmd := exec.CommandContext(ctx, "pgrep", "-u", username, "-f", "dockerd")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("pgrep dockerd for user %s: %w (output: %s)", username, err, string(out))
	}
	pids := strings.Fields(string(out))
	if len(pids) == 0 {
		return fmt.Errorf("no dockerd process found for user %s", username)
	}

	for _, pidStr := range pids {
		pid := strings.TrimSpace(pidStr)
		if pid == "" {
			continue
		}
		logger.Info("sending SIGTERM to dockerd", "pid", pid, "user", username)
		if err := exec.CommandContext(ctx, "kill", "-TERM", pid).Run(); err != nil {
			logger.Warn("SIGTERM dockerd failed", "pid", pid, "error", err)
		}
	}

	// Wait up to 5s for processes to exit, then SIGKILL.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cmd = exec.CommandContext(ctx, "pgrep", "-u", username, "-f", "dockerd")
		out, err = cmd.CombinedOutput()
		if err != nil || len(strings.Fields(string(out))) == 0 {
			logger.Info("dockerd exited after SIGTERM", "user", username)
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}

	// SIGKILL remaining processes
	for _, pidStr := range pids {
		pid := strings.TrimSpace(pidStr)
		if pid == "" {
			continue
		}
		logger.Info("sending SIGKILL to dockerd", "pid", pid, "user", username)
		_ = exec.CommandContext(ctx, "kill", "-KILL", pid).Run()
	}
	return nil
}

// ── dockerd readiness budget (INT-CI-070) ──────────────────────────────────
//
// CI run 2026-10-14T12:40:27Z (the root-gated suite on main) failed
// TestConcurrency_SpawnFiveAgents at stage dockerd-start: five concurrent
// rootless dockerd starts contended for CPU, one unit was ACTIVE for 29s before
// its socket appeared, and the readiness wait granted every start the same flat
// 5s socket deadline — so the spawn failed, and tore its agent down, over a
// daemon that was coming up fine.
//
// The wait therefore grants a readiness budget that scales with the number of
// dockerd starts THIS PROCESS has in flight, because the burst is what stretches
// one unit's socket latency:
//
//	budget(n) = min(max(base, perStart × n), max)
//
// A lone start keeps the fast path (30s), five concurrent starts get 50s
// (comfortably past the 29s observed), and the hard cap (120s) keeps a wedged
// daemon — and any leaked wait — bounded. The budget is re-derived on every poll
// and LATCHED (it only ever grows), so a wait that began alone inherits the
// headroom of the peers that joined it a moment later, and a peer leaving never
// shortens a wait that is legitimately mid-burst.
//
// Fail-fast is preserved on the axis that matters for a genuinely broken
// daemon: a dockerd PROCESS that never appears at all (missing AppArmor profile,
// unmappable subuids, systemd refusing the unit) still fails the spawn after a
// short grace — 5s for a lone start, the legacy deadline — instead of burning
// the socket budget on a socket that can never come.
//
// Residuals, stated plainly: the in-flight count is per PROCESS, so concurrent
// starts in sibling test binaries on a loaded runner are not counted (the 30s
// base floor covers the 29s lag CI actually showed); and the wait still honors
// the CALLER's context, so an already-deadlined request caps the effective
// budget exactly as it did before INT-CI-070. A daemon that appears and then
// dies is bounded by the readiness budget rather than reported at the process
// grace: continuous presence is not re-asserted, because a single transient
// pgrep miss must never fail a living daemon.
//
// The budgets below are vars purely as test seams (the containerCapAttempts /
// lingerEnableAttempts convention); production never writes them.
var (
	// dockerdReadyBudgetBase is the total readiness budget for a LONE dockerd
	// start: the floor a single slow-but-alive daemon is granted before the
	// spawn gives up. 30s replaces the flat 5s socket deadline that made
	// INT-CI-070 flake.
	dockerdReadyBudgetBase = 30 * time.Second
	// dockerdReadyBudgetPerStart is the budget share each concurrent dockerd
	// start contributes: five concurrent starts grant 50s, past the 29s socket
	// lag CI observed.
	dockerdReadyBudgetPerStart = 10 * time.Second
	// dockerdReadyBudgetMax is the HARD CAP on the readiness budget: no wait
	// can hold a spawn open longer than this, however many starts are in
	// flight.
	dockerdReadyBudgetMax = 120 * time.Second
	// dockerdReadyProcessGraceBase is the fail-fast window for the dockerd
	// PROCESS. No dockerd process seen within it means the unit itself is
	// broken, so the spawn fails immediately instead of waiting out the socket
	// budget. 5s is the legacy deadline: a lone broken start still reports
	// exactly as fast as it did before INT-CI-070.
	dockerdReadyProcessGraceBase = 5 * time.Second
	// dockerdReadyProcessGracePerStart is the process-grace share added per
	// concurrent start — systemd forks N daemons under contention, so the
	// process itself can be slower to appear in a burst.
	dockerdReadyProcessGracePerStart = 2 * time.Second
	// dockerdReadyPollInterval is the readiness poll cadence (the legacy
	// 200ms). Var so tests need not sleep in real time.
	dockerdReadyPollInterval = 200 * time.Millisecond
	// dockerdUnitDiagnosticsTimeout bounds the best-effort systemctl/journalctl
	// attribution on the failure paths. It is DETACHED from the caller's
	// context (context.WithoutCancel), so attribution still works when the
	// caller already gave up, and bounded, so a wedged systemctl can never
	// extend a failure report. Var as a test seam.
	dockerdUnitDiagnosticsTimeout = 5 * time.Second
)

// dockerdReadyWaitsInFlight counts the dockerd readiness waits this process
// currently has in flight — the contention signal dockerdReadyBudget scales
// with (INT-CI-070).
var dockerdReadyWaitsInFlight int32

// dockerdReadyWaitEntered registers one in-flight readiness wait and returns the
// count including it.
func dockerdReadyWaitEntered() int { return int(atomic.AddInt32(&dockerdReadyWaitsInFlight, 1)) }

// dockerdReadyWaitLeft deregisters a readiness wait.
func dockerdReadyWaitLeft() { atomic.AddInt32(&dockerdReadyWaitsInFlight, -1) }

// dockerdReadyWaitsActive reports how many readiness waits are in flight right
// now.
func dockerdReadyWaitsActive() int { return int(atomic.LoadInt32(&dockerdReadyWaitsInFlight)) }

// dockerdReadyBudget is the total readiness budget for a wait that observes
// inFlight concurrent dockerd starts:
// min(max(base, perStart × inFlight), max) — see the INT-CI-070 block above.
func dockerdReadyBudget(inFlight int) time.Duration {
	if inFlight < 1 {
		inFlight = 1
	}
	budget := dockerdReadyBudgetBase
	if scaled := time.Duration(inFlight) * dockerdReadyBudgetPerStart; scaled > budget {
		budget = scaled
	}
	if budget > dockerdReadyBudgetMax {
		budget = dockerdReadyBudgetMax
	}
	return budget
}

// dockerdReadyProcessGrace is the fail-fast window for the dockerd process
// itself under inFlight concurrent starts. It never exceeds the readiness
// budget it is carved out of.
func dockerdReadyProcessGrace(inFlight int) time.Duration {
	if inFlight < 1 {
		inFlight = 1
	}
	grace := dockerdReadyProcessGraceBase + time.Duration(inFlight-1)*dockerdReadyProcessGracePerStart
	if budget := dockerdReadyBudget(inFlight); grace > budget {
		grace = budget
	}
	return grace
}

// dockerdUnreadyError renders a readiness failure so an operator can tell "the
// daemon is slow under a burst" from "the daemon never came up" without opening
// the CI log: it names the user, the systemd UNIT, the socket that was looked
// for, the cause, how long the wait actually spent, the budget it was granted
// and how many dockerd starts were in flight.
func dockerdUnreadyError(username, unitName, dockerSockPath, cause string, elapsed, budget time.Duration, concurrent int) error {
	return fmt.Errorf("dockerd did not start for user %s (unit %s, socket %s): %s; elapsed %s (readiness budget %s, %d concurrent dockerd start(s))",
		username, unitName, dockerSockPath, cause,
		elapsed.Round(time.Millisecond), budget.Round(time.Millisecond), concurrent)
}

// dockerdUnitDiagnostics captures the systemd unit status and the recent journal
// for one unit, so a failed readiness wait reports WHY the daemon is not up
// rather than only that it is not. Best-effort: the outputs are diagnostic text,
// the whole capture runs on its own detached, bounded context (see
// dockerdUnitDiagnosticsTimeout), and nothing here can fail the caller.
func dockerdUnitDiagnostics(ctx context.Context, unitName string) (status, journal string) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dockerdUnitDiagnosticsTimeout)
	defer cancel()
	statusOut, _ := exec.CommandContext(dctx, "systemctl", "status", unitName, "--no-pager", "-l", "-n", "20").CombinedOutput()
	journalOut, _ := exec.CommandContext(dctx, "journalctl", "-u", unitName, "--no-pager", "-n", "20").CombinedOutput()
	return string(statusOut), string(journalOut)
}

// waitForDockerd polls for a dockerd process owned by the agent user and for the
// Docker socket to exist. It also captures systemd unit status on failure so
// callers get actionable error messages instead of "spawn succeeded".
//
// The readiness budget scales with the number of concurrent dockerd starts this
// process has in flight, and a dockerd process that never appears fails fast —
// see the INT-CI-070 block above for both rules and their bounds.
func waitForDockerd(ctx context.Context, username, dockerSockPath, actualDockerSockPath, unitName string, logger *slog.Logger) error {
	started := time.Now()
	// This wait IS one of the dockerd starts in flight; that count is the
	// contention signal the budget scales with.
	concurrent := dockerdReadyWaitEntered()
	defer dockerdReadyWaitLeft()

	budget := dockerdReadyBudget(concurrent)
	deadline := started.Add(budget)
	processGrace := dockerdReadyProcessGrace(concurrent)
	processDeadline := started.Add(processGrace)
	processSeen := false
	lastRunning := false

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		// Peers that joined after this wait began stretch the budget: the
		// burst, not this single start, is what delays the socket. Both
		// deadlines LATCH (they only ever grow), so losing a peer never
		// shortens a wait that is legitimately mid-burst.
		if active := dockerdReadyWaitsActive(); active > concurrent {
			concurrent = active
			budget = dockerdReadyBudget(active)
			if d := started.Add(budget); d.After(deadline) {
				deadline = d
			}
			if d := started.Add(dockerdReadyProcessGrace(active)); d.After(processDeadline) {
				processDeadline = d
			}
		}

		// Check for a dockerd process owned by this user.
		running, _ := dockerdProcessChecker(ctx, username)
		lastRunning = running
		switch {
		case running:
			processSeen = true
			// Process is up; now wait for the socket to appear. Rootless dockerd
			// may create the socket at the configured Bunker path or under the
			// systemd user runtime directory (/run/user/<uid>). When the real
			// socket is under /run/user/<uid>, create a symlink from the Bunker
			// path so authorized_keys, .profile, and docker tunnels keep working.
			if _, statErr := os.Stat(dockerSockPath); statErr == nil {
				logger.Info("dockerd ready", "user", username, "sock", dockerSockPath, "elapsed", time.Since(started).Round(time.Millisecond))
				return nil
			}
			if _, statErr := os.Stat(actualDockerSockPath); statErr == nil {
				if err := os.Remove(dockerSockPath); err != nil && !os.IsNotExist(err) {
					logger.Warn("failed to remove stale socket path before symlink", "path", dockerSockPath, "error", err)
				}
				if err := os.Symlink(actualDockerSockPath, dockerSockPath); err != nil {
					logger.Error("dockerd socket under /run/user but symlink failed", "expected", dockerSockPath, "actual", actualDockerSockPath, "error", err)
					return fmt.Errorf("dockerd socket at %s but could not symlink to %s: %w", actualDockerSockPath, dockerSockPath, err)
				}
				logger.Info("dockerd ready", "user", username, "expected_sock", dockerSockPath, "actual_sock", actualDockerSockPath, "elapsed", time.Since(started).Round(time.Millisecond))
				return nil
			}
		case !processSeen && !time.Now().Before(processDeadline):
			// FAIL FAST: the unit produced no dockerd process at all — the
			// broken-unit shapes (missing AppArmor profile, unmappable subuids,
			// systemd refusing the unit). No socket can appear for a daemon that
			// is not running, so burning the readiness budget here would only
			// delay the report.
			elapsed := time.Since(started)
			// The grace reported is the one actually in force: a peer that
			// joined mid-wait may have extended it (see the latch above).
			grace := processDeadline.Sub(started)
			cause := fmt.Sprintf("no dockerd process appeared within the %s process grace", grace.Round(time.Millisecond))
			statusOut, journalOut := dockerdUnitDiagnostics(ctx, unitName)
			logger.Error("dockerd process never appeared for the unit",
				"user", username,
				"unit", unitName,
				"sock", dockerSockPath,
				"elapsed", elapsed.Round(time.Millisecond),
				"process_grace", grace.Round(time.Millisecond),
				"systemctl_status", statusOut,
				"journal", journalOut,
			)
			return dockerdUnreadyError(username, unitName, dockerSockPath, cause, elapsed, budget, concurrent)
		}

		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(dockerdReadyPollInterval):
		}
	}

	// Deadline exceeded — capture unit status and recent journal output for
	// diagnostics.
	elapsed := time.Since(started)
	cause := "no dockerd process was running at the end of the wait"
	if lastRunning {
		cause = fmt.Sprintf("dockerd process is running but no socket appeared at %s", dockerSockPath)
	}
	statusOut, journalOut := dockerdUnitDiagnostics(ctx, unitName)
	logger.Error("dockerd did not start within deadline",
		"user", username,
		"unit", unitName,
		"sock", dockerSockPath,
		"elapsed", elapsed.Round(time.Millisecond),
		"readiness_budget", budget.Round(time.Millisecond),
		"concurrent_starts", concurrent,
		"systemctl_status", statusOut,
		"journal", journalOut,
	)
	return dockerdUnreadyError(username, unitName, dockerSockPath, cause, elapsed, budget, concurrent)
}

// dockerdProcessChecker abstracts the pgrep check so tests can substitute a
// fake process table without requiring a real dockerd process.
var dockerdProcessChecker = func(ctx context.Context, username string) (bool, error) {
	out, err := exec.CommandContext(ctx, "pgrep", "-u", username, "-f", "dockerd").CombinedOutput()
	if err != nil {
		return false, nil // pgrep exits non-zero when no process matches
	}
	return len(strings.Fields(string(out))) > 0, nil
}

// applyUserSliceLimits creates a systemd drop-in for user.slice/user-<uid>.slice
// so that *all* processes owned by the agent user inherit the configured cgroup
// limits — not just the dockerd unit.  The drop-in is written to
// /etc/systemd/system/user-<UID>.slice.d/50-bunker.conf.
//
// GAP-116: the property block is table-driven and the written content is
// returned so the spawn can stamp it on the agent record for `bunker info`
// effective-set reporting.
//
// GAP-117: sliceKnobs is the resolved tier's knob set — the SAME resolution
// the unit argv consumed (KnobsForPreset at the spawn site), so both
// enforcement points answer to one tier table. A nil/empty sliceKnobs falls
// back to the direct derivation (identical values/order/conditional), which
// keeps standalone callers byte-identical; the spawn site always passes the
// tier-resolved set.
func applyUserSliceLimits(ctx context.Context, u *user.User, cpuQuota float64, memMax, diskMax, maxProcs, maxFiles uint64, sliceKnobs []SystemdKnob, logger *slog.Logger) (string, error) {
	sliceName := fmt.Sprintf("user-%s.slice", u.Uid)
	dropinDir := userSliceDropinDir(u.Uid)
	if err := os.MkdirAll(dropinDir, 0755); err != nil {
		// INT-CI-37: the whole write leg is degradable — mark it.
		return "", fmt.Errorf("%w: mkdir %s: %v", errSliceApplyWrite, dropinDir, err)
	}

	if len(sliceKnobs) == 0 {
		sliceKnobs = sliceKnobsFor(cpuQuota, memMax, diskMax, maxProcs, maxFiles)
	}
	var parts []string
	parts = append(parts, "[Slice]")
	for _, k := range sliceKnobs {
		parts = append(parts, k.Name+"="+k.Value)
	}
	content := strings.Join(parts, "\n") + "\n"

	confPath := filepath.Join(dropinDir, "50-bunker.conf")
	if err := os.WriteFile(confPath, []byte(content), 0644); err != nil {
		// INT-CI-37: the write is the DEGRADABLE leg — wrap it in the
		// errSliceApplyWrite sentinel so the caller (the ordered gate) can
		// tell a failed write apart from a failed landing check.
		//
		// PERF-024 (AC3): the mkdir above may have just created the drop-in
		// directory, and a failed write leaves it behind as an EMPTY
		// /etc/systemd/system/user-<uid>.slice.d residue (measured live on
		// bunker-mvp 2026-11-22/23). os.Remove only succeeds on an empty
		// directory, so a dir that held other content is never touched and
		// the cleanup cannot widen into someone else's state.
		if rmErr := os.Remove(dropinDir); rmErr == nil {
			logger.Info("removed empty drop-in directory after a failed write", "dir", dropinDir)
		}
		return "", fmt.Errorf("%w: write %s: %v", errSliceApplyWrite, confPath, err)
	}
	logger.Info("wrote user slice drop-in", "slice", sliceName, "path", confPath)

	// Reload systemd so the slice picks up the new limits immediately.
	// INT-CI-37: this runs through the sliceApplySystemctl seam and MUST
	// complete before the caller's landing check reads the cgroup — the
	// check only ever verifies what the drop-in systemd has consumed.
	// PERF-022: the reload's wall time is part of the slice-limits phase
	// table — log it, or a slow reload is just another unattributable gap.
	//
	// PERF-024 (AC3): the failure return carries the CONTENT, not "". The
	// conf file is on disk at this point no matter how the reload ends, and
	// the caller uses a non-empty return to arm the rollback's slice cleanup
	// — returning "" here used to strand the written drop-in behind a
	// degradable path whose spawn later failed at another stage.
	reloadStarted := time.Now()
	if out, err := sliceApplySystemctl(ctx, "systemctl", "daemon-reload"); err != nil {
		return content, fmt.Errorf("%w: daemon-reload: %v (output: %s)", errSliceApplyWrite, err, string(out))
	}
	logger.Info("user slice daemon-reload complete",
		"slice", sliceName, "elapsed_ms", time.Since(reloadStarted).Milliseconds())

	// BUNKER-001: systemd-257 hosts — daemon-reload does not materialize slice
	// cgroup attrs for an already-active slice; `set-property` does
	// (live-proven 2026-12-06, bunker-las-03, systemd 257.13). Runtime-apply
	// the SAME knob pairs the drop-in was built from. This leg is
	// BEST-EFFORT: on systemd-255 hosts the reload path already converges, so
	// a set-property failure must not regress them — the landing check
	// (verifyContainmentLandingConverged) remains the single loud gate that
	// decides spawn success. PERF-022: the leg's wall time is attributable
	// from the phase table like the reload's.
	// BUNKER-001 rework-1: one set-property call PER knob pair. systemd's
	// set-property assignment parser rejects the range form of Limit*
	// ("soft:hard" — live-instrumented on bunker-las-03: the atomic single
	// call failed on `Unknown assignment: LimitNOFILE=65536:65536` and the
	// whole list, MemorySwapMax/MemoryHigh included, was never applied).
	// Keep the BEST-EFFORT semantics: a pair whose set-property rejects is a
	// warning naming the pair, and the remaining pairs still run — the
	// landing check (verifyContainmentLandingConverged) remains the single
	// loud gate that decides spawn success. PERF-022: the leg's wall time is
	// attributable from one phase-table line covering the whole leg.
	setpropStarted := time.Now()
	for _, k := range sliceKnobs {
		pair := k.Name + "=" + k.Value
		if out, err := sliceApplySystemctl(ctx, "systemctl", "set-property", sliceName, pair); err != nil {
			logger.Warn("user slice set-property runtime apply failed (degradable)",
				"slice", sliceName,
				"knob", pair,
				"error", err,
				"output_tail", tailBytes(out))
			continue
		}
	}
	logger.Info("user slice set-property runtime apply complete",
		"slice", sliceName, "elapsed_ms", time.Since(setpropStarted).Milliseconds())
	return content, nil
}

// tailBytes is the stderr-tail helper the best-effort legs log with: cgroup
// failures only matter at the end of systemctl's output, and a full dump in a
// warning line would bury the phase table. Last 256 bytes are enough.
func tailBytes(b []byte) string {
	const tailLen = 256
	s := strings.TrimRight(string(b), "\n")
	if len(s) <= tailLen {
		return s
	}
	return "…" + s[len(s)-tailLen:]
}

// writeOwnerMarker stamps this daemon's restart-stable instance identity into
// the agent's metadata directory (DF-BUNKER-18), next to `.bunker/ports`:
//
//	<daemon-instance-id>\n<pool-start>-<pool-end>\n
//
// Reconciliation reads it back and treats an orphan carrying a DIFFERENT id as
// foreign — which is the only way a second daemon on the same host can tell
// its own agents apart when the two port pools overlap or the port metadata is
// unreadable. The pool line is informational (operator diagnostics); it never
// takes part in the ownership decision.
//
// No file is written when this daemon has no identity (the identity file could
// not be created or read): an absent marker degrades to the documented legacy
// handling instead of fabricating ownership this daemon cannot honour. The
// caller treats an error as a warning, exactly like the port file — the marker
// must never change spawn's success criteria.
func (m *AgentManager) writeOwnerMarker(metaDir string) error {
	if m.instanceID == "" {
		return nil
	}
	content := fmt.Sprintf("%s\n%s\n", m.instanceID, m.poolFingerprint())
	return os.WriteFile(filepath.Join(metaDir, ownerMarkerFilename), []byte(content), 0644)
}

// Package agent manages agent lifecycle: create users, generate SSH keys, start dockerd.
package agent

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"os/user"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"

	"github.com/deployBunker/bunker/internal/config"
	"github.com/deployBunker/bunker/internal/egress"
	"github.com/deployBunker/bunker/internal/hostsetup"
	"github.com/deployBunker/bunker/internal/imagespec"
	"github.com/deployBunker/bunker/internal/registry"
	"github.com/deployBunker/bunker/internal/resource"
	"github.com/deployBunker/bunker/internal/tailscale"
	"github.com/deployBunker/bunker/internal/tunnel"
)

// validAgentID matches agent IDs: lowercase, digits, hyphens, 1-63 chars.
var validAgentID = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)

// AgentManager handles the agent spawn lifecycle.
type AgentManager struct {
	cfg          *config.Config
	logger       *slog.Logger
	tracker      *resource.Tracker
	portAlloc    *resource.PortAllocator
	tunnelMgr    *tunnel.TunnelManager
	tailscaleMgr *tailscale.TailscaleManager
	ttlStop      chan struct{}
	// imageBuilder is the GAP-064 rootless image-spec builder/cache. Nil in
	// tests that construct AgentManager directly; nil disables customization.
	imageBuilder *imagespec.Builder

	// registry is the GAP-070 durable lifecycle store (append-only JSONL,
	// replayed at startup). Nil when the feature is disabled or the store
	// could not be opened — registryErr then explains why, and the daemon
	// refuses to serve in that case (a daemon that cannot persist agent
	// state must not report durable spawn success).
	registry    *registry.Store
	registryErr error

	// instanceID is this daemon's persisted, restart-stable identity
	// (DF-BUNKER-18), resolved once by NewAgentManager from
	// <base_data_dir>/instance. Spawn stamps it into every agent's
	// `.bunker/owner` marker; reconciliation treats an orphan carrying a
	// DIFFERENT id as foreign and never adopts or destroys it — which is
	// what makes two daemons with OVERLAPPING port pools safe on one host.
	// Empty when the identity could not be created or read: the ownership
	// check is then disabled and every marker is treated as absent (the
	// legacy marker-free behaviour).
	instanceID string

	// Seams (production values set in NewAgentManager; tests inject fakes).
	// listSystemAgents enumerates managed agents present on the host.
	listSystemAgents func() ([]SystemAgent, error)
	// destroyAgent is the reconciliation destroy path (defaults to Destroy).
	destroyAgent func(ctx context.Context, agentID string, force bool) (*v1.DestroyAgentResponse, error)
	// hostRunner is the GAP-075 host-provisioning command seam (mount,
	// usermod, chown, …). Nil in production (real commands); tests inject a
	// fake so spawn/destroy can be exercised without touching host state.
	hostRunner hostsetup.Runner

	// applyAdoptedSliceLimits is the DF-BUNKER-53 reconciliation seam for the
	// user-slice knob stage: it applies the SAME drop-in + daemon-reload a
	// fresh spawn performs (applyUserSliceLimitsAndVerify) for an ADOPTED
	// agent, with the agent's persisted limits. Nil in production (the real
	// stage runs); tests inject a recorder so adoption is exercisable without
	// touching a host slice. A nil seam is the documented degradation: the
	// stage is skipped, never a panic.
	applyAdoptedSliceLimits func(ctx context.Context, u *user.User, cpuQuota float64, memMax, diskMax, maxProcs, maxFiles uint64, sliceKnobs []SystemdKnob, want containmentResolved) (string, error)
	// runAdoptedDockerUnit is the matching per-agent docker-unit seam: it
	// creates the bunker-docker-<agentID> transient unit with the resolved
	// limit properties (the systemd-run a fresh spawn performs). Nil in
	// production; a nil seam skips the stage like the slice seam above.
	runAdoptedDockerUnit func(ctx context.Context, unitName, uid, gid string, unitKnobs []SystemdKnob) error

	// lingerUsers memoises the linger plane's user-existence classifications
	// for residueLingerCacheTTL (PERF-007): ServerInfo serves ResidueInventory
	// on every call and the uncached per-entry getpwnam_r measured ~230ms per
	// call at 724 linger entries. Nil (hand-built test managers) disables the
	// cache — the exact pre-PERF-007 uncached classification; NewAgentManager
	// wires the production cache.
	lingerUsers *lingerUserCache

	// reconcileDone is closed once Reconcile has run (or been given up on).
	// The TTL reaper waits for it so it can never destroy an agent before
	// the registry has been replayed and reconciled against system state.
	reconcileDone chan struct{}
	reconcileOnce sync.Once

	// DF-BUNKER-63 method-shaped seams: the gate and the reaper need the
	// manager's registry/logger, which package function seams cannot carry.
	// Production values are set in NewAgentManager; tests may swap them to
	// record or stub. They are nil-safe by construction (production methods
	// are always wired here), but hand-built test managers (struct literals
	// in coverage tests) leave them nil, so every call site nil-guards.
	// recordDestroyRefusalFn folds a destroy refusal into the durable
	// registry record (live_processes / home_retained) and marks the
	// tracker status.
	recordDestroyRefusalFn func(agentID, status string, cause error)
	// forceKillUserProcessesFn is the destroy --force kill escalation
	// (SIGTERM, wait, SIGKILL, kill list logged).
	forceKillUserProcessesFn func(username string, uid uint32, procs []userProcess)

	// egressMgr is the GAP-134 per-agent egress policy manager (the
	// Executor seam lives inside it). Production: NewAgentManager wires a
	// real-command manager. Nil (hand-built test managers) disables the
	// egress lifecycle — which is exactly OPEN-mode behavior, the declared
	// safe default: install/destroy/sweep all no-op through the nil guards.
	egressMgr *egress.Manager

	// spawnInFlight (FLEET-INFRA-1) holds agent ids between the spawn's
	// port-range allocation (step 1.6) and its tracker registration (step
	// 3): a window of tens of seconds (rootless dockerd boot, session
	// probe) during which the reservation has NO tracker record — the drift
	// sweep's leak signature. Without this guard the minute tick released a
	// mid-spawn agent's range and the next spawn could receive the same
	// ports (live-caught on bunker-mvp AC-2: fi1-cy-7 released at
	// 06:03:52 while still in its session-probe stage). Guarded ids are
	// skipped by every sweep call site through the exists oracle.
	spawnInFlight sync.Map // agentID -> struct{}

	// spawnProgress (DOGFOOD-015) holds the stage each in-flight spawn is
	// executing: agentID -> *spawnProgressEntry. It exists so a client waiting
	// on a minutes-long spawn can READ what the daemon is doing (the read-only
	// GetSpawnProgress RPC), instead of inferring progress from silence. Marks
	// are cleared on every spawn exit path — see spawn_progress.go.
	spawnProgress sync.Map

	spawnOK                atomic.Uint64
	spawnError             atomic.Uint64
	destroyOK              atomic.Uint64
	destroyRefused         atomic.Uint64
	destroyError           atomic.Uint64
	destroyArchived        atomic.Uint64
	destroySkippedArchive  atomic.Uint64
	refusedLiveProcesses   atomic.Uint64
	refusedHomeRetained    atomic.Uint64
	refusedUserdelFailed   atomic.Uint64
	archiveFailuresArchive atomic.Uint64
	archiveFailuresPrune   atomic.Uint64
	archiveFailuresVerify  atomic.Uint64
	portpoolDriftReleased  atomic.Uint64
}

// NewAgentManager creates a new AgentManager.
func NewAgentManager(cfg *config.Config, logger *slog.Logger, tracker *resource.Tracker, tunnelMgr *tunnel.TunnelManager, tailscaleMgr *tailscale.TailscaleManager) *AgentManager {
	pa, err := resource.NewPortAllocator(
		cfg.Agent.PortRangeStart,
		cfg.Agent.PortRangeEnd,
		cfg.Agent.PortRangePerAgent,
	)
	if err != nil {
		logger.Warn("port allocator disabled — invalid port range config",
			"start", cfg.Agent.PortRangeStart,
			"end", cfg.Agent.PortRangeEnd,
			"per_agent", cfg.Agent.PortRangePerAgent,
			"error", err,
		)
		// Port allocator is nil when disabled; spawn will use the full range as fallback.
	}
	am := &AgentManager{
		cfg: cfg, logger: logger, tracker: tracker, portAlloc: pa,
		tunnelMgr: tunnelMgr, tailscaleMgr: tailscaleMgr,
		ttlStop:       make(chan struct{}),
		reconcileDone: make(chan struct{}),
		// PERF-007: the production linger-plane user-existence cache (see
		// lingerUserCache). Tests that build AgentManager literals leave it
		// nil and get the uncached pre-PERF-007 classification.
		lingerUsers: &lingerUserCache{},
	}
	am.listSystemAgents = defaultListSystemAgents
	// GAP-134: the per-agent egress policy manager (real commands, system
	// resolver). The Executor seam inside it is what keeps every firewall
	// claim testable; the nil-egressMgr degradation for hand-built test
	// managers is open-mode behavior by construction.
	am.egressMgr = egress.NewManager()
	// DF-BUNKER-81: Destroy grew a variadic option list (the per-request
	// archive opt-out). The reconciliation seam keeps its 3-argument shape —
	// orphan cleanup has no operator to take an option from, so it runs under
	// the configured policy — and adapts through this closure.
	am.destroyAgent = func(ctx context.Context, agentID string, force bool) (*v1.DestroyAgentResponse, error) {
		return am.Destroy(ctx, agentID, force)
	}
	// DF-BUNKER-63: wire the destroy-gate refusal recorder and the --force
	// kill escalation. The gate dereferences these through the receiver (m),
	// so every NewAgentManager-built manager has them.
	am.recordDestroyRefusalFn = am.recordDestroyRefusal
	am.forceKillUserProcessesFn = func(username string, uid uint32, procs []userProcess) {
		am.killUserProcessesForce(context.Background(), username, uid, procs)
	}
	// DF-BUNKER-53: adoption applies the same host isolation a fresh spawn
	// does. The production seams route to the real spawn-time stages (the
	// slice drop-in + daemon-reload + containment landing check, and the
	// bunker-docker-<id> systemd-run unit); tests inject fakes here.
	am.applyAdoptedSliceLimits = am.applyUserSliceLimitsAndVerify
	am.runAdoptedDockerUnit = am.runSystemdRunDockerUnit
	// DF-BUNKER-18: resolve this daemon's restart-stable instance identity
	// BEFORE any agent can be spawned or reconciled. A failure here is never
	// fatal and never fails closed: the identity stays empty, which disables
	// the ownership check and leaves the legacy behaviour in place.
	if id, err := loadOrCreateDaemonInstanceID(cfg.Agent.BaseDataDir, logger); err != nil {
		logger.Warn("daemon instance identity unavailable — agent ownership markers disabled",
			"base_data_dir", cfg.Agent.BaseDataDir,
			"error", err,
		)
	} else {
		am.instanceID = id
		logger.Info("daemon instance identity", "instance_id", id)
	}
	am.imageBuilder = imagespec.NewBuilder(nil, &imagespec.CacheOptions{
		Dir:          cfg.Agent.ImageSpec.CacheDir,
		BuildTimeout: cfg.Agent.ImageSpec.BuildTimeout,
		Disabled:     !cfg.Agent.ImageSpec.Enabled,
	})
	// GAP-070: replay the durable registry BEFORE the TTL reaper starts, so
	// no agent can be reaped out of a half-restored registry.
	am.openRegistry()
	am.startTTLReaper()
	// GAP-134: start the egress stale-chain sweeper (requirement 2). It
	// waits for reconciliation like the reaper and rides the same stop
	// channel, so daemon shutdown ends both loops.
	am.startEgressSweeper()
	return am
}

// openRegistry opens and replays the durable agent registry when enabled.
// A failure is recorded in registryErr rather than panicking: callers that
// serve traffic must check RegistryError() (server.Run does) while tests and
// the CLI can keep working with an in-memory-only manager.
func (m *AgentManager) openRegistry() {
	if !m.cfg.Agent.Registry.Enabled {
		m.logger.Info("agent registry disabled — agent state will not survive a restart")
		return
	}
	m.cfg.Agent.Registry.Defaults()
	s, err := registry.Open(registry.Options{
		Path:       m.cfg.Agent.Registry.Path,
		MaxBytes:   m.cfg.Agent.Registry.MaxBytes,
		MaxBackups: m.cfg.Agent.Registry.MaxBackups,
		KnownIDCap: m.cfg.Agent.Registry.KnownIDCap,
		Logger:     m.logger,
	})
	if err != nil {
		m.registryErr = err
		m.logger.Error("agent registry unavailable", "path", m.cfg.Agent.Registry.Path, "error", err)
		return
	}
	m.registry = s
	rep := s.Report()
	m.logger.Info("agent registry replayed",
		"path", s.Path(),
		"files", rep.Files,
		"events", rep.Events,
		"live", rep.Live,
		"known", rep.Known,
		"malformed", rep.Malformed,
		"partial_tail", rep.PartialTail,
		// REV-BUNKER-P1-PATCH: say whether this boot FABRICATED the durable
		// state, because the replayed live count means different things in
		// each case: "the durable state says zero agents" vs "there is no
		// durable state". The sweep guard refuses on the second, and an
		// operator reading this line can see which one they are in before
		// asking why a sweep was refused.
		"created_this_boot", s.CreatedThisBoot(),
	)
}

// RegistryError reports why the durable registry is unavailable, or nil when
// persistence is either active or explicitly disabled by configuration.
func (m *AgentManager) RegistryError() error { return m.registryErr }

// Stop signals the TTL reaper goroutine to exit. It should be called before
// discarding the AgentManager.
func (m *AgentManager) Stop() {
	close(m.ttlStop)
}

// Heartbeat extends an agent's TTL (never shrinking it) and persists the
// extension in the durable registry. Callers (the server's heartbeat RPCs)
// route through here instead of mutating the tracker directly so the durable
// log sees every lifecycle change.
func (m *AgentManager) Heartbeat(agentID string, ttl time.Duration) (*resource.AgentRecord, error) {
	rec := m.tracker.Get(agentID)
	if rec == nil {
		return nil, fmt.Errorf("agent %q not found", agentID)
	}
	if candidate := time.Now().Add(ttl); candidate.After(rec.ExpiresAt) {
		rec.ExpiresAt = candidate
	}
	// A heartbeat is best-effort durable state: failing to append it must
	// never fail the RPC (the in-memory TTL extension already happened and
	// the next heartbeat will retry the write).
	if err := m.persistHeartbeat(agentID, rec.ExpiresAt, rec.Status); err != nil {
		m.logger.Warn("registry heartbeat append failed", "agent_id", agentID, "error", err)
	}
	return rec, nil
}

// persistSpawn durably records a newly spawned agent. When the registry is
// enabled but the write fails, the caller MUST roll the spawn back — a spawn
// that is not persisted would be forgotten by the next replay.
func (m *AgentManager) persistSpawn(rec *resource.AgentRecord) error {
	if m.registry == nil {
		return nil
	}
	if err := m.registry.AppendSpawn(recordToRegistry(rec)); err != nil {
		return fmt.Errorf("persist agent registry spawn: %w", err)
	}
	return nil
}

// spawnImageToolCount derives the tools-readiness datum recorded at spawn
// (DOGFOOD-017): how many of the delivered set's REGISTRY tools (rg via apt
// ripgrep, gopls via go) the spawn's image spec installs.
//
// A nil spec is the plain-spawn case: no image is built, so the recorded count
// is 0 — that is a DECIDED zero (this daemon knows the image carries no
// registry tool), not an unknown. Unknown exists only for records written
// before the field did. toolsd is deliberately not counted: it is delivered by
// the CLI after spawn (or never), never by the image.
func spawnImageToolCount(spec *imagespec.Spec) *uint32 {
	n := uint32(imagespec.DeliveredSetToolCount(spec))
	return &n
}

// persistDestroy durably records that an agent is gone. Failures are
// surfaced to the caller, which keeps the cleanup result honest: resources
// are released either way, but the error is reported in the log.
func (m *AgentManager) persistDestroy(agentID string) error {
	if m.registry == nil {
		return nil
	}
	if err := m.registry.AppendDestroy(agentID); err != nil {
		return fmt.Errorf("persist agent registry destroy: %w", err)
	}
	return nil
}

func (m *AgentManager) persistHeartbeat(agentID string, expiresAt time.Time, status string) error {
	if m.registry == nil {
		return nil
	}
	return m.registry.AppendHeartbeat(agentID, expiresAt, status)
}

// knownAgent reports whether the durable lifecycle store remembers agentID —
// either as a live agent or as one that was destroyed while the store was
// watching. It is what distinguishes an idempotent repeated destroy (known)
// from a never-seen ID (not_found). Without a registry the manager keeps the
// pre-GAP-070 behavior exactly.
func (m *AgentManager) knownAgent(agentID string) bool {
	return m.registry != nil && m.registry.Known(agentID)
}

// startTTLReaper starts a background goroutine that periodically scans for
// expired agents and destroys them. The reaper exits when ttlStop is closed.
// It does not tick until Reconcile has completed (bounded by grace) so a
// restart can never destroy an agent the registry has not yet restored.
func (m *AgentManager) startTTLReaper() {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		const reconcileGrace = 30 * time.Second
		select {
		case <-m.reconcileDone:
		case <-time.After(reconcileGrace):
			m.logger.Warn("TTL reaper starting without completed reconciliation", "grace", reconcileGrace.String())
		case <-m.ttlStop:
			return
		}
		for {
			select {
			case <-ticker.C:
				m.tickMaintenance()
			case <-m.ttlStop:
				return
			}
		}
	}()
}

// tickMaintenance is one TTL-reaper tick: expire-and-destroy, then the
// FLEET-INFRA-1 port-pool drift sweep. The reaper only ever calls Destroy —
// which frees ranges on every path — but this tick is also the daemon's only
// recurring heartbeat, so it doubles as the leak's convergence bound: any
// teardown path that ever skips Free (a future destroy fast-path, a panic
// between Unregister and Free) has its reservation handed back within a
// minute of the tracker record disappearing, instead of leaking until
// restart. Extracted from the reaper goroutine so the tick body is directly
// testable without waiting on the real ticker.
func (m *AgentManager) tickMaintenance() {
	m.reapExpiredAgents()
	if released := m.sweepPortPoolDrift(); len(released) > 0 {
		m.logger.Warn("port-pool drift sweep released leaked reservations",
			"released", len(released),
			"agent_ids", strings.Join(released, ","),
			"pool_available_after", func() uint32 {
				if m.portAlloc != nil {
					return m.portAlloc.Available()
				}
				return 0
			}())
	}
}

// reapExpiredAgents destroys all agents whose ExpiresAt is in the past.
// DF-BUNKER-63: an agent whose destroy was REFUSED (live-process gate or
// home retention) is not retried every minute — the durable registry record
// carries the refusal (attempts, last attempt time), the retry delay is
// exponential (1m doubled per attempt, capped at one hour), and until the
// delay elapses the reaper skips the agent with a log line instead of
// hammering a refusal that cannot succeed. Because the state is durable
// (GAP-070), the backoff survives a daemon restart. A destroy that SUCCEEDS
// clears the refusal together with the agent's record.
func (m *AgentManager) reapExpiredAgents() {
	now := time.Now()
	for _, rec := range m.tracker.List() {
		if rec.Persistent {
			// SURF-020 (SURF-010 AC3): persist-marked agents are persistent
			// project dev boxes — the sweep NEVER destroys them, regardless
			// of a stale expires_at on the record. Logged each tick the skip
			// fires so an operator can see the marking working.
			m.logger.Info("ttl expired but agent is persist-marked (no-expiry marking); skipping destroy",
				"agent_id", rec.AgentID, "expires_at", rec.ExpiresAt)
			continue
		}
		if rec.ExpiresAt.IsZero() || rec.ExpiresAt.After(now) {
			continue
		}
		if wait := m.reaperBackoffRemaining(rec.AgentID); wait > 0 {
			m.logger.Info("TTL expired but a destroy refusal is backing off; skipping until the retry window opens",
				"agent_id", rec.AgentID,
				"status", rec.Status,
				"retry_in", wait.String())
			continue
		}
		m.logger.Info("TTL expired, destroying agent", "agent_id", rec.AgentID, "expires_at", rec.ExpiresAt)
		if _, err := m.Destroy(WithDestroyCallerCtx(context.Background(), "ttl-reaper"), rec.AgentID, false); err != nil {
			m.logger.Error("TTL reaper failed to destroy agent", "agent_id", rec.AgentID, "error", err)
		}
	}
}

// generateUUIDv4 creates a version-4 UUID using crypto/rand.
func generateUUIDv4() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("rand read: %w", err)
	}
	// Set version 4 and variant bits.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// Spawn creates a new agent: validates/generates agent_id, creates a Linux user,
// generates an SSH keypair, sets up authorized_keys, and starts dockerd via systemd-run.
// On failure, previous steps are cleaned up.

package resource

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// AgentRecord holds the tracked state for a spawned agent.
type AgentRecord struct {
	AgentID           string
	Status            string // "running", "stopped", "failed"
	Limits            *v1.ResourceLimits
	CreatedAt         time.Time
	ExpiresAt         time.Time
	PortRangeStart    uint32
	PortRangeEnd      uint32
	PublicURL         string
	SshPrivateKeyPath string // path to persisted SSH private key
	TailnetIP         string // tailscale tailnet IP
	SshfsMount        string // sshfs mount command
	DockerHostTunnel  string // ssh -L tunnel command
	DiskUsedBytes     uint64 // per-agent disk usage in bytes
	// Image is the ref of the per-agent customized image built from the
	// spawn's image spec (internal/imagespec, GAP-064). When non-empty, exec
	// must run inside a container of this image through the agent's own
	// rootless dockerd instead of the bare host user context (GAP-069).
	// Empty for agents spawned without an image spec.
	Image string
	// SpawnImageToolCount is the number of delivered-set registry tools (rg,
	// gopls) the spawn's image spec installed (DOGFOOD-017). Nil means the
	// record predates the field (the CLI renders "unknown"); a plain spawn
	// records 0 because it builds no image. It is retained as provenance, not
	// as the current tools verdict.
	SpawnImageToolCount *uint32
	// ObservedToolCount and ToolsReady are the latest bounded in-agent
	// command -v census. Nil means no live census has completed yet.
	ObservedToolCount      *uint32
	ToolsReady             *bool
	ToolsObservedAt        time.Time
	ToolsObservationSource string
	// MountDriver is the registered mount driver (MOUNT-006) that produced
	// SshfsMount (the stored mount command). Empty on pre-seam records and
	// treated as the sshfs default everywhere it is read. The CLI refuses an
	// unknown value by name; it never silently falls back to sshfs.
	MountDriver string
	// GAP-116 safety-preset effective-set reporting: the resolved preset name
	// (flag > env > config global > built-in default) and the knob set the
	// agent was ACTUALLY spawned under, plus the state of the slice drop-in.
	// `bunker info` renders these from the agent-status plumbing; an older
	// record (pre-GAP-116 replay, adopted agent) reports an empty preset and
	// no properties, which the CLI renders as the built-in default.
	SafetyPreset     string
	UnitProperties   []*v1.SystemdProperty
	SliceProperties  []*v1.SystemdProperty
	SliceDropIn      string // exact drop-in content when written; empty otherwise
	SliceDropInState string // "written" or "failed" (best-effort step)
	// NetworkMode is the resolved network-isolation mode (NET-BUNKER-010)
	// the agent was spawned under: netmode.ModeShared or netmode.ModeSystemd.
	// Empty on pre-surface records (replay/adopt of an older daemon's agent)
	// — the empty state must never render as "shared" (§5.2 three-state
	// vocabulary).
	NetworkMode string
	// NetworkIsolation is the §5.2 reporting payload (mode + actually-
	// provided boundary) handed to the wire verbatim by ToAgentSummary. Nil
	// on pre-surface records; never fabricated for them.
	NetworkIsolation *v1.NetworkIsolation
	// EgressMode is the GAP-134 (REQ-E1) egress policy mode the agent was
	// ACTUALLY spawned under: egress.ModeOpen / ModeAllowlist / ModeNone.
	// Empty on pre-GAP-134 records (replay/adopt of an older daemon's
	// agent) — absence must never render as a claim (the netmode §5.2
	// three-state law). The honest boundary string for a non-empty mode is
	// egress.BoundaryFor(mode).
	EgressMode string
	// SURF-020 (SURF-010 AC3): true when the agent was spawned with the
	// persist marking — a persistent project dev box the TTL reaper skips
	// instead of destroying at expiry. False on every record spawned before
	// the marking existed: absence means "not persistent", never fabricated.
	Persistent bool
}

// Tracker manages agent state, capacity, and resource allocation.
type Tracker struct {
	mu        sync.RWMutex
	agents    map[string]*AgentRecord
	maxAgents uint32
	logger    *slog.Logger
}

// NewTracker creates a new Tracker with the given max capacity.
func NewTracker(maxAgents uint32, logger *slog.Logger) *Tracker {
	return &Tracker{
		agents:    make(map[string]*AgentRecord),
		maxAgents: maxAgents,
		logger:    logger,
	}
}

// Register adds a new agent record. Returns error if capacity is full or duplicate ID.
func (t *Tracker) Register(rec *AgentRecord) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if uint32(len(t.agents)) >= t.maxAgents {
		return fmt.Errorf("capacity full: %d/%d agents", len(t.agents), t.maxAgents)
	}
	if _, exists := t.agents[rec.AgentID]; exists {
		return fmt.Errorf("agent %q already registered", rec.AgentID)
	}
	t.agents[rec.AgentID] = rec
	t.logger.Info("agent registered", "agent_id", rec.AgentID, "total", len(t.agents))
	return nil
}

// Unregister removes an agent from tracking.
func (t *Tracker) Unregister(agentID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.agents, agentID)
	t.logger.Info("agent unregistered", "agent_id", agentID, "total", len(t.agents))
}

// UpdateStatus changes an agent's status.
func (t *Tracker) UpdateStatus(agentID, status string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if rec, ok := t.agents[agentID]; ok {
		rec.Status = status
	}
}

// Get returns a single agent record, or nil if not found.
func (t *Tracker) Get(agentID string) *AgentRecord {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.agents[agentID]
}

// List returns all agent records.
func (t *Tracker) List() []*AgentRecord {
	t.mu.RLock()
	defer t.mu.RUnlock()
	result := make([]*AgentRecord, 0, len(t.agents))
	for _, rec := range t.agents {
		result = append(result, rec)
	}
	return result
}

// Count returns the number of tracked agents.
func (t *Tracker) Count() uint32 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return uint32(len(t.agents))
}

// MaxAgents returns the configured max capacity.
func (t *Tracker) MaxAgents() uint32 {
	return t.maxAgents
}

// HasCapacity returns true if there is room for at least n more agents.
func (t *Tracker) HasCapacity(n uint32) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return uint32(len(t.agents))+n <= t.maxAgents
}

// ToAgentSummary converts an AgentRecord to the proto AgentSummary.
func (r *AgentRecord) ToAgentSummary() *v1.AgentSummary {
	return &v1.AgentSummary{
		AgentId:          r.AgentID,
		Status:           r.Status,
		Limits:           r.Limits,
		CreatedAt:        r.CreatedAt.Format(time.RFC3339),
		ExpiresAt:        r.ExpiresAt.Format(time.RFC3339),
		PublicUrl:        r.PublicURL,
		PortRangeStart:   r.PortRangeStart,
		PortRangeEnd:     r.PortRangeEnd,
		TailnetIp:        r.TailnetIP,
		SshfsMount:       r.SshfsMount,
		DockerHostTunnel: r.DockerHostTunnel,
		DiskUsedBytes:    r.DiskUsedBytes,
		// DOGFOOD-017: the spawn's tools-readiness datum, passed to the wire
		// untouched. Nil stays nil (the optional proto field is absent) so a
		// pre-field record renders as "unknown" instead of a fabricated 0.
		SpawnImageToolCount:    r.SpawnImageToolCount,
		ObservedToolCount:      r.ObservedToolCount,
		ToolsReady:             r.ToolsReady,
		ToolsObservedAt:        r.ToolsObservedAt.Format(time.RFC3339),
		ToolsObservationSource: r.ToolsObservationSource,
		// MOUNT-006: the explicit driver identity for the stored mount
		// command. An empty pre-seam value still reports the sshfs default
		// (derived in newMountSpecForSummary) so GetAgentInfo/ListAgents
		// carry an explicit identity for every record.
		MountSpec: newMountSpecForSummary(r.MountDriver, r.SshfsMount),
		// GAP-116 effective-set reporting: the preset the agent was spawned
		// under and its resolved systemd knob set (unit surface — the same
		// five properties the slice carries in the drop-in's order). The
		// fields are additive: pre-GAP-116 records leave them zero and the
		// CLI renders the built-in default.
		SafetyPreset:      r.SafetyPreset,
		SystemdProperties: r.UnitProperties,
		// NET-BUNKER-010 §5.2: the mode + boundary the daemon actually
		// provides. Nil (pre-surface record) stays nil — absence is the
		// distinct "predates reporting" state, never upgraded to a claim.
		NetworkIsolation: r.NetworkIsolation,
		// GAP-134: the egress policy the agent was spawned under. Empty
		// (pre-GAP-134 record) stays empty — absence is never upgraded to
		// an "open" claim.
		EgressMode: r.EgressMode,
		// SURF-020: the persist marking, reported so `bunker list` can
		// show which boxes never expire.
		Persistent: r.Persistent,
	}
}

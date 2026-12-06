// Package server — bunkerd RPC service implementations.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/deployBunker/bunker/proto/bunker/v1"

	"github.com/deployBunker/bunker/internal/agent"
	"github.com/deployBunker/bunker/internal/apikey"
	"github.com/deployBunker/bunker/internal/audit"
	"github.com/deployBunker/bunker/internal/auth"
	"github.com/deployBunker/bunker/internal/config"
	"github.com/deployBunker/bunker/internal/hostsetup"
	"github.com/deployBunker/bunker/internal/imagespec"
	"github.com/deployBunker/bunker/internal/mountdriver"
	"github.com/deployBunker/bunker/internal/netmode"
	"github.com/deployBunker/bunker/internal/operator"
	"github.com/deployBunker/bunker/internal/resource"
	"github.com/deployBunker/bunker/internal/tailscale"
	"github.com/deployBunker/bunker/internal/tunnel"
	"github.com/deployBunker/bunker/internal/version"
	v1connect "github.com/deployBunker/bunker/proto/bunker/v1/bunkerv1connect"
)

// serverStartTime records when the bunkerd process started. ServerInfo
// reports uptime as time since this instant. It is a variable so tests can
// inject a known start time.
var serverStartTime = time.Now()

// cpuSampler is the subset of *resource.CPUSampler used by bunkerdService.
// It exists so service-layer tests can stub CPU percent without reading the
// real host cgroup files (mirroring the agentManager pattern above).
type cpuSampler interface {
	Percent() float64
}

// bunkerdService implements bunkerv1connect.BunkerdHandler.
type bunkerdService struct {
	cfg          *config.Config
	logger       *slog.Logger
	agentMgr     agentManager
	heartbeats   heartbeatManager
	tracker      *resource.Tracker
	tunnelMgr    *tunnel.TunnelManager
	tailscaleMgr *tailscale.TailscaleManager
	keyMgr       *apikey.Manager
	jwtAuth      *auth.JWTAuth
	// opMgr is the GAP-130 operator registry (nil when the daemon has no
	// operator directory configured). The operator RPCs refuse with
	// CodeFailedPrecondition when nil; the credential path treats nil as
	// "no operator identities exist", so legacy behavior is unchanged.
	opMgr      *operator.Manager
	cpuSampler cpuSampler
	// peaks is the GAP-121 daemon-observed usage peak tracker. Nil in tests
	// and unwired services — the read path then reports the cgroup peak (or
	// none) and never fabricates a daemon value.
	peaks *resource.PeakTracker
	// orphanUIDSummarizer is the DF-BUNKER-34 orphan probe (nil in tests and
	// unwired services: no probe, no fabricated "healthy"). The production
	// wiring (server.go) sets it to the agent manager's OrphanUIDSummary.
	// GetAgent goes through it one id at a time.
	orphanUIDSummarizer func(agentID string) string
	// orphanUIDBatchSummarizer is the PERF-008 batch shape of the same
	// probe: one verdict per agent id from a SINGLE /proc sweep, instead of
	// one sweep per agent (list sweeps paid ~10ms per agent per call at 231
	// pids — linear in fleet size, on every list/poll). The production
	// wiring (server.go) sets it to the agent manager's OrphanUIDSummaries;
	// ListAgents falls back to per-agent calls when only the single field is
	// set (tests constructing plain bunkerdService values).
	orphanUIDBatchSummarizer func(agentIDs []string) []string
	// dockerStatusAdjuster is the DF-BUNKER-72 docker-health surface (nil in
	// tests and unwired services: no probe, no fabricated degraded claim). The
	// production wiring (server.go) sets it to the agent manager's
	// DockerStatus. GetAgent — the `bunker info` surface — goes through it;
	// ListAgents deliberately does NOT, so the polled list path pays no
	// per-agent probe (the probe is bounded but it is a subprocess).
	dockerStatusAdjuster func(agentID, status string) string
	// auditLog is the daemon's audit trail writer (nil when audit logging
	// is disabled). QueryAudit reads from it; the audit interceptor writes
	// to it. It is only used for read access here — the interceptor owns
	// the write path.
	auditLog *audit.AuditLog
	// tmpIsolationOnce guards the one-time host probe behind ServerInfo's
	// /tmp isolation report (DF-BUNKER-9). TmpNamespaceStatus stats the
	// host's PAM/sshd configuration and runs getent, so it must not run on
	// every ServerInfo call; the observed result is cached below. The
	// cached values are written inside the Once and read by ServerInfo.
	tmpIsolationOnce   sync.Once
	tmpIsolationLevel  string
	tmpIsolationDetail string
}

// heartbeatManager is the narrow slice of the agent manager the heartbeat
// RPCs use. Heartbeats are routed through the manager (GAP-070) so the
// durable registry records every lifecycle change; a nil implementation
// (tests, unwired services) falls back to the pre-existing direct tracker
// mutation.
type heartbeatManager interface {
	Heartbeat(agentID string, ttl time.Duration) (*resource.AgentRecord, error)
}

// agentManager is the subset of *agent.AgentManager used by bunkerdService.
// It exists primarily to make service-layer tests not require root.
type agentManager interface {
	Spawn(ctx context.Context, req *v1.SpawnAgentRequest) (*v1.SpawnAgentResponse, error)
	Destroy(ctx context.Context, agentID string, force bool, opts ...agent.DestroyOption) (*v1.DestroyAgentResponse, error)
	// GAP-071 lifecycle control: pause/resume/restart without destroying.
	StopAgent(ctx context.Context, agentID string) (*v1.StopAgentResponse, error)
	StartAgent(ctx context.Context, agentID string) (*v1.StartAgentResponse, error)
	RestartAgent(ctx context.Context, agentID string) (*v1.RestartAgentResponse, error)
	RunAgent(ctx context.Context, req *v1.RunAgentRequest) (*v1.RunAgentResponse, error)
	// ResidueInventory probes the host's residue planes (orphan users, homes,
	// keys, linger entries) for the operator status surface (DF-BUNKER-21).
	// Read-only, never fails: an unreadable plane is reported in Status/Detail.
	ResidueInventory() agent.ResidueInventory
	Stop()
}

// ServerInfo returns information about the bunkerd server.
func (s *bunkerdService) ServerInfo(ctx context.Context, req *connect.Request[v1.ServerInfoRequest]) (*connect.Response[v1.ServerInfoResponse], error) {
	hostname, _ := os.Hostname()
	resp := &v1.ServerInfoResponse{
		Hostname:      hostname,
		Version:       version.Version,
		UptimeSeconds: uint64(time.Since(serverStartTime).Seconds()),
		AgentCount:    s.tracker.Count(),
		MaxAgents:     s.tracker.MaxAgents(),
	}
	// DF-BUNKER-9: advertise which /tmp policy this daemon actually enforces
	// so a README-vs-reality downgrade (e.g. a tagged release without the
	// GAP-075 isolation work) is visible instead of silent. The probe runs
	// once per process and never fails the RPC.
	resp.TmpIsolation, resp.TmpIsolationDetail = s.tmpIsolation()
	// DF-BUNKER-21: report the residue the daemon itself can see on the host,
	// so a leaked agent (an orphan user/home/key/linger entry with no agent
	// behind it) is visible to an operator instead of only in a rollback
	// breadcrumb. Read-only; a daemon without a manager reports nothing rather
	// than inventing zeroes.
	resp.Residue = s.residueInventory()
	// NET-BUNKER-010 §5.2: advertise the daemon-wide DEFAULT network mode new
	// spawns resolve to (and its declared boundary), the same
	// capability-report shape as tmp_isolation. A pre-surface CLI sees empty
	// fields and must render them as "not reported", never as "shared". A
	// nil configuration (tests construct the service without one) reports
	// unknown — the same degrade-to-unknown rule tmpIsolation follows; it
	// never fails the RPC and never asserts a boundary it cannot verify.
	if s.cfg == nil {
		resp.DefaultNetworkMode = netmode.ModeUnknown
	} else if defaultMode, derr := s.cfg.ResolveNetworkMode(""); derr == nil {
		resp.DefaultNetworkMode = defaultMode
		resp.DefaultNetworkBoundary = netmode.BoundaryFor(defaultMode)
	} else {
		// A misconfigured agent.network_mode (Validate normally refuses it
		// at boot): report unknown rather than an affirmative default.
		resp.DefaultNetworkMode = netmode.ModeUnknown
	}
	// GAP-134 / DF-BUNKER-82: advertise the egress modes this daemon build
	// implements, verbatim from the internal/egress vocabulary (the netmode
	// ownership rule — this is a re-export, never a restated list). The
	// empty-means-predates convention lives on the proto field: a daemon
	// without the egress surface (pre-fd974b51 builds) leaves the field
	// empty, and the spawn CLI treats that as a refusal condition when the
	// operator asks for an enforced mode, instead of letting the old daemon
	// silently drop req.EgressMode and run the agent unfiltered. Population
	// never fails the RPC (it is a constant read of the build's vocabulary).
	resp.EgressModesSupported = config.ValidEgressModes()
	// DOGFOOD-015: report the spawn budget this daemon actually applies, so a
	// client can derive a deadline that never undercuts the daemon's own work
	// (the INT-CI-050 ordering law). 0 is the pre-capability value: a client
	// that reads it must fall back to its own derived budget, never to "no
	// budget".
	if budget := s.cfg.EffectiveSpawnRequestTimeout(); budget > 0 {
		resp.SpawnRequestTimeoutSeconds = uint32(budget / time.Second)
	}
	return connect.NewResponse(resp), nil
}

// spawnProgressReporter is the optional read side of the agent manager
// (DOGFOOD-015). It is a TYPE ASSERTION rather than a method on the service's
// agentManager interface for the same reason as the other optional surfaces in
// this file: a service without a manager (tests, unwired services) must report
// "nothing in flight" — an empty report — and never a fabricated stage, and
// adding the method to the interface would force every fake to grow a stub
// whose only correct implementation is the empty one.
type spawnProgressReporter interface {
	SpawnProgress(agentID string) []agent.SpawnProgress
}

// GetSpawnProgress reports what the daemon is doing for each spawn that has not
// answered yet: the stage it is executing and how long it has been at it.
//
// The source of truth is the agent manager's in-flight stage marks — the SAME
// Stage* constants spawnStageErr puts in a failure message — written by
// AgentManager.Spawn as it enters each stage and cleared on every exit path. So
// the CLI's progress line and the CLI's failure line describe one vocabulary:
// what a client sees at minute 4 is what it will be told at minute 5 if the
// spawn dies there.
//
// A spawn that is not in flight is ABSENT from the reply. An empty reply means
// "nothing in flight"; it never means "stage unknown" and must never be
// rendered as a stage.
func (s *bunkerdService) GetSpawnProgress(
	_ context.Context, req *connect.Request[v1.GetSpawnProgressRequest],
) (*connect.Response[v1.GetSpawnProgressResponse], error) {
	resp := &v1.GetSpawnProgressResponse{}
	reporter, ok := s.agentMgr.(spawnProgressReporter)
	if !ok {
		return connect.NewResponse(resp), nil
	}
	for _, p := range reporter.SpawnProgress(req.Msg.GetAgentId()) {
		entry := &v1.SpawnProgress{
			AgentId:        p.AgentID,
			Stage:          p.Stage,
			ElapsedSeconds: uint64(p.Elapsed / time.Second),
		}
		resp.Spawns = append(resp.Spawns, entry)
	}
	return connect.NewResponse(resp), nil
}

// residueInventory maps the agent manager's host probe into the ServerInfo
// message. A service without a manager (tests, unwired services) reports NO
// residue rather than a fabricated zero inventory: an absent message is
// distinguishable from a clean host by construction (see the proto field).
func (s *bunkerdService) residueInventory() *v1.ResidueInventory {
	if s.agentMgr == nil {
		return nil
	}
	inv := s.agentMgr.ResidueInventory()
	return &v1.ResidueInventory{
		OrphanUsers:        uint32(maxInt(inv.OrphanUsers, 0)),
		OrphanHomes:        uint32(maxInt(inv.OrphanHomes, 0)),
		OrphanKeys:         uint32(maxInt(inv.OrphanKeys, 0)),
		StaleLingerEntries: uint32(maxInt(inv.StaleLinger, 0)),
		OrphanProfiles:     uint32(maxInt(inv.OrphanProfiles, 0)),
		RegisteredAgents:   uint32(maxInt(inv.Registered, 0)),
		Status:             inv.Status,
		Detail:             inv.Detail,
	}
}

// maxInt clamps a probe count at zero before the uint32 conversion: the proto
// counts are unsigned, and a negative value must never wrap into ~4 billion
// "residue" items.
func maxInt(v, min int) int {
	if v < min {
		return min
	}
	return v
}

// The /tmp isolation levels ServerInfo reports in ServerInfoResponse
// tmp_isolation. An EMPTY field means the daemon predates capability
// reporting (any tagged v0.1.x release).
const (
	tmpIsolationPrivate    = "private"
	tmpIsolationHostShared = "host-shared"
	tmpIsolationUnknown    = "unknown"
)

// tmpIsolationFromState maps an observed hostsetup.TmpNamespaceState into the
// (level, detail) pair ServerInfo reports. It is pure — no I/O, no root
// required — so the four branches are pinned by a table-driven unit test that
// passes as the non-root user running the tests:
//
//   - probe error                            -> ("unknown", <error>)
//   - not OwnershipVerifiable (daemon !root) -> ("unknown", <reason>)
//   - st.Active                              -> ("private", <confirmation>)
//   - otherwise                              -> ("host-shared", <first failing
//     provisioning reason, or a fallback>)
func tmpIsolationFromState(st hostsetup.TmpNamespaceState, err error) (level, detail string) {
	if err != nil {
		return tmpIsolationUnknown, err.Error()
	}
	if !st.OwnershipVerifiable {
		return tmpIsolationUnknown, "daemon is not running as root — /tmp isolation state cannot be verified"
	}
	if st.Active {
		return tmpIsolationPrivate, "per-session pam_namespace instance is provisioned and enforced"
	}
	if reason := tmpIsolationInactiveReason(st); reason != "" {
		return tmpIsolationHostShared, reason
	}
	return tmpIsolationHostShared, "pam_namespace private-/tmp provisioning is not active on this host"
}

// tmpIsolationInactiveReason names the FIRST property of the observed state
// that keeps pam_namespace private-/tmp provisioning inactive, mirroring the
// conjunction TmpNamespaceState.evaluateActive checks. Empty only when every
// observed property passes (the caller then falls back to a generic reason).
func tmpIsolationInactiveReason(st hostsetup.TmpNamespaceState) string {
	switch {
	case !st.ModulePresent:
		return "pam_namespace.so is not installed on this host"
	case !st.GuardModulePresent:
		return "pam_succeed_if.so is not installed on this host"
	case !st.GuardModuleSupportsPattern:
		return "pam_succeed_if.so does not support the agent-name pattern test (needs Linux-PAM >= 1.6)"
	case !st.ExecModulePresent:
		return "pam_exec.so is not installed on this host"
	case !st.ConfPresent:
		return "the pam_namespace drop-in configuration is missing"
	case !st.ConfRuleOK && st.ConfRuleDetail != "":
		return st.ConfRuleDetail
	case !st.ConfOwnerOK || !st.ConfModeOK:
		return "the pam_namespace drop-in is not root-owned and non-writable"
	case !st.HelperPresent:
		return "the pam_exec precondition helper is missing"
	case !st.HelperIntegrityOK:
		return "the pam_exec precondition helper has drifted from its manifest"
	case !st.HelperOwnerOK || !st.HelperModeOK:
		return "the pam_exec precondition helper is not root-owned and non-writable"
	case !st.HelperManifestPresent:
		return "the pam_exec helper manifest is missing"
	case !st.HelperManifestOwnerOK || !st.HelperManifestModeOK:
		return "the pam_exec helper manifest is not root-owned and non-writable"
	case !st.HelperDirPresent:
		return "the pam_exec helper directory is missing"
	case !st.HelperDirOwnerOK || !st.HelperDirModeOK:
		return "the pam_exec helper directory is not root-owned and non-writable"
	case !st.PAMBlockPresent:
		return "the agent-scoped sshd PAM session block is missing or not intact"
	case st.DeployedVerifyGroup != st.AgentGroup:
		return "the deployed sshd verifier names a different agent group than this configuration"
	case !st.AgentGroupPresent:
		return "the agent isolation group does not exist on this host"
	case !st.InstanceRootPresent:
		return "the /tmp instance parent directory is missing"
	case !st.InstanceRootOwnerOK || !st.InstanceRootModeOK:
		return "the /tmp instance parent is not root-owned mode 0000"
	}
	return ""
}

// tmpIsolation returns the cached (level, detail) /tmp isolation report for
// this daemon (DF-BUNKER-9). TmpNamespaceStatus stats the host's PAM/sshd
// configuration and runs getent, so the probe runs exactly ONCE per process
// (sync.Once) and ServerInfo — a hot path — reuses the result. A nil
// configuration (tests construct the service without one) or a probe failure
// degrades to ("unknown", …); it never makes ServerInfo error or panic.
func (s *bunkerdService) tmpIsolation() (level, detail string) {
	s.tmpIsolationOnce.Do(func() {
		s.tmpIsolationLevel, s.tmpIsolationDetail = s.probeTmpIsolation()
	})
	return s.tmpIsolationLevel, s.tmpIsolationDetail
}

// probeTmpIsolation builds the hostsetup options the same way
// internal/agent.(*AgentManager).hostSetup does (configured agent group and
// private-/tmp instance root over the production defaults), minus the command
// runner — status reporting observes the host, it never changes it.
func (s *bunkerdService) probeTmpIsolation() (level, detail string) {
	if s.cfg == nil {
		return tmpIsolationUnknown, "daemon configuration is unavailable — /tmp isolation state cannot be verified"
	}
	iso := s.cfg.Agent.Isolation
	iso.Defaults()
	o := hostsetup.DefaultOptions()
	o.AgentGroup = iso.AgentGroup
	o.TmpInstanceRoot = iso.PrivateTmpRoot
	o = o.WithDefaults()
	return tmpIsolationFromState(o.TmpNamespaceStatus())
}

// ServerMetrics returns resource usage metrics for the server.
func (s *bunkerdService) ServerMetrics(ctx context.Context, req *connect.Request[v1.ServerMetricsRequest]) (*connect.Response[v1.ServerMetricsResponse], error) {
	records := s.tracker.List()
	summaries := make([]*v1.AgentSummary, 0, len(records))
	for _, rec := range records {
		summaries = append(summaries, rec.ToAgentSummary())
	}

	resp := &v1.ServerMetricsResponse{
		Agents: summaries,
	}

	// CPU percent comes from delta sampling across calls; the first call on a
	// fresh sampler is a baseline and reports 0.
	if s.cpuSampler != nil {
		resp.CpuUsagePercent = s.cpuSampler.Percent()
	}

	// Memory from cgroup v2, falling back to /proc/meminfo when the cgroup
	// memory files are absent (see resource.ReadCgroupMetrics).
	if metrics, err := resource.ReadCgroupMetrics(); err == nil {
		resp.MemoryUsedBytes = metrics.MemoryUsedBytes
		resp.MemoryTotalBytes = metrics.MemoryLimitBytes
	}

	// Try to read filesystem disk stats
	if used, total, err := readDiskStats(); err == nil {
		resp.DiskUsedBytes = used
		resp.DiskTotalBytes = total
	}

	// Count docker sockets (proxy for running docker daemons)
	resp.DockerContainersTotal = countDockerSockets()

	return connect.NewResponse(resp), nil
}

// SpawnAgent creates a new isolated agent environment.
func (s *bunkerdService) SpawnAgent(ctx context.Context, req *connect.Request[v1.SpawnAgentRequest]) (*connect.Response[v1.SpawnAgentResponse], error) {
	// Check disk usage and warn if above 90% (spawns still proceed).
	if used, total, err := readDiskStats(); err == nil && total > 0 {
		pct := float64(used) / float64(total) * 100
		if pct > 90 {
			s.logger.Warn("disk usage above 90%, agent spawn may be affected",
				"disk_used_pct", fmt.Sprintf("%.1f%%", pct),
				"disk_used_bytes", used,
				"disk_total_bytes", total,
			)
		}
	}

	// Validate the image spec up front so invalid values surface as
	// CodeInvalidArgument BEFORE user creation, port allocation, Docker
	// startup, or any image build (GAP-064). Disabled features reject specs
	// the same way. The spec is re-validated (cheaply) inside the agent
	// manager; this early check is the RPC contract boundary.
	if req.Msg.GetImageSpec() != nil {
		if !s.cfg.Agent.ImageSpec.Enabled {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("image spec support is disabled on this server"))
		}
		if _, err := imagespec.FromProto(req.Msg.GetImageSpec()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid image spec: %w", err))
		}
	}

	// Validate TTL format up front so invalid values surface as
	// CodeInvalidArgument (specs/api.md: "CodeInvalidArgument: Bad limits or
	// TTL format") instead of being silently ignored. The parsed value is
	// reused below for the agent-scoped API key TTL so both agree for day
	// units. Empty TTL is allowed and falls back to the server default.
	var reqTTL time.Duration
	if req.Msg.GetTtl() != "" {
		parsed, err := agent.ParseAgentTTL(req.Msg.GetTtl())
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid ttl %q: %w", req.Msg.GetTtl(), err))
		}
		reqTTL = parsed
	}

	// GAP-116: an unknown safety preset (per-spawn flag, or a bad
	// BUNKERD_SAFETY_PRESET env / config global the manager would resolve)
	// surfaces as CodeInvalidArgument — fail loud at the RPC boundary with
	// the same code the CLI-side local check produces, never CodeInternal.
	if _, perr := s.cfg.ResolveSafetyPreset(req.Msg.GetSafetyPreset()); perr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, perr)
	}

	// MOUNT-006: an unknown mount driver surfaces as CodeInvalidArgument at
	// the RPC boundary — a spawn naming a driver this server does not
	// register must REFUSE BY NAME, never silently fall back to sshfs. The
	// manager re-resolves (and would fail at Step 1c) but the mapping to a
	// connect code happens here, like the preset check above.
	if req.Msg.GetMountDriver() != "" && !mountdriver.Known(req.Msg.GetMountDriver()) {
		_, derr := mountdriver.Resolve(req.Msg.GetMountDriver())
		return nil, connect.NewError(connect.CodeInvalidArgument, derr)
	}

	// NET-BUNKER-010 §5.2: an unknown network-isolation mode surfaces as
	// CodeInvalidArgument at the RPC boundary — a spawn naming a mode this
	// daemon cannot provide must REFUSE BY NAME (naming the offending value
	// and the valid set), never silently fall back to shared and report
	// success: a silent fallback is a manufactured bound. The manager
	// re-resolves (and would fail at spawn Step 1d, before any side effect)
	// but the code mapping happens here, like the preset check above.
	if _, nerr := s.cfg.ResolveNetworkMode(req.Msg.GetNetworkMode()); nerr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, nerr)
	}

	// GAP-134 (REQ-E1): an unknown egress mode surfaces as
	// CodeInvalidArgument at the RPC boundary — same refusal law as the
	// network mode above. The manager re-resolves (spawn Step 1e) but the
	// code mapping happens here.
	if _, eerr := s.cfg.ResolveEgressMode(req.Msg.GetEgressMode()); eerr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, eerr)
	}

	resp, err := s.agentMgr.Spawn(ctx, req.Msg)
	if err != nil {
		s.logger.Error("spawn agent failed", "error", err)
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	// Generate an agent-scoped opaque API sub-key when JWT auth is enabled.
	// The key is stored in the apikey manager and can be used by the agent
	// (or its owner) to call the Agent service scoped to this agent_id.
	if s.cfg.Auth.Enabled && s.cfg.Auth.JWTSecret != "" && s.keyMgr != nil {
		ttl := reqTTL
		if ttl <= 0 {
			ttl = s.cfg.Agent.DefaultTTL
			if ttl <= 0 {
				ttl = 6 * time.Hour
			}
		}
		if apiToken, _, err := s.keyMgr.Generate(resp.AgentId, ttl); err == nil {
			resp.ApiKey = apiToken
		} else {
			s.logger.Warn("failed to generate agent api key", "agent_id", resp.AgentId, "error", err)
		}
	}

	return connect.NewResponse(resp), nil
}

// DestroyAgent tears down an agent environment.
func (s *bunkerdService) DestroyAgent(ctx context.Context, req *connect.Request[v1.DestroyAgentRequest]) (*connect.Response[v1.DestroyAgentResponse], error) {
	// DF-BUNKER-81: skip_archive is the operator's per-request archive
	// opt-out (the CLI's --archive=false / --purge). It is passed as a
	// manager option rather than through daemon config so ONE destroy can
	// bypass the fail-closed archive without changing the policy every other
	// destroy (and the TTL reaper) runs under.
	var opts []agent.DestroyOption
	if req.Msg.GetSkipArchive() {
		opts = append(opts, agent.SkipHomeArchive())
		s.logger.Warn("destroy requested WITHOUT a home archive (skip_archive); the home will be deleted with no copy",
			"agent_id", req.Msg.AgentId, "force", req.Msg.Force)
	}
	// QA-BUNKER-103: the destroy-path structured logs carry caller identity.
	// The label rides the context, NOT the option surface — the DF-BUNKER-81
	// contract pins that ("default destroy passes no option").
	ctx = agent.WithDestroyCallerCtx(ctx, "api")
	resp, err := s.agentMgr.Destroy(ctx, req.Msg.AgentId, req.Msg.Force, opts...)
	if err != nil {
		s.logger.Error("destroy agent failed", "agent_id", req.Msg.AgentId, "error", err)
		// REVIEW-BUNKER-1: a destroy REFUSAL is a named, actionable state —
		// the manager attaches the refusal status (live_processes,
		// home_retained, userdel_failed) to the response and carries the
		// full actionable text (user, uid, pid evidence, remedy) in the
		// error string. Surface it as CodeFailedPrecondition so the status
		// name survives the RPC boundary (and the operator's audit table)
		// instead of collapsing into CodeInternal.
		status := respStatus(resp)
		for _, named := range []string{
			agent.StatusLiveProcesses,
			agent.StatusHomeRetained,
			agent.StatusUserdelFailed,
		} {
			if status == named {
				return nil, connect.NewError(connect.CodeFailedPrecondition,
					fmt.Errorf("destroy refused (%s): %w", named, err))
			}
		}
		// Map "not_found" to NotFound, other errors to Internal
		if status == "not_found" {
			return nil, connect.NewError(connect.CodeNotFound, err)
		}
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(resp), nil
}

// RenewalDriftReport scans an agent's home for references to a previous home
// path and REPORTS every hit (DF-BUNKER-34, criterion 3). Read-only: it never
// rewrites — an automatic rewrite of a user's systemd units is a data
// mutation the daemon has no authority over; the recipe documents the
// operator's rewrite. The scan targets the artifact classes a renewal goes
// stale in: systemd --user units, cron entries, shell/env and config files.
func (s *bunkerdService) RenewalDriftReport(ctx context.Context, req *connect.Request[v1.RenewalDriftRequest]) (*connect.Response[v1.RenewalDriftResponse], error) {
	if d, ok := s.agentMgr.(interface {
		RenewalDriftReport(agentID, oldHome, home string) agent.DriftReport
	}); ok {
		rep := d.RenewalDriftReport(req.Msg.GetAgentId(), req.Msg.GetOldHome(), req.Msg.GetHome())
		return connect.NewResponse(driftReportToProto(rep)), nil
	}
	return nil, connect.NewError(connect.CodeUnimplemented, fmt.Errorf("renewal drift report is not available on this daemon"))
}

// driftReportToProto maps the manager's drift report onto the wire message.
func driftReportToProto(rep agent.DriftReport) *v1.RenewalDriftResponse {
	out := &v1.RenewalDriftResponse{
		AgentId:      rep.AgentID,
		Home:         rep.Home,
		OldHome:      rep.OldHome,
		FilesScanned: uint32(rep.FilesScanned),
		Summary:      rep.Summarize(),
	}
	for _, h := range rep.Hits {
		out.Hits = append(out.Hits, &v1.RenewalDriftHit{File: h.File, Line: uint32(h.Line), Text: h.Text})
	}
	out.Unreadable = append(out.Unreadable, rep.Unreadable...)
	return out
}

// StopAgent pauses an agent: its session units and processes are stopped while
// the agent itself — user, home, container, port range and tracker record —
// survives, so it can be resumed with StartAgent (GAP-071).
func (s *bunkerdService) StopAgent(ctx context.Context, req *connect.Request[v1.StopAgentRequest]) (*connect.Response[v1.StopAgentResponse], error) {
	resp, err := s.agentMgr.StopAgent(ctx, req.Msg.GetAgentId())
	if err != nil {
		s.logger.Error("stop agent failed", "agent_id", req.Msg.GetAgentId(), "error", err)
		return nil, lifecycleConnectError(respStatus(resp), err)
	}
	return connect.NewResponse(resp), nil
}

// StartAgent resumes a stopped agent (GAP-071).
func (s *bunkerdService) StartAgent(ctx context.Context, req *connect.Request[v1.StartAgentRequest]) (*connect.Response[v1.StartAgentResponse], error) {
	resp, err := s.agentMgr.StartAgent(ctx, req.Msg.GetAgentId())
	if err != nil {
		s.logger.Error("start agent failed", "agent_id", req.Msg.GetAgentId(), "error", err)
		return nil, lifecycleConnectError(respStatus(resp), err)
	}
	return connect.NewResponse(resp), nil
}

// RestartAgent stops and starts an agent in one call and resets its heartbeat
// expiry — the recovery path for a wedged session (GAP-071).
func (s *bunkerdService) RestartAgent(ctx context.Context, req *connect.Request[v1.RestartAgentRequest]) (*connect.Response[v1.RestartAgentResponse], error) {
	resp, err := s.agentMgr.RestartAgent(ctx, req.Msg.GetAgentId())
	if err != nil {
		s.logger.Error("restart agent failed", "agent_id", req.Msg.GetAgentId(), "error", err)
		return nil, lifecycleConnectError(respStatus(resp), err)
	}
	return connect.NewResponse(resp), nil
}

// lifecycleResponse is the shape the three lifecycle responses share: the
// agent id plus a status drawn from the lifecycle vocabulary.
type lifecycleResponse interface {
	GetAgentId() string
	GetStatus() string
}

// respStatus reads the status out of any lifecycle response (nil-safe), so the
// error mapping never dereferences a nil response.
func respStatus(resp lifecycleResponse) string {
	if resp == nil {
		return ""
	}
	return resp.GetStatus()
}

// lifecycleConnectError maps a lifecycle manager error onto the connect codes
// DestroyAgent established: an unknown agent is CodeNotFound, everything else
// is CodeInternal. A stopped agent is NOT routed here — the RPCs that cannot
// serve a stopped agent (Exec/Run/Heartbeat) return CodeFailedPrecondition
// with the "agent_stopped" token instead.
func lifecycleConnectError(status string, err error) error {
	if status == agent.StatusNotFound {
		return connect.NewError(connect.CodeNotFound, err)
	}
	return connect.NewError(connect.CodeInternal, err)
}

// stoppedPreconditionError maps the agent package's stopped sentinel onto
// CodeFailedPrecondition, keeping the sentinel's message (which carries the
// stable token "agent_stopped") intact for the client.
func stoppedPreconditionError(err error) error {
	return connect.NewError(connect.CodeFailedPrecondition, err)
}

// orphanUIDSummaryer is the narrow slice of the agent manager the orphan-uid
// surfacing uses (DF-BUNKER-34 criterion 4). Nil-safe: a service without a
// manager (tests, unwired services) reports no orphan detail rather than
// probing a host it cannot see.
type orphanUIDSummaryer interface {
	OrphanUIDSummary(agentID string) string
}

// toolsObserver is optional so hand-built services and older managers remain
// honest: without the live channel, the wire fields stay absent.
type toolsObserver interface {
	ObserveTools(context.Context, string) error
}

// ListAgents returns all agents.
func (s *bunkerdService) ListAgents(ctx context.Context, req *connect.Request[v1.ListAgentsRequest]) (*connect.Response[v1.ListAgentsResponse], error) {
	records := s.tracker.List()
	// PERF-001: serve per-agent disk usage from the TTL snapshot cache and
	// prune entries whose agent vanished from the tracker, so this handler
	// never walks a home more than once per TTL window and the cache cannot
	// grow without bound. Best-effort semantics unchanged (0 on error).
	liveIDs := make(map[string]struct{}, len(records))
	for _, rec := range records {
		liveIDs[rec.AgentID] = struct{}{}
	}
	agentDiskUsageCache.pruneLive(liveIDs)
	summaries := make([]*v1.AgentSummary, 0, len(records))
	for _, rec := range records {
		summary := rec.ToAgentSummary()
		// PERF-001: set the field on the per-response summary, NOT on the
		// shared *AgentRecord — Tracker.List hands out record pointers, so
		// concurrent ListAgents calls writing rec.DiskUsedBytes were a data
		// race (proven by go test -race). The wire value is identical and
		// nothing outside this response reads the record's field.
		summary.DiskUsedBytes = agentDiskUsageCache.usageFor(rec.AgentID)
		summaries = append(summaries, summary)
	}
	// DF-BUNKER-34: the orphan-uid check rides every summary. An agent whose
	// user record is gone while its uid still owns live processes is the one
	// state the status planes cannot see (the cube-las-00 shape: a
	// "healthy" fleet ticking against a deleted home for 20+ hours); without
	// this field list/info read exactly as healthy.
	//
	// PERF-008: the check is served from ONE batch verdict — a single /proc
	// sweep classifies the whole fleet, instead of the per-agent sweeps that
	// made every list/poll linear in agent count. The per-agent fallback
	// keeps hand-built services (single summarizer only) working unchanged;
	// freshness is per-request either way: every response reflects the
	// process table as of this call, nothing is cached across calls.
	if s.orphanUIDBatchSummarizer != nil {
		ids := make([]string, len(summaries))
		for i, sum := range summaries {
			ids[i] = sum.GetAgentId()
		}
		verdicts := s.orphanUIDBatchSummarizer(ids)
		for i, sum := range summaries {
			sum.OrphanUidDetail = verdicts[i]
		}
	} else if s.orphanUIDSummarizer != nil {
		for _, sum := range summaries {
			sum.OrphanUidDetail = s.orphanUIDSummarizer(sum.GetAgentId())
		}
	}
	return connect.NewResponse(&v1.ListAgentsResponse{
		Agents:     summaries,
		TotalCount: uint32(len(summaries)),
	}), nil
}

// GetAgent returns a single agent by ID.
func (s *bunkerdService) GetAgent(ctx context.Context, req *connect.Request[v1.GetAgentRequest]) (*connect.Response[v1.GetAgentResponse], error) {
	rec := s.tracker.Get(req.Msg.AgentId)
	if rec == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q not found", req.Msg.AgentId))
	}
	// DOGFOOD-017: refresh the live in-agent command -v census before
	// rendering info. A probe failure leaves the last observation in place,
	// including its timestamp; the spawn image datum is never substituted.
	if observer, ok := s.agentMgr.(toolsObserver); ok {
		if err := observer.ObserveTools(ctx, req.Msg.AgentId); err != nil {
			s.logger.Warn("live tools census failed", "agent_id", req.Msg.AgentId, "error", err)
		}
	}
	summary := rec.ToAgentSummary()
	// DF-BUNKER-34: the same orphan-uid check the list surface carries, so
	// `bunker info` on ONE agent shows the state too.
	if s.orphanUIDSummarizer != nil {
		summary.OrphanUidDetail = s.orphanUIDSummarizer(summary.GetAgentId())
	}
	// DF-BUNKER-72: qualify the status with the agent's rootless-docker health.
	// A recycled-uid agent whose installer docker.service never came up is
	// BROKEN while every status plane says "running" (live: agent dfops0925c,
	// whose `docker ps` dial-failed for the whole life of the agent). The
	// adjuster is bounded and best-effort, and on a healthy (or unprovable)
	// docker it returns the status byte-identically, so this is additive only.
	if s.dockerStatusAdjuster != nil {
		summary.Status = s.dockerStatusAdjuster(summary.GetAgentId(), summary.GetStatus())
	}
	return connect.NewResponse(&v1.GetAgentResponse{
		Agent: summary,
	}), nil
}

// GetAgentKey returns an agent's persisted SSH private key (GAP-128).
// SpawnAgent no longer carries key material by default; callers that need a
// local copy fetch it explicitly here. The RPC lives on the Bunkerd service,
// so it is authorized by the same master-only interceptor as every other
// admin-capable RPC (agent-scoped sub-keys are rejected before this handler
// runs — mirror of ExecAgent/DestroyAgent authorization).
func (s *bunkerdService) GetAgentKey(ctx context.Context, req *connect.Request[v1.GetAgentKeyRequest]) (*connect.Response[v1.GetAgentKeyResponse], error) {
	agentID := req.Msg.GetAgentId()
	// GAP-128: keyRec (not rec) — TestExecAgent_StampsAuditAgentID pins the
	// source invariant that ExecAgent's audit stamp precedes the FIRST
	// tracker-lookup-by-agent-id idiom in this file, so later handlers must
	// not introduce that exact idiom before it.
	keyRec := s.tracker.Get(agentID)
	if keyRec == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q not found", agentID))
	}
	// Same precondition as exec: a stopped agent keeps its key on purpose
	// (pause preserves user/home/ports), so the key stays retrievable —
	// CodeFailedPrecondition + agent_stopped, never CodeNotFound.
	if err := agent.StoppedStatusError(keyRec, agentID); err != nil {
		return nil, stoppedPreconditionError(err)
	}
	if keyRec.SshPrivateKeyPath == "" {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q has no persisted SSH private key", agentID))
	}
	keyBytes, err := os.ReadFile(keyRec.SshPrivateKeyPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q SSH private key missing at %s", agentID, keyRec.SshPrivateKeyPath))
		}
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("read SSH private key for agent %q: %w", agentID, err))
	}
	return connect.NewResponse(&v1.GetAgentKeyResponse{
		AgentId:       agentID,
		SshPrivateKey: string(keyBytes),
	}), nil
}

// AgentMetrics returns resource usage for a specific agent.
func (s *bunkerdService) AgentMetrics(ctx context.Context, req *connect.Request[v1.AgentMetricsRequest]) (*connect.Response[v1.AgentMetricsResponse], error) {
	rec := s.tracker.Get(req.Msg.AgentId)
	if rec == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q not found", req.Msg.AgentId))
	}

	resp := &v1.AgentMetricsResponse{
		AgentId: rec.AgentID,
		Status:  rec.Status,
	}
	if rec.Limits != nil {
		resp.MemoryLimitBytes = rec.Limits.MemoryMaxBytes
		// DF-BUNKER-54: DiskMaxBytes is echoed on the wire as
		// disk_limit_bytes, whose name overstates the semantic. Its host
		// mechanism is systemd LimitFSIZE (RLIMIT_FSIZE) — a PER-FILE size
		// cap — and nothing in bunker caps the agent's TOTAL on-disk usage
		// (real per-user quotas are GAP-161, unimplemented). The field is
		// kept wire-compatible on purpose: renaming it would break existing
		// clients and the on-disk registry replay reads the same message, so
		// the correction lives in the proto comment, in the CLI labels
		// (internal/cli/disk.go vocabulary) and in this echo. Consumers must
		// never compute disk_used_bytes/disk_limit_bytes as a percentage.
		resp.DiskLimitBytes = rec.Limits.DiskMaxBytes
	}

	// Try to read the agent's own cgroup metrics (best-effort). The agent's
	// systemd user unit lives under user.slice/user-<uid>.slice/..., so resolve
	// the agent user's UID first. When the user or cgroup is absent (stopped or
	// destroyed agent, deleted user), the read degrades to the host-level read
	// and HostLevelFallback is set — never an error, never a panic.
	uid := 0
	userResolved := true
	if u, err := user.Lookup("bunker-" + rec.AgentID); err == nil {
		if parsedUID, err := strconv.Atoi(u.Uid); err == nil {
			uid = parsedUID
		} else {
			userResolved = false
			s.logger.Warn("agent user UID parse failed; metrics will fall back to host level",
				"agent_id", rec.AgentID, "error", err)
		}
	} else {
		userResolved = false
		s.logger.Warn("agent user lookup failed; metrics will fall back to host level",
			"agent_id", rec.AgentID, "error", err)
	}

	if userResolved {
		if metrics, err := resource.ReadAgentCgroupMetrics(uid, rec.AgentID); err == nil {
			resp.CpuUsagePercent = metrics.CPUUsagePercent
			resp.MemoryUsedBytes = metrics.MemoryUsedBytes
			resp.HostLevelFallback = metrics.HostLevelFallback
		}
	} else {
		// Unknown agent user: never attempt a user-0.slice read as if it were
		// a valid agent cgroup. Read host-level metrics directly and flag the
		// fallback so callers can warn that these are HOST values.
		if metrics, err := resource.ReadCgroupMetrics(); err == nil {
			resp.CpuUsagePercent = metrics.CPUUsagePercent
			resp.MemoryUsedBytes = metrics.MemoryUsedBytes
			resp.HostLevelFallback = true
		}
	}

	// Read per-agent disk usage (best-effort). PERF-001: served from the TTL
	// snapshot cache — a request inside the TTL window never walks the home.
	resp.DiskUsedBytes = agentDiskUsageCache.usageFor(rec.AgentID)

	// GAP-121: the agent's resource-ceiling events (memory.events /
	// pids.events) and observed peaks. eventsUID is -1 when the agent user
	// did not resolve, so the helper reports "unavailable" instead of
	// reading user-0's slice as if it were this agent's.
	eventsUID := uid
	if !userResolved {
		eventsUID = -1
	}
	fillAgentResourceEvents(resp, eventsUID, rec.AgentID, s.peaks, s.logger)

	return connect.NewResponse(resp), nil
}

// execAuditState carries the mutable outcome facts one exec handler learns as
// it runs. The handler's deferred recorder takes this together with the
// handler's NAMED return error, so the command record is written with the
// outcome the request ACTUALLY had rather than a guess made at entry, and no
// error path — present or future — can be recorded as a success by omission.
type execAuditState struct {
	exitCode *int32
}

// recordExecAudit appends the GAP-142 correlated command-content record for one
// exec/run request. It is the ONLY writer of exec command content in the
// server: GAP-074's richer exec recorder is expected to extend this function
// (and audit.ExecRecord) rather than stand up a second recorder beside it.
//
// Everything it needs is derived from the request that was just served:
//
//   - the command summary is built by the audit package's scrubber
//     (audit.RedactCommandSummary for command+args, RedactScriptSummary for an
//     uploaded script body, which is digested rather than scanned);
//   - the caller and remote address come from the request context, so the
//     record cannot disagree with the interceptor's RPC record;
//   - the outcome reflects what happened: "ok", "exit_<code>" when the command
//     ran and returned non-zero, or the connect error code when the handler
//     failed.
//
// Failure handling mirrors the SEC-08/GAP-133 posture: a nil audit log is a
// no-op and a write failure is logged and swallowed by
// audit.RecordExecCommand, so auditing can never change an exec's outcome.
func (s *bunkerdService) recordExecAudit(ctx context.Context, started time.Time, procedure, agentID string, msg any, st *execAuditState, handlerErr *error) {
	if s.auditLog == nil {
		return
	}
	var err error
	if handlerErr != nil {
		err = *handlerErr
	}
	rec := audit.ExecRecord{
		Procedure:  procedure,
		AgentID:    agentID,
		SessionID:  execAuditSessionID(msg),
		Outcome:    execAuditOutcome(st, err),
		Summary:    execCommandSummary(msg),
		DurationMS: time.Since(started).Milliseconds(),
	}
	audit.RecordExecCommand(ctx, s.auditLog, s.logger, rec)
}

func execAuditSessionID(msg any) string {
	switch req := msg.(type) {
	case *v1.ExecAgentRequest:
		return req.GetSessionId()
	case *v1.RunAgentRequest:
		return req.GetSessionId()
	default:
		return ""
	}
}

// execAuditOutcome derives the command record's outcome from what the handler
// observed. A handler error wins (the command's fate is then described by the
// RPC's failure), then a reaped exit code, then plain "ok".
func execAuditOutcome(st *execAuditState, handlerErr error) string {
	if handlerErr != nil {
		return connect.CodeOf(handlerErr).String()
	}
	if st != nil && st.exitCode != nil && *st.exitCode != 0 {
		return "exit_" + strconv.Itoa(int(*st.exitCode))
	}
	return "ok"
}

// execCommandSummary renders the redacted command summary for an exec/run
// request. Three input shapes, three bodies of evidence:
//
//   - raw exec: argv is passed through verbatim (no shell), so command + args is
//     the whole truth;
//   - script upload: the script body IS the command, and it is arbitrary
//     multi-line content — the most likely carrier of an embedded credential —
//     so it is recorded as size + digest (audit.RedactScriptSummary) instead of
//     being token-scanned into the trail;
//   - shell exec: command + args, and the args are included because a shell
//     wrapper's payload routinely lives in the arguments.
//
// Before this, the audit interceptor deliberately recorded NOTHING of the
// request message (see audit.summarize); the redaction below is what makes
// recording the command safe.
func execCommandSummary(msg any) string {
	switch m := msg.(type) {
	case *v1.ExecAgentRequest:
		if script := m.GetScriptContent(); script != "" {
			return audit.RedactScriptSummary(script)
		}
		return audit.RedactCommandSummary(m.GetCommand(), m.GetArgs())
	case *v1.RunAgentRequest:
		return audit.RedactCommandSummary(m.GetCommand(), m.GetArgs())
	}
	return ""
}

// ExecAgent executes a command in the agent's environment via SSH.
//
// The RESULT is a named return: the deferred GAP-142 recorder derives the
// command record's outcome from it, so every error path — including ones added
// later — is reflected in the trail rather than recorded as a success. Named
// returns are what make that structural instead of a list of assignments to
// keep in sync by hand (the RunAgent/tracker-not-found path was already
// recorded as "ok" before this).
func (s *bunkerdService) ExecAgent(ctx context.Context, req *connect.Request[v1.ExecAgentRequest], stream *connect.ServerStream[v1.ExecAgentResponse]) (err error) {
	agentID := req.Msg.AgentId
	if agentID == "" {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("agent_id is required"))
	}

	// Stamp the target agent id into the streaming audit sink so the audit
	// interceptor records agent_id=<aid> for this exec even for master tokens
	// (DOGFOOD-012). Must happen before any early return so error paths are
	// covered too.
	audit.StampStreamAgentID(ctx, agentID)
	audit.StampStreamSessionID(ctx, req.Msg.GetSessionId())

	// GAP-142: the interceptor's streaming record cannot see this request's
	// message, so it records the RPC but never the COMMAND — the forensic core
	// question ("what did this exec actually run?") had no answer in the trail.
	// ONE correlated command-content record is appended on the way out, through
	// the same AuditLog (same hash chain), carrying the redacted command, the
	// target agent and the caller identity. Deferred FIRST so every return path
	// below — lookup failure, stopped agent, ssh failures, the normal
	// completion — is recorded, and so it runs BEFORE the interceptor (which
	// runs after the handler returns) appends the RPC record: the command record
	// precedes the RPC record it correlates with in the chain.
	started := time.Now()
	execState := &execAuditState{}
	defer s.recordExecAudit(ctx, started, v1connect.BunkerdExecAgentProcedure, agentID, req.Msg, execState, &err)

	// Look up agent record
	rec := s.tracker.Get(agentID)
	if rec == nil {
		return connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q not found", agentID))
	}
	// GAP-071: a stopped agent still EXISTS — a command must not be attempted
	// against it, and the client must be able to tell "stopped" from "gone"
	// (CodeFailedPrecondition + agent_stopped, never CodeNotFound).
	if err := agent.StoppedStatusError(rec, agentID); err != nil {
		return stoppedPreconditionError(err)
	}

	// Build command to execute
	// The agent's dockerd listens on a per-agent Unix socket.  We need
	// DOCKER_HOST in the remote environment so that `docker` CLI commands
	// (and anything else that talks to Docker) reach the right socket.
	//
	// Two mechanisms:
	//   1. authorized_keys `environment=` prefix (set at spawn time) — works
	//      when sshd has PermitUserEnvironment=yes.
	//   2. `ssh -o SetEnv=DOCKER_HOST=...` — explicit client-side env push
	//      that works regardless of sshd config.  This is the fallback and
	//      the primary mechanism we rely on.
	//
	// We also set the variable in ~/.profile for interactive shells.
	userHome := "/home/bunker-" + agentID

	// Determine execution mode: raw (no shell) or shell-wrapped. Scripts are
	// uploaded and executed by the shell wrapper, so they share the same path.
	// GAP-067: when containment disclosure is enabled the same explicit env
	// injection path that carries PATH/DOCKER_HOST/TMPDIR also carries
	// BUNKER_SANDBOX=1. Disabled → the built commands are byte-identical to
	// the pre-GAP-067 output.
	disclosed := s.cfg != nil && s.cfg.Containment.Disclosure
	// GAP-069: an agent spawned with an image spec carries its image ref on the
	// tracker record (and in the durable registry, so a replayed/adopted agent
	// keeps it). With a ref set, exec runs the command INSIDE a fresh container
	// of that image through the agent's own rootless dockerd, instead of in the
	// bare host user context. An empty ref (no image spec) is delegated
	// unchanged to the pre-GAP-069 host-context builders.
	imageRef := rec.Image
	// DF-BUNKER-27: the builders are reached through package-level seams so a
	// test can substitute the command ExecAgent runs; the defaults are the
	// three image-aware builders, selected below by exactly the same
	// raw/script/plain conditions as before.
	var cmd *exec.Cmd
	// Preserve explicit persistent verbs, and promote only ordinary image-backed
	// execs when the daemon opt-in is enabled. Host-context execs are unchanged.
	mode := req.Msg.GetPersistentMode()
	if mode == v1.PersistentMode_PERSISTENT_MODE_NONE && imageRef != "" && s.cfg != nil && s.cfg.ContainerModePersistent {
		mode = v1.PersistentMode_PERSISTENT_MODE_EXEC
	}
	switch mode {
	case v1.PersistentMode_PERSISTENT_MODE_LIST:
		// Listing runs in the HOST context — the container image may carry no
		// docker client (DF-BUNKER-80), and the containers being listed live on
		// the agent host's own rootless daemon either way.
		cmd = execSSHPersistentListBuilder(ctx, agentID, rec.SshPrivateKeyPath, userHome, disclosed)
	case v1.PersistentMode_PERSISTENT_MODE_CLEANUP:
		cmd = execSSHPersistentCleanupBuilder(ctx, agentID, rec.SshPrivateKeyPath, userHome, disclosed)
	case v1.PersistentMode_PERSISTENT_MODE_EXEC:
		// A persistent container is a container of the agent's image. An agent
		// spawned without an image spec runs in the bare host context, where
		// there is nothing to keep alive and the home already persists — so the
		// request is refused LOUDLY rather than silently degrading to the
		// one-shot path the caller explicitly asked to leave.
		if imageRef == "" {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
				"agent %q has no image spec: --persistent keeps a container alive, and only an agent spawned with --image-spec has one to keep (see specs/image-spec.md)",
				agentID))
		}
		// Raw mode's whole contract is that no shell sits between the caller and
		// execve, and reuse requires an ensure step (inspect + create/start).
		if req.Msg.GetRaw() {
			return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(
				"--persistent cannot be combined with --raw: raw mode never runs a shell, and reusing a container needs the ensure step; re-run without --raw"))
		}
		if req.Msg.GetScriptContent() != "" {
			c, err := execSSHPersistentScriptBuilder(ctx, agentID, rec.SshPrivateKeyPath, userHome, req.Msg.GetScriptContent(), disclosed, imageRef)
			if err != nil {
				return connect.NewError(connect.CodeInternal, fmt.Errorf("persistent script exec: %w", err))
			}
			cmd = c
		} else {
			c, err := execSSHPersistentBuilder(ctx, agentID, rec.SshPrivateKeyPath, userHome, req.Msg.Command, req.Msg.Args, disclosed, imageRef)
			if err != nil {
				return connect.NewError(connect.CodeInternal, fmt.Errorf("persistent exec: %w", err))
			}
			cmd = c
		}
	default:
		if req.Msg.GetRaw() {
			cmd = execSSHRawCommandBuilder(ctx, agentID, rec.SshPrivateKeyPath, userHome, req.Msg.Command, req.Msg.Args, disclosed, imageRef)
		} else if req.Msg.GetScriptContent() != "" {
			cmd = execSSHScriptCommandBuilder(ctx, agentID, rec.SshPrivateKeyPath, userHome, req.Msg.GetScriptContent(), disclosed, imageRef)
		} else {
			cmd = execSSHCommandBuilder(ctx, agentID, rec.SshPrivateKeyPath, userHome, req.Msg.Command, req.Msg.Args, disclosed, imageRef)
		}
	}

	// GAP-094: optional stdin. The payload rides a TEMP FILE, not a pipe:
	// cmd.Wait() closes the parent's StdinPipe write-end itself (Go 1.20+), so
	// closing it from our own goroutine double-closes the fd — and when the fd
	// number is reused by an unrelated socket in between, Wait's cleanup kills
	// that socket (observed as randomly truncated exec streams in the
	// DF-BUNKER-27 interleaving battery). A file gives the child natural EOF at
	// its end, bounds even a large payload without pipe backpressure, and
	// involves no goroutines.
	if payload := req.Msg.GetStdinPayload(); len(payload) > 0 {
		tmp, err := os.CreateTemp("", "bunker-exec-stdin-")
		if err != nil {
			return connect.NewError(connect.CodeInternal, fmt.Errorf("stdin temp file: %w", err))
		}
		defer os.Remove(tmp.Name())
		if _, err := tmp.Write(payload); err != nil {
			tmp.Close()
			return connect.NewError(connect.CodeInternal, fmt.Errorf("stdin temp write: %w", err))
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			tmp.Close()
			return connect.NewError(connect.CodeInternal, fmt.Errorf("stdin temp seek: %w", err))
		}
		// The child reads the file to EOF; no close races are possible.
		cmd.Stdin = tmp
	}
	// No payload: leave Stdin nil — the process reads the null device, which is
	// byte-identical to the pre-GAP-094 behavior for every command.
	encoding := req.Msg.GetResponseEncoding()

	// DF-BUNKER-27: connect's ServerStream.Send is not safe for concurrent use.
	// The two pipe streamers and the frames emitted after the command finished
	// used to write the same HTTP response from three goroutines, which
	// interleaved envelopes and split the response (a command writing to BOTH
	// pipes produced an undecodable body plus an "http: superfluous
	// response.WriteHeader call" in the journal). Every frame — pipe output and
	// post-exec frames alike — now goes through ONE mutex-guarded sender.
	sender := &execStreamSender{stream: stream, logger: s.logger}
	// GAP-094 cap: per-request override may LOWER the server ceiling, never
	// raise it (a client cannot make the daemon buffer unbounded memory).
	encCap := ExecResponseCapBytes
	if reqCap := req.Msg.GetResponseCapBytes(); reqCap > 0 && reqCap < uint64(encCap) {
		encCap = int(reqCap)
	}
	stdoutWrap := &execEncodingWriter{sender: sender, encoding: encoding, capBytes: encCap}
	stderrWrap := &execEncodingWriter{sender: sender, encoding: encoding, capBytes: encCap, stderr: true}
	stdoutSink := &execStreamSink{sender: sender, wrap: stdoutWrap}
	stderrSink := &execStreamSink{sender: sender, stderr: true, wrap: stderrWrap}

	// Let the exec package own the pipes: its copy goroutines write into the
	// sinks and cmd.Wait joins them, so both pipes are drained to EOF before the
	// process is reaped. The previous manual StdoutPipe/StderrPipe reads were
	// still in flight when Wait closed the read ends under them, which is the
	// truncation os/exec documents ("it is incorrect to call Wait before all
	// reads from the pipe have completed"). WaitDelay bounds the one case Wait
	// cannot: a descendant that inherited a write end and keeps it open.
	cmd.Stdout = stdoutSink
	cmd.Stderr = stderrSink
	cmd.WaitDelay = execStreamDrainGrace

	if err := cmd.Start(); err != nil {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("start ssh: %w", err))
	}

	// Wait for command completion. Wait returns only once both pipes have been
	// drained to EOF (or the drain grace expired), so the exit-code frame always
	// follows the last output frame.
	exitCode := int32(0)
	waitErr := cmd.Wait()
	if waitErr != nil {
		if exitErr, ok := waitErr.(*exec.ExitError); ok {
			exitCode = int32(exitErr.ExitCode())
		} else if errors.Is(waitErr, exec.ErrWaitDelay) {
			// The child exited successfully but a descendant held a pipe open
			// past the drain grace, so the tail of its output was dropped. The
			// command itself did not fail: keep the exit-code semantics
			// (non-zero child exit -> exitCode frame; non-exit failure ->
			// CodeInternal) and record the truncation instead of turning it
			// into an internal error.
			s.logger.Warn("exec output drain exceeded the wait delay; a descendant held a pipe open",
				"agent_id", agentID, "drain_grace", execStreamDrainGrace.String())
		} else {
			return connect.NewError(connect.CodeInternal, fmt.Errorf("ssh wait: %w", err))
		}
	}
	// GAP-142: the reaped exit code reaches the audit record (0 -> "ok",
	// non-zero -> "exit_<code>") without changing any frame sent to the client.
	execState.exitCode = &exitCode

	// Both sinks are quiescent now (Wait joined the exec copy goroutines), so
	// these reads are race-free. The stdout facts feed the GAP-067 containment
	// marker; both byte counts feed the session-denial classifier.
	stdoutSent := stdoutSink.sent
	stdoutEndsNewline := stdoutSink.endsNewline
	stdoutBytes := stdoutSink.bytes
	stderrBytes := stderrSink.bytes

	// GAP-067 containment disclosure: after all process output frames and
	// before the exit-code frame, an allowed system-info probe gets ONE
	// self-describing marker line on stdout. The frame is built from the
	// ACTUAL streamed-stdout state (any bytes sent? last byte a newline?)
	// so a probe whose output lacks a trailing newline still gets the
	// marker on its own line client-side, while empty output and
	// newline-terminated output get no extra blank line. The command's
	// exit code — success or failure — is sent unchanged below. Non-probe
	// commands and all execs when the flag is disabled produce no marker
	// and no extra bytes. Script uploads (req.Msg.Command empty) are never
	// probes.
	if disclosed && isContainmentProbe(req.Msg.Command, req.Msg.Args) {
		// NET-BUNKER-010 §5.2: report the network boundary before the
		// containment marker so the latter remains the final stdout line.
		// The mode comes from the agent's
		// tracker record: an explicit mode states its boundary; an
		// empty/unknown state renders the UNKNOWN marker — never a shared or
		// affirmative claim. A bound that is not reported is not a bound.
		if rec != nil {
			mode := rec.NetworkMode
			if rec.NetworkIsolation != nil && rec.NetworkIsolation.GetMode() != "" {
				mode = rec.NetworkIsolation.GetMode()
			}
			prefix := ""
			if stdoutSent && !stdoutEndsNewline {
				prefix = "\n"
			}
			sender.send("send network-isolation marker", &v1.ExecAgentResponse{
				Output: &v1.ExecAgentResponse_Stdout{Stdout: []byte(prefix + netmode.ContainmentMarker(mode) + "\n")},
			})
			stdoutSent, stdoutEndsNewline = true, true
		}
		if frame := markerFrameForStream(stdoutSent, stdoutEndsNewline, true); frame != "" {
			sender.send("send containment marker", &v1.ExecAgentResponse{
				Output: &v1.ExecAgentResponse_Stdout{Stdout: []byte(frame)},
			})
		}
	}

	// Session-denial diagnostic (INT-DEMO-001): a session rejected by PAM
	// before the command ran leaves ssh exiting 254 with the banner as the
	// only stdout and nothing on stderr, so the operator otherwise learns
	// nothing. When that exact signature is present, stream ONE stderr
	// frame naming the likely cause and the checks. The exit code below is
	// unchanged, and this sits after the GAP-067 marker block so no
	// existing frame is suppressed or reordered.
	if diag, denied := classifyExecSessionDenial(int(exitCode), stderrBytes, stdoutBytes); denied {
		s.logger.Warn("exec session denied before command ran",
			"agent_id", agentID, "exit_code", exitCode)
		sender.send("send session-denial diagnostic", &v1.ExecAgentResponse{
			Output: &v1.ExecAgentResponse_Stderr{Stderr: []byte(diag + "\n")},
		})
	}

	// Send final exit code; GAP-094: attach the truncation notice (if any) so
	// the LAST frame states exactly what was dropped and how to get the rest.
	final := &v1.ExecAgentResponse{ExitCode: exitCode}
	if notice := stdoutWrap.finalNotice(); notice != "" {
		final.TruncationNotice = notice
	}
	if notice := stderrWrap.finalNotice(); notice != "" {
		if final.TruncationNotice != "" {
			final.TruncationNotice = final.TruncationNotice + "; stderr truncated: " + notice
		} else {
			final.TruncationNotice = "stderr truncated: " + notice
		}
	}
	sender.send("send exit code", final)

	return nil
}

// execStreamDrainGrace bounds how long cmd.Wait waits for the child's I/O pipes
// to reach EOF once the process itself has exited (DF-BUNKER-27). The drain
// normally completes in microseconds; the bound exists only so a descendant
// that inherited a write end — and therefore keeps the pipe open past the
// process exit — cannot hang the handler forever.
const execStreamDrainGrace = 30 * time.Second

// execStreamSender is the ONLY path to the exec stream's frames. connect's
// ServerStream.Send is not safe for concurrent use, so a mutex-free sender
// interleaves the stdout, stderr and post-exec envelopes inside the same HTTP
// response and leaves the client with an undecodable body.
type execStreamSender struct {
	mu     sync.Mutex
	stream *connect.ServerStream[v1.ExecAgentResponse]
	logger *slog.Logger
}

// send serializes one frame. A send failure is logged and swallowed exactly as
// the pre-DF-BUNKER-27 streamers did, so one failed frame can neither abort the
// remaining output nor change the command's exit-code semantics.
func (w *execStreamSender) send(label string, msg *v1.ExecAgentResponse) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.stream.Send(msg); err != nil {
		w.logger.Warn(label, "error", err)
	}
}

// execStreamSink forwards one of the child's output pipes to the exec stream as
// frames. It is deliberately a writer rather than a manual pipe reader: cmd.Wait
// joins the exec package's own copy goroutines, so the pipe is drained to EOF
// before the process is reaped and no output is lost to the reap.
//
// bytes/sent/endsNewline are written by the copy goroutine and read by the
// handler only after Wait returned — that join is what orders them.
type execStreamSink struct {
	sender *execStreamSender
	stderr bool
	// GAP-094: when set, frames flow through the encoding/cap wrapper; nil
	// means the legacy raw path (used by tests that construct sinks directly).
	wrap *execEncodingWriter

	bytes       int
	sent        bool
	endsNewline bool
}

// Write streams one chunk. It never returns an error: the pre-DF-BUNKER-27
// streamers logged a failed frame and kept draining, and a non-nil error here
// would surface through cmd.Wait() as a non-exit failure (CodeInternal).
func (w *execStreamSink) Write(p []byte) (int, error) {
	n := len(p)
	if w.wrap != nil {
		// Encoding-aware path: accounting for bytes/sent happens inside.
		w.bytes += n
		w.endsNewline = n > 0 && p[n-1] == '\n'
		sent, _ := w.wrap.Write(p)
		if sent > 0 || w.wrap.truncated {
			w.sent = true
		}
		return n, nil
	}
	if markerCountsAsSent(n) {
		w.bytes += n
		w.sent = true
		w.endsNewline = p[n-1] == '\n'
		// The exec copier reuses its buffer, so the frame owns its bytes.
		frame := make([]byte, n)
		copy(frame, p)
		if w.stderr {
			w.sender.send("send stderr", &v1.ExecAgentResponse{
				Output: &v1.ExecAgentResponse_Stderr{Stderr: frame},
			})
		} else {
			w.sender.send("send stdout", &v1.ExecAgentResponse{
				Output: &v1.ExecAgentResponse_Stdout{Stdout: frame},
			})
		}
	}
	return n, nil
}

// RunAgent starts a command in the agent environment as a persistent systemd
// transient unit. The unit survives the RPC session ending. Non-detached
// (synchronous) runs are handled by the CLI via ExecAgent streaming.
func (s *bunkerdService) RunAgent(ctx context.Context, req *connect.Request[v1.RunAgentRequest]) (result *connect.Response[v1.RunAgentResponse], err error) {
	// GAP-142: same correlated command-content record as ExecAgent — the detach
	// RPC also needs to carry WHAT was started into the trail. The state is
	// filled by the named return below, so validation failures and manager
	// failures are recorded with their real connect code.
	started := time.Now()
	execState := &execAuditState{}
	defer s.recordExecAudit(ctx, started, v1connect.BunkerdRunAgentProcedure, req.Msg.GetAgentId(), req.Msg, execState, &err)

	if req.Msg.GetAgentId() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("agent_id is required"))
	}
	if req.Msg.GetCommand() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("command is required"))
	}
	if !req.Msg.GetDetach() {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("non-detached runs are not supported by RunAgent; use ExecAgent"))
	}
	rec := s.tracker.Get(req.Msg.GetAgentId())
	if rec == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q not found", req.Msg.GetAgentId()))
	}
	// GAP-071: RunAgent against a stopped agent is a failed precondition, not
	// a missing agent.
	if err := agent.StoppedStatusError(rec, req.Msg.GetAgentId()); err != nil {
		return nil, stoppedPreconditionError(err)
	}
	// GAP-116: an unknown safety preset must surface as CodeInvalidArgument
	// (the spawn-path symmetry), not CodeInternal — validate before the
	// manager runs so the rejection is unambiguous.
	if _, perr := s.cfg.ResolveSafetyPreset(req.Msg.GetSafetyPreset()); perr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, perr)
	}
	resp, err := s.agentMgr.RunAgent(ctx, req.Msg)
	if err != nil {
		s.logger.Error("run agent failed", "agent_id", req.Msg.GetAgentId(), "error", err)
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(resp), nil
}

// HeartbeatAgent acknowledges an agent heartbeat.
func (s *bunkerdService) HeartbeatAgent(ctx context.Context, req *connect.Request[v1.HeartbeatAgentRequest]) (*connect.Response[v1.HeartbeatAgentResponse], error) {
	// SEC-07 / GAP-131: an agent-scoped credential may only extend its OWN
	// agent's TTL. Extending a PEER's expiry is a privilege escalation: it
	// silently keeps a foreign agent (and its home directory, docker socket and
	// published ports) alive past the expiry its owner intended. This mirrors
	// the scoping Metrics already enforces (claims.AgentID != requested id ->
	// PermissionDenied). An empty claims AgentID means a master or
	// static-token caller and may extend any agent.
	//
	// Defense in depth: this RPC is mounted behind the master-only interceptor
	// (server.go), which rejects agent-scoped tokens (JWT and sub-key) before
	// any handler runs — see internal/auth/jwt.go. The guard below therefore
	// does not fire on the current mount; it is the check that carries the
	// property if the mount is ever widened, and
	// TestHeartbeatAgent_MasterOnlyInterceptorRejectsAgentScoped pins the
	// interceptor half so the two cannot silently drift apart.
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims.AgentID != "" && claims.AgentID != req.Msg.AgentId {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("agent %q is not owned by caller", req.Msg.AgentId))
	}
	// The TTL to extend by: the configured default, or 6h when unset.
	ttl := 6 * time.Hour
	if s.cfg.Agent.DefaultTTL > 0 {
		ttl = s.cfg.Agent.DefaultTTL
	}
	// GAP-071: a stopped agent cannot heartbeat — extending the TTL of an
	// agent that is not running would silently keep it alive until the reaper
	// destroys it. The client gets the distinct agent_stopped signal so it can
	// start or restart the agent instead.
	if rec := s.tracker.Get(req.Msg.AgentId); rec != nil {
		if err := agent.StoppedStatusError(rec, req.Msg.AgentId); err != nil {
			return nil, stoppedPreconditionError(err)
		}
	}
	// Route through the agent manager so the durable registry records the
	// extension (GAP-070). The manager applies the same never-SHRINK rule:
	// heartbeating a long-TTL agent (e.g. 720h) must not reset it to the
	// default 6h — a shorter expiry would silently destroy the agent on TTL
	// expiry (userdel + data loss) between renewal runs.
	if s.heartbeats != nil {
		rec, err := s.heartbeats.Heartbeat(req.Msg.AgentId, ttl)
		if err != nil {
			return nil, connect.NewError(connect.CodeNotFound, err)
		}
		return connect.NewResponse(&v1.HeartbeatAgentResponse{
			AgentId:      req.Msg.AgentId,
			ExpiresAt:    rec.ExpiresAt.Format(time.RFC3339),
			Acknowledged: true,
		}), nil
	}
	rec := s.tracker.Get(req.Msg.AgentId)
	if rec == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q not found", req.Msg.AgentId))
	}
	candidate := time.Now().Add(ttl)
	if candidate.After(rec.ExpiresAt) {
		rec.ExpiresAt = candidate
	}
	return connect.NewResponse(&v1.HeartbeatAgentResponse{
		AgentId:      req.Msg.AgentId,
		ExpiresAt:    rec.ExpiresAt.Format(time.RFC3339),
		Acknowledged: true,
	}), nil
}

// QueryAudit returns audit trail records matching the request filters,
// oldest first. The trail is read from the daemon's audit log (live file +
// rotated backups) exactly as `bunker audit list/export --path` reads it
// locally — this is the remote query surface for operators who cannot (or
// must not) ssh in and grep raw files.
//
// The handler is read-only: it never writes records itself. (The record for
// this very query is appended by the audit interceptor, like every other
// authenticated RPC.)
func (s *bunkerdService) QueryAudit(ctx context.Context, req *connect.Request[v1.QueryAuditRequest]) (*connect.Response[v1.QueryAuditResponse], error) {
	if s.auditLog == nil {
		return nil, connect.NewError(connect.CodeUnavailable, fmt.Errorf("audit logging is disabled on this server"))
	}

	f := audit.Filter{
		AgentID: req.Msg.GetAgentId(),
		Method:  req.Msg.GetMethod(),
		Limit:   int(req.Msg.GetLimit()),
	}
	// Invalid timestamps are surfaced as CodeInvalidArgument so a typo in
	// --since/--until cannot silently widen the query to "everything".
	if since := req.Msg.GetSince(); since != "" {
		ts, err := time.Parse(time.RFC3339, since)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid since %q: %w", since, err))
		}
		f.Since = &ts
	}
	if until := req.Msg.GetUntil(); until != "" {
		ts, err := time.Parse(time.RFC3339, until)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid until %q: %w", until, err))
		}
		f.Until = &ts
	}

	records, err := audit.Query(s.auditLog.Path(), f)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("read audit trail: %w", err))
	}

	out := make([]*v1.AuditRecord, 0, len(records))
	for _, r := range records {
		out = append(out, &v1.AuditRecord{
			Ts:         r.TS,
			Caller:     r.Caller,
			Method:     r.Method,
			RemoteAddr: r.RemoteAddr,
			AgentId:    r.AgentID,
			DurationMs: r.DurationMS,
			Outcome:    r.Outcome,
			Summary:    r.Summary,
			Hash:       r.Hash,
			PrevHash:   r.PrevHash,
		})
	}
	return connect.NewResponse(&v1.QueryAuditResponse{Records: out}), nil
}

// agentExecBasePath is the deterministic PATH base used for agent execs (the
// agent's own bin dir is prepended by each builder). It deliberately does NOT
// inherit the daemon's ambient $PATH: a polluted or pathologically long
// daemon PATH (e.g. scheduler shells accumulate hundreds of duplicate entries
// into ~16KB values) would be embedded verbatim into every agent command, and
// uutils env(1) fails to execvp such values (exit 126 "unknown error:
// execvp failed" / 127 "No such file or directory"), breaking agent execs on
// hosts where /usr/bin/env is uutils coreutils.
const agentExecBasePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// shellEnvPATHOperand returns the PATH=... operand for command -p env(1) at
// the shell exec sites — the ones whose command string runs in the shell that
// sources /run/bunker/<id>/env via `unset PATH; set -a; . env; set +a`.
// Before DF-BUNKER-48 these sites hardcoded PATH=<agentPath>, silently
// clobbering a PATH the user had set via `bunker env set PATH=...`. The
// operand is now a shell parameter expansion evaluated by the sourcing
// shell: when the env file exported a PATH, it is preserved AFTER the agent
// bin dir (agent bin stays first so bunker-managed tooling keeps
// precedence); when the env file set no PATH, ${PATH:+:$PATH} expands empty
// and PATH is exactly the historical hardcoded agentPath. The `unset PATH`
// before sourcing guarantees the expansion only ever sees the env file's
// PATH (never sshd's ambient session PATH), which also makes the fallback
// byte-deterministic. command -p resolves env(1) from the OS default path
// while PATH is unset (POSIX command -p); on the target systems /bin/env
// and /usr/bin/env both exist, so the leading agent-bin entry of the
// operand then provides env's own exec context with the final PATH.
// Byte-identical output when the env file sets no PATH: the built string is
// a superset of the pre-fix bytes (the unset + command -p additions are the
// only delta), and the EXECUTED PATH is identical for fresh agents.
// testScriptPathOverride, when non-empty, replaces the derived
// <home>/.bunker/exec-script.sh path in the script exec builders. It is nil
// (empty) in production and exists only so tests can point the script path
// at a writable temp location — the script builders bake the path into
// heredoc write, chmod, and exec, so a fixed /home fixture would make the
// behavioral half of the DF-BUNKER-48 table test impossible as a non-root
// user.
var testScriptPathOverride string

func shellEnvPATHOperand(agentPath string) string {
	return "PATH=\"" + agentPath + "${PATH:+:$PATH}\""
}

// buildAgentExecCommand constructs the shell command that runs inside the agent
// via SSH.  It prefixes the user command with env(1) so PATH, DOCKER_HOST, and
// TMPDIR are set regardless of sshd PermitUserEnvironment/AcceptEnv settings,
// and sources /run/bunker/<id>/env so that `bunker env set` injections are
// visible to the command.
//
// GAP-075: TMPDIR is /tmp — the agent session's OWN private /tmp instance,
// bound by pam_namespace for members of the agent group (every agent joins it
// at spawn; ordinary operator sessions and root are not members and keep the
// host /tmp). The session observes a genuinely private /tmp (not a per-agent
// directory in a shared namespace), so no command can read or collide with
// another agent's temporary files or root's.
func buildAgentExecCommand(agentID, userHome, command string, args []string, disclosed bool) string {
	dockerSockPath := fmt.Sprintf("/run/bunker/%s/docker.sock", agentID)
	// GAP-075: TMPDIR is the enforced private /tmp of the agent's session
	// (pam_namespace binds the session's own /tmp instance there). The legacy
	// /run/bunker/<id>/tmp is not an isolation boundary and is no longer
	// advertised as TMPDIR.
	tmpDir := config.IsolationTmpDir
	agentBinPath := filepath.Join(userHome, "bin")
	agentPath := agentBinPath + ":" + agentExecBasePath
	envFile := fmt.Sprintf("/run/bunker/%s/env", agentID)
	// GAP-067 containment disclosure: the sandbox env var rides the SAME
	// explicit env(1) injection path as PATH/DOCKER_HOST/TMPDIR, so it is
	// visible to the wrapped command regardless of sshd config. When
	// disclosed is false this string is empty and the built command is
	// byte-identical to the pre-GAP-067 output.
	sandboxEnv := ""
	if disclosed {
		sandboxEnv = containmentSandboxEnv + " "
	}
	remoteCmd := buildAgentRemoteCmd(command, args)
	// set -a (allexport) around the source so injected vars are exported to
	// the child `sh -c` below — plain KEY=VALUE lines would otherwise only be
	// shell variables, invisible to the wrapped command. The [ -f ] guard
	// keeps a fresh agent (no env file yet) from making dash exit 2 on the
	// failed dot-source.
	return fmt.Sprintf("unset PATH; set -a; [ -f %s ] && . %s 2>/dev/null; set +a; command -p env %s DOCKER_HOST=unix://%s TMPDIR=%s %ssh -c %s",
		envFile, envFile, shellEnvPATHOperand(agentPath), dockerSockPath, tmpDir, sandboxEnv, shellQuoteSingle(remoteCmd))
}

// buildAgentRemoteCmd joins the user command with its shell-quoted args into
// the single command string both the host-context and the image-container
// shell exec paths hand to `sh -c`.
func buildAgentRemoteCmd(command string, args []string) string {
	if len(args) == 0 {
		return command
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuoteSingle(a)
	}
	return command + " " + strings.Join(quoted, " ")
}

// errAgentUserUnresolved is the failure mode of the DF-BUNKER-77 image builders
// when the agent user (bunker-<id>) cannot be resolved at command-build time.
// Image-backed exec must NOT silently degrade to running as container root —
// that is exactly the regression this task repairs (the dogfood run showed
// `whoami` = root inside image execs) — so the exec returns an internal error
// naming the unresolved agent user instead of building a root run.
var errAgentUserUnresolved = errors.New("agent user unresolved; refusing to run the image container as root")

// resolveAgentUID resolves the numeric UID of the agent user bunker-<id>
// through os/user — the same resolution the metrics path uses (user.Lookup of
// the agent user). It is a variable so tests can pin a UID without a real
// passwd entry. (uid, true) on success; (0, false) when the user or UID
// cannot be resolved. The UID is an EXISTENCE check for the loud-refusal arm;
// it is deliberately NOT the container identity any more (DF-BUNKER-77-IMGEXEC:
// see agentContainerIdentityFlag for why the host uid must never reach --user).
var resolveAgentUID = func(agentID string) (int, bool) {
	u, err := user.Lookup("bunker-" + agentID)
	if err != nil {
		return 0, false
	}
	parsed, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// agentContainerIdentityFlag returns the docker-run `--user` element that
// keeps an image-backed exec inside the AGENT's identity inside the agent's
// own rootless user namespace (DF-BUNKER-77-IMGEXEC, live gate
// bunker-2026-09-29-04-42-35): the exec container joins the agent's user
// namespace, where /proc/self/uid_map is "0 <host agent uid> 1" — the agent
// IS namespace uid 0. The previous fix passed the HOST uid (--user 1071),
// which inside that namespace is an unmapped subordinate id that owns none of
// the agent's paths: the runtime dir was unwritable (env set EACCES) and the
// docker.sock owner bits matched nobody. Namespace uid 0 owns exactly what
// the agent owns — no new host privilege exists here, because the container
// is already run BY the agent's own rootless dockerd, which could map any id
// in this namespace; the flag merely stops demoting the exec BELOW its own
// agent. The host uid stays in resolveAgentUID purely as the existence check:
// an unresolvable agent user still fails the exec loudly instead of silently
// running as plain container root on a host without the agent identity.
// agentContainerIdentityFlag is a variable so tests can drive the failure arm
// without a real passwd entry.
var agentContainerIdentityFlag = func(agentID string) (string, bool) {
	if _, ok := resolveAgentUID(agentID); !ok {
		return "", false
	}
	return "--user 0", true
}

// agentDockerHostEnv returns the `-e DOCKER_HOST=…` ARGV ELEMENTS that carry
// the agent's rootless docker socket INTO the container (DF-BUNKER-77-IMGEXEC).
// The outer env(1) prefix of the built command applies to the docker CLI on
// the agent host side; without a `-e`, the container process never sees the
// variable and `docker` inside the image probes the default /var/run/docker.sock
// (live gate conjunct C: client printed, server unreachable). The pair is kept
// argv-shaped (two elements) because the raw-mode builder hands its argv to
// docker verbatim with no shell to split a joined token; the shell/script
// builders join the argv with spaces, which reproduces the same bytes.
func agentDockerHostEnv(agentID string) []string {
	return []string{"-e", "DOCKER_HOST=unix:///run/bunker/" + agentID + "/docker.sock"}
}

// imageInnerSourcePrefix returns the shell snippet that re-sources the agent
// env file INSIDE the container shell (DF-BUNKER-77-IMGEXEC). The env file
// vars are sourced on the host side only, so `bunker env set` injections were
// invisible to image-backed commands; with the runtime dir bind mounted
// read/write and the exec running as the agent's namespace identity, the same
// file is writable and sourceable in-container. Same shape as the outer
// source: set -a (allexport) around the dot-source, [ -f ] guard so a fresh
// agent without an env file is not an error.
func imageInnerSourcePrefix(agentID string) string {
	envFile := "/run/bunker/" + agentID + "/env"
	return "set -a; [ -f " + envFile + " ] && . " + envFile + " 2>/dev/null; set +a; "
}

// agentRuntimeDirBind returns the docker-run bind that makes the agent runtime
// directory visible inside an image-backed container at its absolute host
// path (DF-BUNKER-77): /run/bunker/<id>/ carries the env file the shell path
// sources and the rootless docker.sock DOCKER_HOST points at. Read/write, as
// both consumers require (the agent writes env; dockerd serves on the socket).
// DF-BUNKER-77-IMGEXEC: the bind is writable by the exec because the run now
// carries the agent's namespace identity (--user 0) — the pre-IMGEXEC run
// passed the unmapped host uid and could not write the directory at all.
func agentRuntimeDirBind(agentID string) []string {
	rtDir := "/run/bunker/" + agentID
	return []string{"-v", rtDir + ":" + rtDir}
}

// applyImageAgentRuntime extends a `docker run` argv with the agent runtime
// pieces an image-backed exec needs to stay a usable agent (DF-BUNKER-77):
// the namespace-resolved agent identity (--user 0) plus the DOCKER_HOST env
// injection that reaches the CONTAINER (DF-BUNKER-77-IMGEXEC). Callers run
// their own agentContainerIdentityFlag check first when an unresolvable agent
// user must fail the exec loudly; here a failed identity resolution is
// skipped silently so the runtime-dir bind and the socket env survive on
// empty-user images (the pre-IMGEXEC "empty-user images keep only the bind"
// contract, extended by the env the socket consumer needs).
func applyImageAgentRuntime(runArgv []string, agentID string) []string {
	if identity, ok := agentContainerIdentityFlag(agentID); ok {
		runArgv = append(runArgv, strings.Fields(identity)...)
	}
	return append(runArgv, agentDockerHostEnv(agentID)...)
}

// containerRunPrefix returns the leading `docker run` argv for an image-backed
// exec (GAP-069): --rm so a one-shot exec never leaves a container behind, plus
// the containment disclosure marker as a container env var when enabled, so the
// in-container view matches the host-context one (GAP-067).
//
// PERF-004: this create/destroy per call is the price of GAP-069's isolation.
// Measured 2026-09-26 on bunker-mvp (hyperfine --warmup 3 --runs 10, warm,
// same host, same minute): an image-spec exec (`-- true`) takes 1.601s ± 0.045s
// vs 1.037s ± 0.025s for the stock host-context path — +0.56s per call (+55%),
// fully attributable to the container lifecycle (no profile needed: the delta
// IS the docker create+start+remove). Single interactive calls are unaffected;
// a 100-call scripted loop pays ~+56s. Scripted loops that want the cost
// amortized should use SURF-012's opt-in persistent container
// (--persistent / --list-persistent / --cleanup-persistent, exec_persistent.go):
// one long-lived container per agent, commands ride `docker exec` instead of a
// fresh `docker run --rm`. Measurement, arithmetic, and the remaining
// trade-offs (incl. why a blanket host-context fallback is NOT offered):
// docs/perf/image-exec-overhead.md.
func containerRunPrefix(disclosed bool) []string {
	argv := []string{"docker", "run", "--rm"}
	if disclosed {
		argv = append(argv, "-e", containmentSandboxEnv)
	}
	return argv
}

// buildAgentImageExecCommand is buildAgentExecCommand (own rootless dockerd
// reachable through DOCKER_HOST, agent env file sourced) with the user command
// executed inside a FRESH container of imageRef instead of in the bare host
// user context (GAP-069). The docker CLI runs on the REMOTE side as the agent
// user against the agent's own socket; the host is never asked to run docker.
//
// The command is re-quoted with the same POSIX single-quote scheme the
// host-context path uses, because it now crosses two shell layers: the agent's
// sshd shell (which parses the docker argv) and the container's `sh -lc`.
func buildAgentImageExecCommand(agentID, userHome, command string, args []string, disclosed bool, imageRef string) string {
	dockerSockPath := fmt.Sprintf("/run/bunker/%s/docker.sock", agentID)
	// GAP-075: TMPDIR is the enforced private /tmp of the agent's session
	// (pam_namespace binds the session's own /tmp instance there). The legacy
	// /run/bunker/<id>/tmp is not an isolation boundary and is no longer
	// advertised as TMPDIR.
	tmpDir := config.IsolationTmpDir
	agentBinPath := filepath.Join(userHome, "bin")
	agentPath := agentBinPath + ":" + agentExecBasePath
	envFile := fmt.Sprintf("/run/bunker/%s/env", agentID)
	sandboxEnv := ""
	if disclosed {
		sandboxEnv = containmentSandboxEnv + " "
	}
	remoteCmd := buildAgentRemoteCmd(command, args)

	// The agent home is bind-mounted at the SAME absolute path and used as the
	// working directory, so paths that are valid in the host context (the
	// agent's home, files an operator just copied in) stay valid in-container.
	// DF-BUNKER-77: the container must be a usable AGENT, not a root jail —
	// the run carries the agent's namespace-resolved identity and the agent
	// runtime directory is bind-mounted at its absolute host path so the env
	// file the shell sources and the rootless docker.sock (DOCKER_HOST) exist
	// inside the container at the same paths as in the host context.
	// DF-BUNKER-77-IMGEXEC: the identity is the AGENT's uid INSIDE the agent's
	// rootless user namespace (--user 0; the host uid is an unmapped id in
	// that namespace — see agentContainerIdentityFlag), DOCKER_HOST is pushed
	// into the container with -e (the outer env(1) reaches only the docker
	// CLI), and the user command runs behind imageInnerSourcePrefix so
	// `bunker env set` injections are visible in-container too. An
	// unresolvable agent user still fails the exec loudly (the old shape
	// silently executed as container root); empty-user images keep the bind
	// plus the socket env.
	if _, ok := agentContainerIdentityFlag(agentID); !ok {
		return "printf %s\\n 'image exec refused: agent user bunker-'" + shellQuoteSingle(agentID) + "' could not be resolved' >&2; exit 1"
	}
	runArgv := containerRunPrefix(disclosed)
	runArgv = append(runArgv, "-v", userHome+":"+userHome, "-w", userHome)
	runArgv = append(runArgv, agentRuntimeDirBind(agentID)...)
	runArgv = applyImageAgentRuntime(runArgv, agentID)
	runArgv = append(runArgv, imageRef, "sh", "-lc",
		shellQuoteSingle(imageInnerSourcePrefix(agentID)+remoteCmd))

	return fmt.Sprintf("unset PATH; set -a; [ -f %s ] && . %s 2>/dev/null; set +a; command -p env %s DOCKER_HOST=unix://%s TMPDIR=%s %ssh -c %s",
		envFile, envFile, shellEnvPATHOperand(agentPath), dockerSockPath, tmpDir, sandboxEnv,
		shellQuoteSingle(strings.Join(runArgv, " ")))
}

// shellQuoteSingle returns s wrapped in single quotes, with embedded single
// quotes escaped for POSIX sh.  Example: hello'world -> 'hello'\\”world'.
func shellQuoteSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// buildAgentRawExecCommand constructs the remote argv for raw mode. The command
// is executed directly by the SSH server without an intermediate shell, so args
// are passed as-is and shell injection/metacharacters are not interpreted.
//
// Raw mode intentionally does NOT source /run/bunker/<id>/env — the env file is
// sourced by the *shell* at the top of buildAgentExecCommand / buildAgentScriptCommand,
// and `bunker env set` is meant for shell-aware commands. Use plain `bunker exec`
// (without --raw) or `bunker exec --script` to see env vars set via `bunker env set`.
func buildAgentRawExecCommand(agentID, userHome, command string, args []string, disclosed bool) []string {
	dockerSockPath := fmt.Sprintf("/run/bunker/%s/docker.sock", agentID)
	// GAP-075: TMPDIR is the enforced private /tmp of the agent's session
	// (pam_namespace binds the session's own /tmp instance there). The legacy
	// /run/bunker/<id>/tmp is not an isolation boundary and is no longer
	// advertised as TMPDIR.
	tmpDir := config.IsolationTmpDir
	agentBinPath := filepath.Join(userHome, "bin")
	agentPath := agentBinPath + ":" + agentExecBasePath
	// sshd's ForceCommand or default shell may still receive a string, but
	// passing a command with args and using ssh's internal exec channel (when
	// the remote shell is not forced) will execve directly. We keep a tiny
	// wrapper here: env(1) so we can set DOCKER_HOST and TMPDIR before the real binary.
	argv := []string{
		"env",
		"PATH=" + agentPath,
		"DOCKER_HOST=unix://" + dockerSockPath,
		"TMPDIR=" + tmpDir,
	}
	// GAP-067 containment disclosure: BUNKER_SANDBOX=1 rides the same env(1)
	// argv as PATH/DOCKER_HOST/TMPDIR. When disclosure is disabled no extra
	// argv element is appended and the argv is identical to pre-GAP-067.
	if disclosed {
		argv = append(argv, containmentSandboxEnv)
	}
	argv = append(argv, command)
	return append(argv, args...)
}

// buildAgentImageRawExecCommand is buildAgentRawExecCommand with the command
// executed inside a fresh container of imageRef (GAP-069). Raw mode keeps its
// no-intermediate-shell contract: the command and args are handed to docker run
// verbatim (`docker run --rm <image> <command> <args...>`) with no sh wrapper,
// so no shell metacharacter is interpreted a layer earlier than it was before.
// The home directory is NOT bind-mounted in raw mode — raw mode never sourced
// the agent env file either; use shell mode when host paths are needed.
func buildAgentImageRawExecCommand(agentID, userHome, command string, args []string, disclosed bool, imageRef string) ([]string, error) {
	dockerSockPath := fmt.Sprintf("/run/bunker/%s/docker.sock", agentID)
	// GAP-075: TMPDIR is the enforced private /tmp of the agent's session
	// (pam_namespace binds the session's own /tmp instance there). The legacy
	// /run/bunker/<id>/tmp is not an isolation boundary and is no longer
	// advertised as TMPDIR.
	tmpDir := config.IsolationTmpDir
	agentBinPath := filepath.Join(userHome, "bin")
	agentPath := agentBinPath + ":" + agentExecBasePath
	argv := []string{
		"env",
		"PATH=" + agentPath,
		"DOCKER_HOST=unix://" + dockerSockPath,
		"TMPDIR=" + tmpDir,
	}
	if disclosed {
		argv = append(argv, containmentSandboxEnv)
	}
	// DF-BUNKER-77: same agent-runtime contract as shell mode — the run carries
	// the agent's namespace-resolved identity and the /run/bunker/<id> bind
	// (docker.sock visible for rootless docker; the env file is inert here
	// because raw mode never sources it, but the socket bind is required and
	// harmless without it). Raw mode's no-intermediate-shell contract is
	// unchanged: docker still receives command+args verbatim after the image
	// ref.
	// DF-BUNKER-77-IMGEXEC: the identity is the agent's uid INSIDE the agent's
	// rootless user namespace (--user 0; the host uid was an unmapped id there
	// — see agentContainerIdentityFlag), and DOCKER_HOST is pushed into the
	// container with -e so `docker` inside a raw exec reaches the agent's own
	// socket without an intermediate shell to source anything.
	if _, ok := agentContainerIdentityFlag(agentID); !ok {
		return nil, errAgentUserUnresolved
	}
	runArgv := containerRunPrefix(disclosed)
	// Raw mode still binds NO home (its no-shell contract never needed host
	// paths); only the agent runtime directory joins the run.
	runArgv = append(runArgv, agentRuntimeDirBind(agentID)...)
	runArgv = applyImageAgentRuntime(runArgv, agentID)
	argv = append(argv, runArgv...)
	argv = append(argv, imageRef, command)
	return argv, nil
}

// buildAgentScriptCommand writes scriptContent to a remote file and returns the
// shell command that executes it. The file is written via ssh heredoc.
func buildAgentScriptCommand(agentID, userHome, scriptContent string, disclosed bool) string {
	dockerSockPath := fmt.Sprintf("/run/bunker/%s/docker.sock", agentID)
	// GAP-075: TMPDIR is the enforced private /tmp of the agent's session
	// (pam_namespace binds the session's own /tmp instance there). The legacy
	// /run/bunker/<id>/tmp is not an isolation boundary and is no longer
	// advertised as TMPDIR.
	tmpDir := config.IsolationTmpDir
	agentBinPath := filepath.Join(userHome, "bin")
	agentPath := agentBinPath + ":" + agentExecBasePath
	scriptPath := testScriptPathOverride
	if scriptPath == "" {
		scriptPath = filepath.Join(userHome, ".bunker", "exec-script.sh")
	}
	envFile := fmt.Sprintf("/run/bunker/%s/env", agentID)
	// GAP-067 containment disclosure: same env(1) injection as the shell
	// exec path. Empty string when disabled — byte-identical output.
	sandboxEnv := ""
	if disclosed {
		sandboxEnv = containmentSandboxEnv + " "
	}
	// Use POSIX heredoc to create + chmod + execute the script in one SSH call.
	// We quote the EOF delimiter to prevent expansion of the script body.
	escaped := strings.ReplaceAll(scriptContent, "'", "'\\''")
	return fmt.Sprintf(
		"mkdir -p %q && cat > %q <<'EOFSCRIPT'\n%s\nEOFSCRIPT\nchmod +x %q && unset PATH; set -a; [ -f %s ] && . %s 2>/dev/null; set +a; command -p env %s DOCKER_HOST=unix://%s TMPDIR=%s %s%q",
		filepath.Dir(scriptPath), scriptPath, escaped, scriptPath, envFile, envFile, shellEnvPATHOperand(agentPath), dockerSockPath, tmpDir, sandboxEnv, scriptPath,
	)
}

// buildAgentImageScriptCommand is buildAgentScriptCommand with the uploaded
// script executed inside a fresh container of imageRef (GAP-069). The upload
// flow is unchanged (heredoc → chmod +x) so the script file still lands in the
// agent's home; only the final invocation is wrapped, and it runs the script by
// PATH inside the container, which is possible because the agent home is
// bind-mounted at the same absolute path.
func buildAgentImageScriptCommand(agentID, userHome, scriptContent string, disclosed bool, imageRef string) string {
	dockerSockPath := fmt.Sprintf("/run/bunker/%s/docker.sock", agentID)
	// GAP-075: TMPDIR is the enforced private /tmp of the agent's session
	// (pam_namespace binds the session's own /tmp instance there). The legacy
	// /run/bunker/<id>/tmp is not an isolation boundary and is no longer
	// advertised as TMPDIR.
	tmpDir := config.IsolationTmpDir
	agentBinPath := filepath.Join(userHome, "bin")
	agentPath := agentBinPath + ":" + agentExecBasePath
	scriptPath := testScriptPathOverride
	if scriptPath == "" {
		scriptPath = filepath.Join(userHome, ".bunker", "exec-script.sh")
	}
	envFile := fmt.Sprintf("/run/bunker/%s/env", agentID)
	sandboxEnv := ""
	if disclosed {
		sandboxEnv = containmentSandboxEnv + " "
	}
	escaped := strings.ReplaceAll(scriptContent, "'", "'\\''")

	// DF-BUNKER-77: the container must be a usable AGENT — the run carries the
	// agent's namespace-resolved identity and the agent runtime directory is
	// bind-mounted at its absolute host path (env + docker.sock visible
	// in-container). An unresolvable agent user fails the exec loudly;
	// empty-user images keep the bind plus the socket env. The upload flow
	// above is untouched.
	// DF-BUNKER-77-IMGEXEC: the identity is the agent's uid INSIDE the agent's
	// rootless user namespace (--user 0; the host uid was an unmapped id there
	// — see agentContainerIdentityFlag), DOCKER_HOST is pushed into the
	// container with -e, and the script runs behind imageInnerSourcePrefix so
	// `bunker env set` injections reach script mode in-container too.
	if _, ok := agentContainerIdentityFlag(agentID); !ok {
		return "printf %s\\n 'image exec refused: agent user bunker-'" + shellQuoteSingle(agentID) + "' could not be resolved' >&2; exit 1"
	}
	runArgv := containerRunPrefix(disclosed)
	runArgv = append(runArgv, "-v", userHome+":"+userHome)
	runArgv = append(runArgv, agentRuntimeDirBind(agentID)...)
	runArgv = applyImageAgentRuntime(runArgv, agentID)
	runArgv = append(runArgv, imageRef, "sh", shellQuoteSingle("set -e; "+imageInnerSourcePrefix(agentID)+". "+shellQuoteSingle(scriptPath)))

	return fmt.Sprintf(
		"mkdir -p %q && cat > %q <<'EOFSCRIPT'\n%s\nEOFSCRIPT\nchmod +x %q && unset PATH; set -a; [ -f %s ] && . %s 2>/dev/null; set +a; command -p env %s DOCKER_HOST=unix://%s TMPDIR=%s %s%s",
		filepath.Dir(scriptPath), scriptPath, escaped, scriptPath, envFile, envFile, shellEnvPATHOperand(agentPath), dockerSockPath, tmpDir, sandboxEnv,
		strings.Join(runArgv, " "),
	)
}

// buildExecSSHCommand returns an exec.Cmd that runs buildAgentExecCommand
// inside the agent via ssh.  The remote script is passed as a single quoted
// "sh -c '...'" argument to OpenSSH so that multi-token commands such as
// "docker version" are not misparsed by the inner shell.
func buildExecSSHCommand(ctx context.Context, agentID, sshKeyPath, userHome, command string, args []string, disclosed bool) *exec.Cmd {
	wrappedCmd := buildAgentExecCommand(agentID, userHome, command, args, disclosed)
	sshRemoteCmd := fmt.Sprintf("sh -c %s", shellQuoteSingle(wrappedCmd))
	return buildSSHBaseCommand(ctx, agentID, sshKeyPath, sshRemoteCmd)
}

// buildExecSSHRawCommand returns an exec.Cmd that runs command+args directly
// without a shell wrapper. Each arg is passed as a separate ssh argument; sshd
// will attempt to exec the requested program directly.
func buildExecSSHRawCommand(ctx context.Context, agentID, sshKeyPath, userHome, command string, args []string, disclosed bool) *exec.Cmd {
	remoteArgv := buildAgentRawExecCommand(agentID, userHome, command, args, disclosed)
	return buildSSHBaseCommand(ctx, agentID, sshKeyPath, remoteArgv...)
}

// buildExecSSHScriptCommand returns an exec.Cmd that uploads scriptContent via
// heredoc and executes it on the agent.
func buildExecSSHScriptCommand(ctx context.Context, agentID, sshKeyPath, userHome, scriptContent string, disclosed bool) *exec.Cmd {
	wrappedCmd := buildAgentScriptCommand(agentID, userHome, scriptContent, disclosed)
	sshRemoteCmd := fmt.Sprintf("sh -c %s", shellQuoteSingle(wrappedCmd))
	return buildSSHBaseCommand(ctx, agentID, sshKeyPath, sshRemoteCmd)
}

// DF-BUNKER-27: the seams through which ExecAgent obtains the command it runs.
// Tests substitute these to drive the real handler with a local command; the
// defaults are the existing builders, and the call site keeps selecting them by
// exactly the same raw/script/plain conditions as before, so the production
// command bytes are unchanged.
var (
	execSSHCommandBuilder       = buildExecSSHCommandImage
	execSSHRawCommandBuilder    = buildExecSSHRawCommandImage
	execSSHScriptCommandBuilder = buildExecSSHScriptCommandImage
	// SURF-012: the persistent-container seams. Like the three above, the
	// defaults are the production builders and tests substitute them to drive
	// the real handler without sshing anywhere.
	execSSHPersistentBuilder        = buildExecSSHPersistentImage
	execSSHPersistentScriptBuilder  = buildExecSSHPersistentScriptImage
	execSSHPersistentListBuilder    = buildExecSSHPersistentList
	execSSHPersistentCleanupBuilder = buildExecSSHPersistentCleanup
)

// The *Image variants below are the GAP-069 exec path: when the agent record
// carries an image-spec ref, the user command runs inside a fresh container of
// that image (through the agent's own rootless dockerd) instead of in the bare
// host user context. An EMPTY imageRef delegates to the original builder
// unchanged, so an agent spawned without an image spec keeps the exact
// pre-GAP-069 command — the delegation is what makes that byte-identity
// structural rather than a promise.

// buildExecSSHCommandImage is buildExecSSHCommand for an image-backed agent.
func buildExecSSHCommandImage(ctx context.Context, agentID, sshKeyPath, userHome, command string, args []string, disclosed bool, imageRef string) *exec.Cmd {
	if imageRef == "" {
		return buildExecSSHCommand(ctx, agentID, sshKeyPath, userHome, command, args, disclosed)
	}
	wrappedCmd := buildAgentImageExecCommand(agentID, userHome, command, args, disclosed, imageRef)
	sshRemoteCmd := fmt.Sprintf("sh -c %s", shellQuoteSingle(wrappedCmd))
	return buildSSHBaseCommand(ctx, agentID, sshKeyPath, sshRemoteCmd)
}

// buildExecSSHRawCommandImage is buildExecSSHRawCommand for an image-backed agent.
func buildExecSSHRawCommandImage(ctx context.Context, agentID, sshKeyPath, userHome, command string, args []string, disclosed bool, imageRef string) *exec.Cmd {
	if imageRef == "" {
		return buildExecSSHRawCommand(ctx, agentID, sshKeyPath, userHome, command, args, disclosed)
	}
	remoteArgv, err := buildAgentImageRawExecCommand(agentID, userHome, command, args, disclosed, imageRef)
	if err != nil {
		return exec.CommandContext(ctx, "false")
	}
	return buildSSHBaseCommand(ctx, agentID, sshKeyPath, remoteArgv...)
}

// buildExecSSHScriptCommandImage is buildExecSSHScriptCommand for an image-backed agent.
func buildExecSSHScriptCommandImage(ctx context.Context, agentID, sshKeyPath, userHome, scriptContent string, disclosed bool, imageRef string) *exec.Cmd {
	if imageRef == "" {
		return buildExecSSHScriptCommand(ctx, agentID, sshKeyPath, userHome, scriptContent, disclosed)
	}
	wrappedCmd := buildAgentImageScriptCommand(agentID, userHome, scriptContent, disclosed, imageRef)
	sshRemoteCmd := fmt.Sprintf("sh -c %s", shellQuoteSingle(wrappedCmd))
	return buildSSHBaseCommand(ctx, agentID, sshKeyPath, sshRemoteCmd)
}

// buildSSHBaseCommand builds the common ssh command with the given remote args.
func buildSSHBaseCommand(ctx context.Context, agentID, sshKeyPath string, remoteArgs ...string) *exec.Cmd {
	args := []string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=10",
		"-i", sshKeyPath,
		fmt.Sprintf("bunker-%s@localhost", agentID),
	}
	args = append(args, remoteArgs...)
	return exec.CommandContext(ctx, "ssh", args...)
}

// agentService implements bunkerv1connect.AgentHandler.
type agentService struct {
	logger     *slog.Logger
	tracker    *resource.Tracker
	heartbeats heartbeatManager
	// peaks is the GAP-121 daemon-observed usage peak tracker (nil when the
	// daemon is unwired or a test builds the service by hand).
	peaks *resource.PeakTracker
}

// GetInfo returns info about the authenticated agent.
func (s *agentService) GetInfo(ctx context.Context, req *connect.Request[v1.GetInfoRequest]) (*connect.Response[v1.GetInfoResponse], error) {
	// Extract agent_id from the auth context (JWT claims or scoped sub-key).
	agentID := ""
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims.AgentID != "" {
		agentID = claims.AgentID
	}

	resp := &v1.GetInfoResponse{
		Status: "running",
	}
	if agentID != "" {
		resp.AgentId = agentID
		// If we have a tracker record, populate more fields
		if rec := s.tracker.Get(agentID); rec != nil {
			status := rec.Status
			if status == "" {
				status = "running"
			}
			resp.Status = status
			resp.PublicUrl = rec.PublicURL
			resp.ExpiresAt = rec.ExpiresAt.Format(time.RFC3339)
			if rec.Limits != nil {
				resp.Limits = rec.Limits
			}
		}
	}
	return connect.NewResponse(resp), nil
}

// Metrics returns resource usage for the authenticated agent. The handler is
// scoped like GetInfo and Heartbeat: a scoped sub-key (claims carry an
// agent_id) may only read its OWN agent — a foreign agent id is a 403, and an
// unknown id is a 404. Unlike the old implementation, a nonexistent agent
// never yields a fabricated "running" record with host-level fallback data.
func (s *agentService) Metrics(ctx context.Context, req *connect.Request[v1.AgentMetricsRequest]) (*connect.Response[v1.AgentMetricsResponse], error) {
	// Extract agent_id from the auth context (JWT claims or scoped sub-key),
	// mirroring GetInfo.
	agentID := ""
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims.AgentID != "" {
		agentID = claims.AgentID
	}

	// Scoped sub-key: the requested agent id must match the caller's own
	// agent id. Mirrors the sub-key scoping used by GetInfo (via claims) and
	// the explicit foreign-id rejection in the Heartbeat tests.
	if agentID != "" && req.Msg.AgentId != agentID {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("agent %q is not owned by caller", req.Msg.AgentId))
	}

	// Existence check via the tracker (same pattern as Heartbeat and
	// bunkerdService.AgentMetrics): a nonexistent id is CodeNotFound — never
	// host-fallback data with a fabricated "running" status.
	rec := s.tracker.Get(req.Msg.AgentId)
	if rec == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q not found", req.Msg.AgentId))
	}

	resp := &v1.AgentMetricsResponse{
		AgentId: rec.AgentID,
		Status:  rec.Status,
	}
	if resp.Status == "" {
		resp.Status = "running"
	}
	if rec.Limits != nil {
		resp.MemoryLimitBytes = rec.Limits.MemoryMaxBytes
		// DF-BUNKER-54: same PER-FILE size cap as AgentMetrics — disk_limit_bytes
		// is echoed LimitFSIZE/RLIMIT_FSIZE, not a total-disk limit. See
		// bunkerdService.AgentMetrics for the wire-compatibility rationale.
		resp.DiskLimitBytes = rec.Limits.DiskMaxBytes
	}
	// Read the agent's own cgroup metrics when the agent user resolves
	// (best-effort, same degradation rules as bunkerdService.AgentMetrics);
	// otherwise fall back to host-level metrics, flagged via
	// HostLevelFallback so callers know these are HOST values.
	uid := 0
	userResolved := true
	if u, err := user.Lookup("bunker-" + rec.AgentID); err == nil {
		if parsedUID, err := strconv.Atoi(u.Uid); err == nil {
			uid = parsedUID
		} else {
			userResolved = false
			s.logger.Warn("agent user UID parse failed; metrics will fall back to host level",
				"agent_id", rec.AgentID, "error", err)
		}
	} else {
		userResolved = false
		s.logger.Warn("agent user lookup failed; metrics will fall back to host level",
			"agent_id", rec.AgentID, "error", err)
	}
	if userResolved {
		if metrics, err := resource.ReadAgentCgroupMetrics(uid, rec.AgentID); err == nil {
			resp.CpuUsagePercent = metrics.CPUUsagePercent
			resp.MemoryUsedBytes = metrics.MemoryUsedBytes
			resp.HostLevelFallback = metrics.HostLevelFallback
		}
	} else {
		// Unknown agent user: never attempt a user-0.slice read as if it were
		// a valid agent cgroup. Read host-level metrics directly and flag the
		// fallback so callers can warn that these are HOST values.
		if metrics, err := resource.ReadCgroupMetrics(); err == nil {
			resp.CpuUsagePercent = metrics.CPUUsagePercent
			resp.MemoryUsedBytes = metrics.MemoryUsedBytes
			resp.HostLevelFallback = true
		}
	}
	// GAP-121: the agent's own resource-ceiling events + peaks. Serving them
	// here too (not only on the master-gated Bunkerd.AgentMetrics) is what
	// lets an agent answer "was I OOM-killed?" about itself; the ownership
	// guard above already confined this call to the caller's own agent.
	eventsUID := uid
	if !userResolved {
		eventsUID = -1
	}
	fillAgentResourceEvents(resp, eventsUID, rec.AgentID, s.peaks, s.logger)
	return connect.NewResponse(resp), nil
}

// Heartbeat sends a heartbeat from the authenticated agent.
func (s *agentService) Heartbeat(ctx context.Context, req *connect.Request[v1.HeartbeatAgentRequest]) (*connect.Response[v1.HeartbeatAgentResponse], error) {
	// SEC-07 / GAP-131: same ownership rule as Metrics — an agent-scoped
	// credential (JWT or scoped sub-key) may only heartbeat its OWN agent.
	// Extending a PEER's expiry keeps a foreign agent alive past the expiry
	// its owner intended. An empty claims AgentID (master / static token)
	// may heartbeat any agent.
	//
	// Unlike bunkerdService.HeartbeatAgent this handler sits on the Agent
	// service, which is deliberately mounted with the permissive interceptor
	// that ACCEPTS agent-scoped sub-keys — so this guard is load-bearing here,
	// not defense in depth.
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims.AgentID != "" && claims.AgentID != req.Msg.AgentId {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("agent %q is not owned by caller", req.Msg.AgentId))
	}
	// Routed through the agent manager so the durable registry sees the
	// extension (GAP-070); falls back to the tracker when unwired.
	if s.heartbeats != nil {
		rec, err := s.heartbeats.Heartbeat(req.Msg.AgentId, 6*time.Hour)
		if err != nil {
			return nil, connect.NewError(connect.CodeNotFound, err)
		}
		return connect.NewResponse(&v1.HeartbeatAgentResponse{
			AgentId:      req.Msg.AgentId,
			ExpiresAt:    rec.ExpiresAt.Format(time.RFC3339),
			Acknowledged: true,
		}), nil
	}
	rec := s.tracker.Get(req.Msg.AgentId)
	if rec == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent %q not found", req.Msg.AgentId))
	}
	// Extend TTL on heartbeat; never SHRINK a longer expiry (same rule as
	// bunkerdService.HeartbeatAgent — a heartbeat must not reset a 720h
	// agent back to the 6h default).
	candidate := time.Now().Add(6 * time.Hour)
	if candidate.After(rec.ExpiresAt) {
		rec.ExpiresAt = candidate
	}
	return connect.NewResponse(&v1.HeartbeatAgentResponse{
		AgentId:      req.Msg.AgentId,
		ExpiresAt:    rec.ExpiresAt.Format(time.RFC3339),
		Acknowledged: true,
	}), nil
}

// agentDiskUsage walks the agent's home directory and returns the total
// bytes consumed. Returns 0 on error (best-effort).
func agentDiskUsage(agentID string) uint64 {
	homeDir := fmt.Sprintf("/home/bunker-%s", agentID)
	var total uint64
	filepath.WalkDir(homeDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // best-effort: skip inaccessible paths
		}
		if !d.IsDir() {
			if info, infoErr := d.Info(); infoErr == nil {
				total += uint64(info.Size())
			}
		}
		return nil
	})
	return total
}

// countDockerSockets counts the number of docker socket files in /run/bunker/*/docker.sock.
// This is a proxy for the number of running dockerd instances.
func countDockerSockets() uint32 {
	entries, err := os.ReadDir("/run/bunker")
	if err != nil {
		return 0
	}
	var count uint32
	for _, entry := range entries {
		if entry.IsDir() {
			sockPath := filepath.Join("/run/bunker", entry.Name(), "docker.sock")
			if info, statErr := os.Stat(sockPath); statErr == nil && info.Mode()&os.ModeSocket != 0 {
				count++
			}
		}
	}
	return count
}

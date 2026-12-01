// Package registry implements the durable, append-only agent lifecycle
// store for bunkerd (GAP-070).
//
// The registry is a line-oriented JSONL event log at
// /var/lib/bunkerd/agents.jsonl by default (mode 0600). Every lifecycle
// change — spawn, heartbeat, destroy — is appended as one JSON object per
// line and fsync'd. The daemon replays the log at startup to rebuild the
// set of live agents before it serves traffic or starts TTL reaping.
//
// Design notes:
//
//   - Rotation is size-capped at MaxBytes (default 5 MiB) with MaxBackups
//     (default 3) rotated files (agents.jsonl.1 … agents.jsonl.3). Replay
//     reads the rotated files oldest-first, then the active file.
//   - Parsing is tolerant: a malformed complete line is logged and skipped,
//     and a partial FINAL line (a torn append) is ignored, so one bad byte
//     never hides the rest of the log.
//   - Writes hold an advisory cross-process flock on agents.jsonl.lock, which
//     `bunker registry compact` also takes — compaction is therefore
//     serialized against daemon spawn/destroy writes.
//   - Compaction rewrites the active file to exactly one current-state
//     record per live agent plus a single bounded "known" index line that
//     preserves the previously-known-but-destroyed agent IDs needed to make
//     a repeated destroy idempotent.
package registry

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// Event kinds written to the log.
const (
	// KindSpawn records a new live agent together with the persisted
	// metadata needed to adopt it after a relaunch (port range, limits,
	// key paths, expiry). A spawn record for an agent that is later
	// destroyed is a stale lifecycle event and is dropped by compaction.
	KindSpawn = "spawn"
	// KindHeartbeat extends an agent's expiry (never shrinks it).
	KindHeartbeat = "heartbeat"
	// KindDestroy removes an agent from the live set and adds it to the
	// known-ID set so a repeated destroy stays idempotent.
	KindDestroy = "destroy"
	// KindRefusal records a destroy REFUSAL against a live agent
	// (DF-BUNKER-63): the manager refused to delete it (live-process gate or
	// home-retention) and the TTL reaper must back off instead of retrying
	// every minute. The refusal state rides the agent's live record until a
	// successful destroy or a fresh spawn supersedes it.
	KindRefusal = "refusal"
	// KindToolsObservation records the latest bounded in-agent tool census.
	KindToolsObservation = "tools_observation"
	// KindKnown is a compaction-only index carrying the bounded list of
	// previously-known agent IDs (most recent last).
	KindKnown = "known"
)

// Defaults for the durable registry.
const (
	// DefaultPath is the production registry location.
	DefaultPath = "/var/lib/bunkerd/agents.jsonl"
	// DefaultMaxBytes caps the active file at 5 MiB before rotation.
	DefaultMaxBytes int64 = 5 << 20
	// DefaultMaxBackups is the number of rotated files kept (.1 … .3).
	DefaultMaxBackups = 3
	// DefaultKnownIDCap bounds the known-ID index written by compaction.
	// 10000 IDs of 63 bytes worst case is ~640 KiB, comfortably inside the
	// 5 MiB active-file cap.
	DefaultKnownIDCap = 10000
)

// Event is one line of the registry log.
type Event struct {
	TS      string `json:"ts"`
	Kind    string `json:"kind"`
	AgentID string `json:"agent_id,omitempty"`

	// Current-state fields (spawn / heartbeat).
	Status    string             `json:"status,omitempty"`
	CreatedAt string             `json:"created_at,omitempty"`
	ExpiresAt string             `json:"expires_at,omitempty"`
	PortStart uint32             `json:"port_start,omitempty"`
	PortEnd   uint32             `json:"port_end,omitempty"`
	Limits    *v1.ResourceLimits `json:"limits,omitempty"`

	// Connection metadata persisted so an adopted agent is byte-compatible
	// with a freshly spawned one.
	SSHKeyPath       string `json:"ssh_key_path,omitempty"`
	SSHFSMount       string `json:"sshfs_mount,omitempty"`
	DockerHostTunnel string `json:"docker_host_tunnel,omitempty"`
	PublicURL        string `json:"public_url,omitempty"`
	TailnetIP        string `json:"tailnet_ip,omitempty"`

	// Image is the per-agent customized image ref (GAP-064 image spec) that
	// exec must run inside (GAP-069). Persisted so a replayed or adopted
	// agent keeps the container context its spawn established.
	Image string `json:"image,omitempty"`

	// SpawnImageToolCount is retained as spawn-time provenance, not as the
	// current tools verdict (DOGFOOD-017).
	SpawnImageToolCount *uint32 `json:"spawn_image_tool_count,omitempty"`

	// Latest live in-agent tools census, recorded by the bounded info/list
	// probe. These fields remain absent until a probe completes.
	ObservedToolCount      *uint32 `json:"observed_tool_count,omitempty"`
	ToolsReady             *bool   `json:"tools_ready,omitempty"`
	ToolsObservedAt        string  `json:"tools_observed_at,omitempty"`
	ToolsObservationSource string  `json:"tools_observation_source,omitempty"`
	// MountDriver is the registered mount driver (MOUNT-006) that produced
	// SSHFSMount. Empty on pre-seam records (meaning: the sshfs default).
	// Persisted so a replayed or adopted agent keeps the driver its spawn
	// selected instead of being re-labelled by command-text guessing.
	MountDriver string `json:"mount_driver,omitempty"`

	// Refusal is the destroy-refusal state of a live agent (DF-BUNKER-63).
	// Set only on KindRefusal events; the spawn and destroy paths clear it.
	Refusal *Refusal `json:"refusal,omitempty"`

	// GAP-116 safety-preset reporting: the effective preset name and the
	// resolved systemd knob set the agent was spawned under. Persisted so a
	// replayed or adopted agent keeps reporting its effective set. The
	// property VALUE strings are exactly the drop-in/argv form ("200%",
	// "65536:65536"); Limits already carries the numeric values.
	SafetyPreset    string            `json:"safety_preset,omitempty"`
	UnitProperties  []SystemdProperty `json:"unit_properties,omitempty"`
	SliceProperties []SystemdProperty `json:"slice_properties,omitempty"`

	// NET-BUNKER-010 §5.2: the resolved network-isolation mode and the
	// boundary it actually provides. Persisted so a replayed or adopted
	// agent keeps reporting its mode. Empty mode on a pre-surface record —
	// the three-state vocabulary (explicit / unknown / empty) is preserved
	// by keeping the field omitempty, never defaulting it.
	NetworkMode     string `json:"network_mode,omitempty"`
	NetworkBoundary string `json:"network_boundary,omitempty"`

	// GAP-134 (REQ-E1): the egress policy mode ("open" | "allowlist" |
	// "none") the agent was spawned under. Same omitempty vocabulary
	// preservation as network_mode: absence = pre-GAP-134 record, never
	// defaulted.
	EgressMode string `json:"egress_mode,omitempty"`

	// SURF-020: the persist marking (no-expiry box). omitempty keeps the
	// pre-field vocabulary: absence on a replayed event simply means the
	// agent is not persistent — never a fabricated mark.
	Persistent bool `json:"persistent,omitempty"`

	// KnownIDs is set only on KindKnown index records.
	KnownIDs []string `json:"known_ids,omitempty"`
}

// SystemdProperty is the registry's plain-JSON form of one effective systemd
// knob (GAP-116): NAME + the exact VALUE written to the unit/drop-in.
type SystemdProperty struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Refusal is the destroy-refusal state of one live agent (DF-BUNKER-63). It
// records WHY a destroy refused (status), how many attempts have been made,
// the last error text and the last attempt time — the state the TTL reaper
// reads to back off exponentially instead of retrying every minute, and that
// list/status surfaces to show the agent as destroy-refused rather than
// running-forever.
type Refusal struct {
	// Status is the destroy-path refusal status: "live_processes" or
	// "home_retained" (the manager's StatusLiveProcesses /
	// StatusHomeRetained vocabulary).
	Status string `json:"status"`
	// Attempts counts every refused destroy attempt recorded for the agent.
	Attempts int `json:"attempts"`
	// LastError is the refusal error text of the most recent attempt.
	LastError string `json:"last_error,omitempty"`
	// LastAttemptAt is the wall-clock time of the most recent attempt.
	LastAttemptAt string `json:"last_attempt_at,omitempty"`
}

// Record is the folded current state of one live agent.
type Record struct {
	AgentID          string
	Status           string
	CreatedAt        time.Time
	ExpiresAt        time.Time
	PortStart        uint32
	PortEnd          uint32
	Limits           *v1.ResourceLimits
	SSHKeyPath       string
	SSHFSMount       string
	DockerHostTunnel string
	PublicURL        string
	TailnetIP        string
	Image            string
	// SpawnImageToolCount is retained as spawn-time provenance.
	SpawnImageToolCount *uint32
	// ObservedToolCount and ToolsReady are the latest bounded in-agent census.
	ObservedToolCount      *uint32
	ToolsReady             *bool
	ToolsObservedAt        string
	ToolsObservationSource string
	// MountDriver is the registered mount driver (MOUNT-006) that produced
	// SSHFSMount. Empty = pre-seam record = the sshfs default.
	MountDriver string
	// GAP-116 safety-preset reporting fields; see Event.
	SafetyPreset    string
	UnitProperties  []SystemdProperty
	SliceProperties []SystemdProperty

	// NET-BUNKER-010 §5.2: the resolved network-isolation mode and the
	// boundary it actually provides (see Event — empty mode = pre-surface
	// record, never rendered as shared).
	NetworkMode     string
	NetworkBoundary string

	// GAP-134 (REQ-E1): the egress policy mode the agent was spawned
	// under. Persisted so a replayed or adopted agent keeps reporting (and
	// the egress sweep keeps tracking) its policy. Empty mode = pre-GAP-134
	// record — absence is never rendered as a claim.
	EgressMode string

	// SURF-020: the persist marking rides the record so a replayed or
	// adopted agent keeps its no-expiry marking across daemon restarts.
	Persistent bool

	// Refusal is the folded destroy-refusal state (DF-BUNKER-63); nil when
	// the agent has no refusal on record.
	Refusal *Refusal
}

// Report summarises one replay pass.
type Report struct {
	// Files is the number of log files read (rotated + active).
	Files int
	// Events is the number of well-formed event lines folded.
	Events int
	// Malformed counts complete lines that could not be parsed (skipped).
	Malformed int
	// PartialTail is true when the active file's final line was torn and
	// therefore ignored.
	PartialTail bool
	// Live and Known are the folded set sizes after replay.
	Live  int
	Known int
}

// Options configures Open.
type Options struct {
	Path       string
	MaxBytes   int64
	MaxBackups int
	KnownIDCap int
	Logger     *slog.Logger
}

// Store is the durable agent registry.
type Store struct {
	path       string
	maxBytes   int64
	maxBackups int
	knownCap   int
	logger     *slog.Logger

	mu         sync.Mutex // serializes writers within this process
	live       map[string]*Record
	known      map[string]bool
	knownOrder []string
	last       Report

	// Persistent log handles (QA-BUNKER-43). appendF is the O_APPEND
	// handle event lines are written and fsync'd through; repairF is the
	// separate O_RDWR handle used to inspect and repair a torn tail
	// (ReadAt/WriteAt need explicit offsets, which O_APPEND forbids).
	// Both are opened lazily on first use and reused across appends, so
	// the hot path is one write+fsync on an existing fd instead of a
	// full open/stat/fsync/close cycle per event — under host load that
	// churn amplified a single slow fsync into a 15-minute append stall.
	// Rotation, compaction and the external-replacement check drop them;
	// see dropAppendHandlesLocked and refreshHandlesLocked. Guarded by mu.
	appendF *os.File
	repairF *os.File

	// createdByOpen is true when the ACTIVE log file did not exist before
	// Open ran, so Open fabricated an empty starting state and this daemon
	// knows NOTHING about the host it just booted on. It is provenance, not
	// a replay fact: it is what lets a caller distinguish "the durable state
	// says there are no agents" from "there is no durable state at all".
	// Open (and only Open) sets it, once, from a stat taken BEFORE the
	// O_CREATE; a later Replay/rotation never changes it. A stat that fails
	// for any reason other than a clean not-exist leaves it false rather
	// than reading the failure as "fresh" — and Open then fails on that
	// same path anyway.
	createdByOpen bool
}

// Open opens (creating if needed) the registry at opts.Path and replays it.
func Open(opts Options) (*Store, error) {
	path := opts.Path
	if path == "" {
		path = DefaultPath
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultMaxBytes
	}
	if opts.MaxBackups <= 0 {
		opts.MaxBackups = DefaultMaxBackups
	}
	if opts.KnownIDCap <= 0 {
		opts.KnownIDCap = DefaultKnownIDCap
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("registry: create %s: %w", filepath.Dir(path), err)
	}

	// Provenance, captured BEFORE the O_CREATE below can fabricate the file:
	// a missing active log is the difference between "this daemon's durable
	// state says it has no agents" and "this daemon has no durable state",
	// and only the caller can decide what that difference means. The stat is
	// taken on the ACTIVE file only — rotated backups are replayed by
	// Replay, so a store whose active file was lost but whose backups
	// survive still carries its live set, and the caller sees that set
	// rather than a provenance flag.
	createdNow := false
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		createdNow = true
	}

	// Ensure the active file exists with 0600 so replay and rotation have a
	// defined starting state — and keep the handle: it becomes the store's
	// persistent append handle (QA-BUNKER-43), so the first append does not
	// have to re-open the file.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("registry: open %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		f.Close()
		return nil, fmt.Errorf("registry: chmod %s: %w", path, err)
	}

	s := &Store{
		path:          path,
		maxBytes:      opts.MaxBytes,
		maxBackups:    opts.MaxBackups,
		knownCap:      opts.KnownIDCap,
		logger:        logger,
		live:          make(map[string]*Record),
		known:         make(map[string]bool),
		createdByOpen: createdNow,
		appendF:       f,
	}
	if _, err := s.Replay(); err != nil {
		f.Close()
		return nil, err
	}
	return s, nil
}

// Path returns the active registry file path.
func (s *Store) Path() string { return s.path }

// CreatedThisBoot reports whether the active log file did not exist before
// this Store's Open ran, i.e. whether the durable state was fabricated empty
// at boot rather than read. A true result means the store's (empty) live set
// is NOT evidence that the host has no agents — it is evidence that this
// daemon has no memory of the host — so callers that act destructively on
// "unknown" state MUST treat it as unproven. The flag is captured once, at
// Open, from a stat taken before the file was created, and never changes.
func (s *Store) CreatedThisBoot() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createdByOpen
}

// Report returns the summary of the last replay.
func (s *Store) Report() Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// Replay resets in-memory state and rebuilds it from every log file
// (rotated oldest-first, then the active file).
func (s *Store) Replay() (Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replayLocked()
}

// files returns the log files to replay, oldest first.
func (s *Store) files() []string {
	var out []string
	for i := s.maxBackups; i >= 1; i-- {
		out = append(out, fmt.Sprintf("%s.%d", s.path, i))
	}
	return append(out, s.path)
}

func (s *Store) replayLocked() (Report, error) {
	rep := Report{}
	live := make(map[string]*Record)
	known := make(map[string]bool)
	var knownOrder []string

	for _, path := range s.files() {
		f, err := os.Open(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return rep, fmt.Errorf("registry: read %s: %w", path, err)
		}
		rep.Files++
		br := bufio.NewReaderSize(f, 64*1024)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				// Torn final line (no newline) or EOF: a partial line is
				// never a complete event, so it is ignored, not parsed.
				if line != "" {
					rep.PartialTail = true
				}
				break
			}
			text := strings.TrimSpace(line)
			if text == "" {
				continue
			}
			var ev Event
			if uerr := json.Unmarshal([]byte(text), &ev); uerr != nil {
				rep.Malformed++
				s.logger.Warn("registry: skipping malformed line", "file", path, "error", uerr)
				continue
			}
			rep.Events++
			// Later events win: replay is a fold in file order.
			switch ev.Kind {
			case KindSpawn:
				if ev.AgentID == "" {
					rep.Malformed++
					s.logger.Warn("registry: skipping spawn without agent_id", "file", path)
					continue
				}
				live[ev.AgentID] = eventToRecord(&ev)
				delete(known, ev.AgentID)
				knownOrder = removeString(knownOrder, ev.AgentID)
			case KindHeartbeat:
				if rec, ok := live[ev.AgentID]; ok {
					if rec.Status == "" {
						rec.Status = ev.Status
					}
					if t := ev.ExpiresAt; t != "" {
						if ts, perr := time.Parse(time.RFC3339, t); perr == nil {
							rec.ExpiresAt = ts
						}
					}
					if ev.Status != "" {
						rec.Status = ev.Status
					}
					// A heartbeat for a live record keeps connection metadata.
					if ev.PublicURL != "" {
						rec.PublicURL = ev.PublicURL
					}
					if ev.TailnetIP != "" {
						rec.TailnetIP = ev.TailnetIP
					}
				}
			case KindDestroy:
				delete(live, ev.AgentID)
				if ev.AgentID != "" && !known[ev.AgentID] {
					known[ev.AgentID] = true
					knownOrder = append(knownOrder, ev.AgentID)
				}
			case KindToolsObservation:
				if rec, ok := live[ev.AgentID]; ok {
					rec.ObservedToolCount = ev.ObservedToolCount
					rec.ToolsReady = ev.ToolsReady
					rec.ToolsObservedAt = ev.ToolsObservedAt
					rec.ToolsObservationSource = ev.ToolsObservationSource
				}
			case KindRefusal:
				// DF-BUNKER-63: a refusal folds INTO the agent's live record
				// so the backoff state survives a restart. An agent the
				// registry does not know as live cannot carry a refusal (the
				// spawn's durability gate guarantees a live record exists
				// before any destroy can refuse against it); such a stray
				// event is skipped as malformed, never folded silently.
				rec, ok := live[ev.AgentID]
				if !ok || ev.AgentID == "" {
					rep.Malformed++
					s.logger.Warn("registry: skipping refusal for unknown agent", "file", path, "agent_id", ev.AgentID)
					continue
				}
				if ev.Refusal == nil {
					// A refusal event with no payload is malformed too —
					// nothing to fold.
					rep.Malformed++
					s.logger.Warn("registry: skipping refusal without payload", "file", path, "agent_id", ev.AgentID)
					continue
				}
				rec.Refusal = ev.Refusal
			case KindKnown:
				for _, id := range ev.KnownIDs {
					if id == "" || known[id] {
						continue
					}
					known[id] = true
					knownOrder = append(knownOrder, id)
				}
			default:
				rep.Malformed++
				s.logger.Warn("registry: skipping unknown event kind", "file", path, "kind", ev.Kind)
			}
		}
		if cerr := f.Close(); cerr != nil {
			return rep, fmt.Errorf("registry: close %s: %w", path, cerr)
		}
	}

	// Drop IDs that came back to life so the known index stays disjoint
	// from the live set, then trim the index to its documented bound.
	knownOrder = trimKnown(knownOrder, known, live, s.knownCap)
	rep.Live = len(live)
	rep.Known = len(knownOrder)

	s.live = live
	s.known = known
	s.knownOrder = knownOrder
	s.last = rep
	if rep.Malformed > 0 || rep.PartialTail {
		s.logger.Warn("registry: replay tolerated damaged input",
			"malformed", rep.Malformed, "partial_tail", rep.PartialTail, "live", rep.Live)
	}
	return rep, nil
}

// Live returns the live records sorted by agent ID.
func (s *Store) Live() []*Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Record, 0, len(s.live))
	for _, rec := range s.live {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AgentID < out[j].AgentID })
	return out
}

// Get returns the live record for agentID, or nil.
func (s *Store) Get(agentID string) *Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live[agentID]
}

// Known reports whether agentID is (or was) known to the registry. It is
// true for live agents and for destroyed agents still inside the bounded
// known-ID index — this is what makes a repeated destroy idempotent while a
// never-seen ID still reports not_found.
func (s *Store) Known(agentID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.live[agentID]; ok {
		return true
	}
	return s.known[agentID]
}

func (s *Store) EventCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last.Events
}

// LiveCount returns the number of live agents.
func (s *Store) LiveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.live)
}

// KnownCount returns the number of remembered (destroyed) agent IDs.
func (s *Store) KnownCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.knownOrder)
}

// AppendSpawn persists a live agent's full current state.
func (s *Store) AppendSpawn(rec *Record) error {
	if rec == nil || rec.AgentID == "" {
		return fmt.Errorf("registry: spawn event requires an agent_id")
	}
	ev := Event{
		TS:               time.Now().UTC().Format(time.RFC3339),
		Kind:             KindSpawn,
		AgentID:          rec.AgentID,
		Status:           rec.Status,
		CreatedAt:        formatTime(rec.CreatedAt),
		ExpiresAt:        formatTime(rec.ExpiresAt),
		PortStart:        rec.PortStart,
		PortEnd:          rec.PortEnd,
		Limits:           rec.Limits,
		SSHKeyPath:       rec.SSHKeyPath,
		SSHFSMount:       rec.SSHFSMount,
		DockerHostTunnel: rec.DockerHostTunnel,
		PublicURL:        rec.PublicURL,
		TailnetIP:        rec.TailnetIP,
		Image:            rec.Image,
		// DOGFOOD-017: the spawn's delivered-set tool count rides the spawn
		// event so a replayed/adopted agent keeps reporting what its image
		// was built with (and a pre-field record stays unknown).
		SpawnImageToolCount: rec.SpawnImageToolCount,
		// MOUNT-006: the mount driver rides the spawn event so a replayed
		// agent keeps the driver its spawn selected.
		MountDriver: rec.MountDriver,
		// GAP-116: the effective preset and knob set ride the spawn event so
		// a replayed agent keeps reporting what it was spawned with.
		SafetyPreset:    rec.SafetyPreset,
		UnitProperties:  rec.UnitProperties,
		SliceProperties: rec.SliceProperties,
		// NET-BUNKER-010 §5.2: the mode + boundary ride the spawn event so a
		// replayed agent keeps reporting the boundary actually provided.
		NetworkMode:     rec.NetworkMode,
		NetworkBoundary: rec.NetworkBoundary,
		// GAP-134: the egress policy rides the spawn event so a replayed
		// agent keeps reporting (and the sweep keeps tracking) it.
		EgressMode: rec.EgressMode,
		// SURF-020: the persist marking rides the spawn event so a
		// replayed agent keeps its no-expiry marking across restarts.
		Persistent:             rec.Persistent,
		ObservedToolCount:      rec.ObservedToolCount,
		ToolsReady:             rec.ToolsReady,
		ToolsObservedAt:        rec.ToolsObservedAt,
		ToolsObservationSource: rec.ToolsObservationSource,
	}
	return s.append(ev, func() {
		clone := *rec
		clone.Refusal = nil // a fresh spawn supersedes any stale refusal
		s.live[rec.AgentID] = &clone
		if s.known[rec.AgentID] {
			delete(s.known, rec.AgentID)
			s.knownOrder = removeString(s.knownOrder, rec.AgentID)
		}
	})
}

// AppendToolsObservation persists the latest bounded in-agent tools census.
func (s *Store) AppendToolsObservation(agentID string, count *uint32, ready *bool, observedAt time.Time, source string) error {
	if agentID == "" {
		return fmt.Errorf("registry: tools observation requires an agent_id")
	}
	ev := Event{
		TS:                     time.Now().UTC().Format(time.RFC3339),
		Kind:                   KindToolsObservation,
		AgentID:                agentID,
		ObservedToolCount:      count,
		ToolsReady:             ready,
		ToolsObservedAt:        formatTime(observedAt),
		ToolsObservationSource: source,
	}
	return s.append(ev, func() {
		if rec, ok := s.live[agentID]; ok {
			rec.ObservedToolCount = count
			rec.ToolsReady = ready
			rec.ToolsObservedAt = formatTime(observedAt)
			rec.ToolsObservationSource = source
		}
	})
}

// AppendHeartbeat persists a TTL extension for a live agent. A heartbeat for
// an agent the registry does not know as live is a no-op (the in-memory
// tracker remains the source of truth for what is running right now).
func (s *Store) AppendHeartbeat(agentID string, expiresAt time.Time, status string) error {
	if agentID == "" {
		return fmt.Errorf("registry: heartbeat event requires an agent_id")
	}
	ev := Event{
		TS:        time.Now().UTC().Format(time.RFC3339),
		Kind:      KindHeartbeat,
		AgentID:   agentID,
		Status:    status,
		ExpiresAt: formatTime(expiresAt),
	}
	return s.append(ev, func() {
		if rec, ok := s.live[agentID]; ok {
			rec.ExpiresAt = expiresAt
			if status != "" {
				rec.Status = status
			}
		}
	})
}

// AppendDestroy records that agentID is no longer live. It is idempotent:
// destroying an already-destroyed agent appends nothing new and only
// refreshes the known-ID index order.
func (s *Store) AppendDestroy(agentID string) error {
	if agentID == "" {
		return fmt.Errorf("registry: destroy event requires an agent_id")
	}
	wasLive := false
	s.mu.Lock()
	_, wasLive = s.live[agentID]
	alreadyKnown := s.known[agentID]
	s.mu.Unlock()
	if !wasLive && alreadyKnown {
		return nil // repeated destroy of a known-destroyed agent: nothing to write
	}
	ev := Event{
		TS:      time.Now().UTC().Format(time.RFC3339),
		Kind:    KindDestroy,
		AgentID: agentID,
	}
	return s.append(ev, func() {
		delete(s.live, agentID)
		if !s.known[agentID] {
			s.known[agentID] = true
			s.knownOrder = append(s.knownOrder, agentID)
		}
		s.knownOrder = trimKnown(s.knownOrder, s.known, s.live, s.knownCap)
	})
}

// AppendRefusal folds a destroy REFUSAL into agentID's live record
// (DF-BUNKER-63). The TTL reaper reads the folded state to back off
// exponentially instead of retrying every minute, and the CLI's list/info
// surfaces read it to report the agent as destroy-refused. The event carries
// the FULL refusal payload (status, attempts, last error, last attempt time)
// so replay reconstructs it exactly. An agent the registry does not know as
// live is a caller error: the append fails loudly rather than fabricating
// durable state for an agent that does not exist.
func (s *Store) AppendRefusal(agentID string, refusal *Refusal) error {
	if agentID == "" {
		return fmt.Errorf("registry: refusal event requires an agent_id")
	}
	if refusal == nil {
		return fmt.Errorf("registry: refusal event requires a refusal payload")
	}
	s.mu.Lock()
	_, wasLive := s.live[agentID]
	s.mu.Unlock()
	if !wasLive {
		return fmt.Errorf("registry: refusal event for unknown agent %q", agentID)
	}
	ev := Event{
		TS:      time.Now().UTC().Format(time.RFC3339),
		Kind:    KindRefusal,
		AgentID: agentID,
		Refusal: refusal,
	}
	return s.append(ev, func() {
		if rec, ok := s.live[agentID]; ok {
			clone := *refusal
			rec.Refusal = &clone
		}
	})
}

// RefusalOf returns a copy of agentID's folded refusal state, or nil when the
// agent carries none (unknown agent, no refusal recorded, or an empty
// payload). The caller gets a copy so the folded record cannot be mutated
// behind the store's back.
func (s *Store) RefusalOf(agentID string) *Refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.live[agentID]
	if !ok || rec.Refusal == nil {
		return nil
	}
	clone := *rec.Refusal
	return &clone
}

// Forget drops agentID from both the live set and the known-ID index, used
// by reconciliation for records that must not be resurrected (never observed
// as a system user and explicitly discarded). Replay after a Forget no
// longer reports the ID as known.
func (s *Store) Forget(agentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.live, agentID)
	delete(s.known, agentID)
	s.knownOrder = removeString(s.knownOrder, agentID)
}

// append serializes, locks, rotates if needed, writes and fsyncs one event.
// Durability contract (QA-BUNKER-43): every event line is fsync'd exactly
// once before append returns, through the store's persistent O_APPEND
// handle — the handle reuse removes the per-append open/close and the
// per-append torn-tail repair open, not the sync.
func (s *Store) append(ev Event, apply func()) error {
	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("registry: marshal %s event: %w", ev.Kind, err)
	}
	line = append(line, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()

	unlock, err := s.lockCrossProcess()
	if err != nil {
		return err
	}
	defer unlock()

	if err := s.terminatePartialLineLocked(); err != nil {
		return err
	}
	if err := s.rotateIfNeededLocked(int64(len(line))); err != nil {
		return err
	}
	// Another process (e.g. `bunker registry compact`) may have replaced
	// the active file since our last append; the flock serializes the
	// writers but does not keep our handle pointing at the same inode.
	// A replaced file is detected here and the handles are re-established
	// against the new active file.
	if err := s.refreshHandlesLocked(); err != nil {
		return err
	}

	if _, err := s.appendF.Write(line); err != nil {
		s.dropAppendHandlesLocked()
		return fmt.Errorf("registry: append %s event: %w", ev.Kind, err)
	}
	if err := s.appendF.Sync(); err != nil {
		s.dropAppendHandlesLocked()
		return fmt.Errorf("registry: sync %s: %w", s.path, err)
	}
	if apply != nil {
		apply()
	}
	s.last.Events++
	return nil
}

// appendHandleLocked returns the persistent O_APPEND handle for the active
// log, opening it lazily (a zero-value Store — the lock-helper test builds
// one directly — never appends, so a nil handle outside append is fine).
// Caller holds s.mu (and the cross-process lock).
func (s *Store) appendHandleLocked() (*os.File, error) {
	if s.appendF != nil {
		return s.appendF, nil
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("registry: open %s: %w", s.path, err)
	}
	if err := os.Chmod(s.path, 0o600); err != nil {
		f.Close()
		return nil, fmt.Errorf("registry: chmod %s: %w", s.path, err)
	}
	s.appendF = f
	return f, nil
}

// repairHandleLocked returns the persistent O_RDWR handle used to inspect
// and repair a torn tail. ReadAt/WriteAt need explicit offsets, which an
// O_APPEND handle forbids (WriteAt on it returns ErrInvalid), so the repair
// path keeps its own handle. Caller holds s.mu (and the cross-process lock).
func (s *Store) repairHandleLocked() (*os.File, error) {
	if s.repairF != nil {
		return s.repairF, nil
	}
	f, err := os.OpenFile(s.path, os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	s.repairF = f
	return f, nil
}

// dropAppendHandlesLocked closes and forgets the persistent handles. Used
// when the active file is replaced (rotation, compaction) or a write/sync
// fails, so the next append re-establishes them. Close errors are logged,
// not returned: the handle is discarded either way and the next open
// surfaces any real problem. Caller holds s.mu.
func (s *Store) dropAppendHandlesLocked() {
	if s.appendF != nil {
		if err := s.appendF.Close(); err != nil {
			s.logger.Warn("registry: closing append handle", "path", s.path, "error", err)
		}
		s.appendF = nil
	}
	if s.repairF != nil {
		if err := s.repairF.Close(); err != nil {
			s.logger.Warn("registry: closing repair handle", "path", s.path, "error", err)
		}
		s.repairF = nil
	}
}

// refreshHandlesLocked re-establishes the persistent handles when the active
// log file was replaced out from under them (rotation here, compaction in
// another process). Identity is checked between the current handle's fd and
// a fresh stat of the path; a missing file counts as replaced (rotation or
// compaction may have just unlinked it and the next handle open recreates
// it). Caller holds s.mu (and the cross-process lock).
func (s *Store) refreshHandlesLocked() error {
	if s.appendF == nil {
		_, err := s.appendHandleLocked()
		return err
	}
	hInfo, err := s.appendF.Stat()
	if err != nil {
		// The handle itself is dead (file unlinked mid-flight); rebuild.
		s.dropAppendHandlesLocked()
		_, err := s.appendHandleLocked()
		return err
	}
	pInfo, statErr := os.Stat(s.path)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("registry: stat %s: %w", s.path, statErr)
	}
	if errors.Is(statErr, os.ErrNotExist) || !os.SameFile(hInfo, pInfo) {
		s.dropAppendHandlesLocked()
		if _, err := s.appendHandleLocked(); err != nil {
			return err
		}
	}
	return nil
}

// terminatePartialLineLocked repairs a torn tail before a new event is
// appended. A previous append can be interrupted (kill -9, power loss) after
// writing some bytes but before the trailing newline, and replay correctly
// ignores that partial line — but a plain append would then GLUE the next
// event onto it, producing one malformed line and silently dropping the new
// event. The inspection runs through the store's persistent O_RDWR handle
// (QA-BUNKER-43); when the active file does not exist yet there is nothing
// to repair and no handle is created. Caller holds s.mu (and the
// cross-process lock).
func (s *Store) terminatePartialLineLocked() error {
	f, err := s.repairHandleLocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("registry: open %s for tail repair: %w", s.path, err)
	}

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("registry: stat %s: %w", s.path, err)
	}
	if info.Size() == 0 {
		return nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, info.Size()-1); err != nil {
		return fmt.Errorf("registry: read tail of %s: %w", s.path, err)
	}
	if last[0] == '\n' {
		return nil
	}
	if _, err := f.WriteAt([]byte{'\n'}, info.Size()); err != nil {
		return fmt.Errorf("registry: terminate partial line in %s: %w", s.path, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("registry: sync tail repair for %s: %w", s.path, err)
	}
	s.logger.Warn("registry: terminated torn final line before append", "path", s.path)
	return nil
}

// rotateIfNeededLocked rotates the active file when adding incoming bytes
// would push it past the size cap. Caller holds s.mu.
func (s *Store) rotateIfNeededLocked(incoming int64) error {
	info, err := os.Stat(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("registry: stat %s: %w", s.path, err)
	}
	if info.Size()+incoming <= s.maxBytes {
		return nil
	}
	// Drop the persistent handles BEFORE the renames: after rotation the
	// append handle would keep pointing at the renamed-away inode, and the
	// next append re-opens the fresh active path (QA-BUNKER-43).
	s.dropAppendHandlesLocked()
	// Shift .N-1 → .N, dropping the oldest backup.
	oldest := fmt.Sprintf("%s.%d", s.path, s.maxBackups)
	if err := os.Remove(oldest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("registry: remove %s: %w", oldest, err)
	}
	for i := s.maxBackups - 1; i >= 1; i-- {
		from := fmt.Sprintf("%s.%d", s.path, i)
		to := fmt.Sprintf("%s.%d", s.path, i+1)
		if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("registry: rotate %s -> %s: %w", from, to, err)
		}
	}
	if err := os.Rename(s.path, s.path+".1"); err != nil {
		return fmt.Errorf("registry: rotate %s -> %s.1: %w", s.path, s.path, err)
	}
	if err := syncDir(filepath.Dir(s.path)); err != nil {
		return err
	}
	s.logger.Info("registry rotated", "path", s.path, "max_bytes", s.maxBytes, "backups", s.maxBackups)
	return nil
}

// Close releases the store: it closes the persistent log handles and drops
// the in-memory state (QA-BUNKER-43 — the store no longer keeps handles
// after Close).
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropAppendHandlesLocked()
	s.live = make(map[string]*Record)
	s.known = make(map[string]bool)
	s.knownOrder = nil
	return nil
}

func eventToRecord(ev *Event) *Record {
	rec := &Record{
		AgentID:                ev.AgentID,
		Status:                 ev.Status,
		CreatedAt:              parseTime(ev.CreatedAt),
		ExpiresAt:              parseTime(ev.ExpiresAt),
		PortStart:              ev.PortStart,
		PortEnd:                ev.PortEnd,
		Limits:                 ev.Limits,
		SSHKeyPath:             ev.SSHKeyPath,
		SSHFSMount:             ev.SSHFSMount,
		DockerHostTunnel:       ev.DockerHostTunnel,
		PublicURL:              ev.PublicURL,
		TailnetIP:              ev.TailnetIP,
		Image:                  ev.Image,
		SpawnImageToolCount:    ev.SpawnImageToolCount,
		ObservedToolCount:      ev.ObservedToolCount,
		ToolsReady:             ev.ToolsReady,
		ToolsObservedAt:        ev.ToolsObservedAt,
		ToolsObservationSource: ev.ToolsObservationSource,
		MountDriver:            ev.MountDriver,
		SafetyPreset:           ev.SafetyPreset,
		UnitProperties:         ev.UnitProperties,
		SliceProperties:        ev.SliceProperties,
		// NET-BUNKER-010 §5.2: restore the mode/boundary reporting so a
		// replayed or adopted agent keeps reporting its enforced boundary.
		NetworkMode:     ev.NetworkMode,
		NetworkBoundary: ev.NetworkBoundary,
		// GAP-134: restore the egress policy reporting. A pre-GAP-134
		// record (empty mode) stays empty — absence is preserved, never
		// upgraded to an "open" claim.
		EgressMode: ev.EgressMode,
		// SURF-020: restore the persist marking. A pre-field event leaves
		// it false — the marking simply did not exist then.
		Persistent: ev.Persistent,
		// DF-BUNKER-63: a refusal rides the record when the event carries
		// one (a KindRefusal fold, or a compacted spawn event preserving
		// the live record's refusal). A plain spawn event has none and
		// leaves the field nil — a fresh spawn supersedes stale refusals.
		Refusal: ev.Refusal,
	}
	if rec.Status == "" {
		rec.Status = "running"
	}
	return rec
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// trimKnown bounds the known-ID index to cap entries, dropping the oldest
// entries first (the index is ordered oldest→newest), and removes IDs that
// are currently live.
func trimKnown(order []string, known map[string]bool, live map[string]*Record, cap int) []string {
	out := make([]string, 0, len(order))
	for _, id := range order {
		if _, isLive := live[id]; isLive {
			delete(known, id)
			continue
		}
		if !known[id] {
			continue
		}
		out = append(out, id)
	}
	if cap > 0 && len(out) > cap {
		for _, id := range out[:len(out)-cap] {
			delete(known, id)
		}
		out = out[len(out)-cap:]
	}
	return out
}

func removeString(in []string, val string) []string {
	out := in[:0]
	for _, v := range in {
		if v != val {
			out = append(out, v)
		}
	}
	return out
}

// syncDir fsyncs a directory so a rename/rotation is durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("registry: open dir %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("registry: sync dir %s: %w", dir, err)
	}
	return nil
}

// Package config provides configuration loading for bunkerd.
// Reads from /etc/bunkerd/config.yaml with env var overrides.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/viper"

	"github.com/deployBunker/bunker/internal/hostsetup"
	"github.com/deployBunker/bunker/internal/invalidation"
	"github.com/deployBunker/bunker/internal/netmode"
)

// Config is the top-level bunkerd configuration.
type Config struct {
	Server      ServerConfig      `mapstructure:"server"`
	TLS         TLSConfig         `mapstructure:"tls"`
	Auth        AuthConfig        `mapstructure:"auth"`
	Agent       AgentConfig       `mapstructure:"agent"`
	Tunnel      TunnelConfig      `mapstructure:"tunnel"`
	NamedTunnel NamedTunnelConfig `mapstructure:"named_tunnel"`
	Tailscale   TailscaleConfig   `mapstructure:"tailscale"`
	Audit       AuditConfig       `mapstructure:"audit"`
	Containment ContainmentConfig `mapstructure:"containment"`
	// BulkTransferUsesBunkerCP (SURF-014) is the routing switch for how bulk
	// payloads reach an agent: when ON (the default), bulk transfers take
	// `bunker cp`/scp and the sshfs mount stays an EDIT channel — measured
	// 2026-09-23, a 637M write-through the mount wedged at 202M in ~10
	// minutes (D state) while `bunker cp` moved the same payload in 28s
	// (7.3 MB/s, ~150x). OFF restores the historical everything-through-the-
	// mount behaviour byte for byte. Env override:
	// BUNKERD_BULK_TRANSFER_USES_BUNKER_CP.
	BulkTransferUsesBunkerCP bool `mapstructure:"bulk_transfer_uses_bunker_cp"`
	// ContainerModePersistent opts ordinary image-backed execs into reuse.
	// Off by default; BUNKERD_CONTAINER_MODE_PERSISTENT overrides the file.
	ContainerModePersistent bool `mapstructure:"container_mode_persistent"`
	// Safety holds the GAP-116 safety-preset policy: the daemon-wide default
	// preset every spawn resolves against when neither the per-spawn flag nor
	// the environment names one. Empty (the zero value) is the built-in
	// default — exactly today's behavior, byte for byte.
	Safety SafetyConfig `mapstructure:"safety"`
}

// Network-isolation mode config vocabulary (NET-BUNKER-010;
// specs/network-isolation.md is the design authority). The daemon-level key
// is agent.network_mode — the DEFAULT for agents on this host, so a host can
// run mixed modes while migrating by flipping it per spawn. The valid set is
// OWNED by internal/netmode (one place; a third mode is a one-line addition
// there); the config layer re-exports the vocabulary for validation and
// error text, it never invents its own list.
const (
	// NetworkModeShared is the declared default (spec §5.1): the agent runs
	// in the host network namespace with no network isolation. Default
	// unchanged until measured (NET-BUNKER-008).
	NetworkModeShared = netmode.ModeShared
	// NetworkModeSystemd is the `systemd` mode (NET-BUNKER-002): the agent's
	// dockerd unit gets --property=PrivateNetwork=yes — a private network
	// namespace with loopback only. All outbound is lost BY DESIGN (docker
	// image pulls fail in this mode); unix-socket control is unchanged.
	NetworkModeSystemd = netmode.ModeSystemd
	// NetworkModeProcVis is the canonical `procvis` mode (NET-BUNKER-011):
	// the agent's systemd units get ProtectProc=invisible, providing hidepid=2
	// process visibility isolation inside the unit's mount namespace.
	NetworkModeProcVis = netmode.ModeProcVis
	// NetworkModeHidepid is the configuration spelling for the procvis
	// process-visibility isolation mode. It is normalized to procvis before
	// reaching the agent spawn path, so the existing hidepid implementation is
	// used without creating a second systemd property vocabulary.
	NetworkModeHidepid = "hidepid"
	// NetworkModeEnv is the env override between the per-spawn flag and the
	// config global (the GAP-116 precedence shape: flag > env > config >
	// default).
	NetworkModeEnv = "BUNKERD_NETWORK_MODE"
)

// ValidNetworkModes lists the accepted network-isolation mode names. The
// canonical vocabulary comes from netmode; hidepid is retained here as the
// configuration alias for the procvis implementation.
func ValidNetworkModes() []string {
	modes := netmode.ValidModes()
	return append(modes, NetworkModeHidepid)
}

// ValidNetworkMode reports whether name is an implemented mode or the hidepid
// configuration alias for procvis.
func ValidNetworkMode(name string) bool {
	return netmode.ValidMode(name) || strings.TrimSpace(name) == NetworkModeHidepid
}

// canonicalNetworkMode maps the config-facing hidepid spelling to the
// procvis implementation name used by the agent spawn path.
func canonicalNetworkMode(name string) string {
	name = strings.TrimSpace(name)
	if name == NetworkModeHidepid {
		return NetworkModeProcVis
	}
	return name
}

// errUnknownNetworkMode builds the shared unknown-mode error (same shape as
// errUnknownSafetyPreset): it names the offending value and the valid set.
func errUnknownNetworkMode(name string) error {
	return fmt.Errorf("unknown network isolation mode %q (valid: %v)", name, ValidNetworkModes())
}

// ResolveNetworkMode is the SINGLE precedence resolver for the network mode
// (NET-BUNKER-010): per-spawn flag > BUNKERD_NETWORK_MODE env > the config
// global > the declared default (netmode.DefaultMode = "shared", spec §5.1).
// Every spawn-shaped code path resolves through this function so the sources
// can never disagree.
//
// An unknown name from ANY source is a hard error naming the source — never a
// silent fallback to shared (spec §5.2 refuse-loudly; the GAP-116 preset
// precedent). Precedence is first-WIN: a valid flag short-circuits even when
// a lower source holds an invalid name.
func (c *Config) ResolveNetworkMode(flagMode string) (string, error) {
	if m := strings.TrimSpace(flagMode); m != "" {
		if !ValidNetworkMode(m) {
			return "", fmt.Errorf("--network-mode: %w", errUnknownNetworkMode(m))
		}
		return canonicalNetworkMode(m), nil
	}
	if m := strings.TrimSpace(os.Getenv(NetworkModeEnv)); m != "" {
		if !ValidNetworkMode(m) {
			return "", fmt.Errorf("%s: %w", NetworkModeEnv, errUnknownNetworkMode(m))
		}
		return canonicalNetworkMode(m), nil
	}
	if c.Agent.NetworkMode == "" {
		return netmode.DefaultMode, nil
	}
	if !ValidNetworkMode(c.Agent.NetworkMode) {
		return "", fmt.Errorf("agent.network_mode: %w", errUnknownNetworkMode(c.Agent.NetworkMode))
	}
	return canonicalNetworkMode(c.Agent.NetworkMode), nil
}

// ProcVisProcGroupEnv is the env override (the flag tier is per-spawn proc
// group? No — the group is a daemon-wide gate input, so the precedence
// here is env > config file; there is no per-spawn flag because the GROUP
// names the daemon's own view, not a per-request boundary) for the
// procvis gate's proc group (ISO-001): the real-host /proc mount must name
// a proc-group option so the daemon's unit reads can open the hidepid gate.
const ProcVisProcGroupEnv = "BUNKERD_PROCVIS_PROC_GROUP"

// ProcVisConfig carries the ISO-001 real-host /proc gate inputs: a proc
// group is REQUIRED (without one the /proc gate on a hidepid-armed mount
// cannot be opened by the daemon's readers, and the boundary verification
// would be a read the daemon cannot perform — the manufactured-evidence
// class). The empty group must never silently reach the gate: an operator
// who opted into procvis must have configured the group, or the daemon
// fails the verification (never a silent, group-less mount).
type ProcVisConfig struct {
	ProcGroup string `mapstructure:"proc_group"`
}

// ProcGroupResolved returns the configured proc group name (trimmed) or an
// error when the gate cannot be armed: the operator opted into procvis by
// naming a group, and an unnamed group is a configuration failure, never a
// silent group-less mount (the no-silent-degrade law this repo's §5.2
// refuses every other boundary with).
func (p ProcVisConfig) ProcGroupResolved() (string, error) {
	// The ENV tier: BUNKERD_PROCVIS_PROC_GROUP overrides the config-file
	// value (the GAP-116 precedence shape, minus the per-spawn tier this
	// knob has no flag surface for).
	if g := strings.TrimSpace(os.Getenv(ProcVisProcGroupEnv)); g != "" {
		return g, nil
	}
	g := strings.TrimSpace(p.ProcGroup)
	if g == "" {
		return "", fmt.Errorf("agent.procvis_proc_group is required (env %s overrides): without a proc group the real /proc's hidepid gate cannot be opened and the procvis boundary cannot be verified", ProcVisProcGroupEnv)
	}
	return g, nil
}

// Validate gates the daemon boot: when no group is configured the daemon
// still starts (shared/systemd hosts are legitimate), but a configured
// group MUST resolve — a whitespace-only value is a misconfiguration, not
// an opt-out (the empty string is the opt-out spelling).
func (p ProcVisConfig) Validate() error {
	v := strings.TrimSpace(p.ProcGroup)
	if v == "" {
		if g := strings.TrimSpace(os.Getenv(ProcVisProcGroupEnv)); g != "" {
			return nil // env supplies it; the boot check is the env value's own validity
		}
		return nil
	}
	if strings.ContainsAny(v, " 	\n:") {
		return fmt.Errorf("agent.procvis_proc_group must be a single group-name token, got %q", v)
	}
	return nil
}

// ProcVisEnabled reports whether a proc group is configured (env or
// config). The procvis gate reads this to skip the real-/proc check on
// hosts that never opted into the group-holding posture — the check is
// opt-in (ISO-001's fix is a REFUSAL when the host cannot provide the
// boundary, and a group-less host is one such host).
func (p ProcVisConfig) ProcVisEnabled() bool {
	if g := strings.TrimSpace(os.Getenv(ProcVisProcGroupEnv)); g != "" {
		return true
	}
	return strings.TrimSpace(p.ProcGroup) != ""
}

// Safety preset vocabulary and defaults (GAP-116 plumbing; GAP-117 naming).
//
// The shipped tier is "standard" (GAP-117): it is the spec's default tier
// (specs/safety-presets.md §1/§3) and resolves to exactly today's five-knob
// baseline (CPUQuota, MemoryMax, TasksMax, LimitNOFILE, LimitFSIZE — the
// agent.Default* config values, applied at BOTH enforcement points). "open"
// and "hardened" stay VALID, accepted names that resolve to the identical
// knob set until GAP-118/119 differentiate the tiers — a config that already
// says safety.preset: open keeps working unchanged. Nothing outside the
// vocabulary is ever accepted: unknown names fail LOUDLY at config load and
// at spawn, never as a silent fallback to a weaker (or stronger) set.
const (
	// SafetyPresetStandard is the shipped tier (GAP-117): the spec's
	// good-experience default tier, carrying exactly today's five-knob
	// baseline. It is the built-in default.
	SafetyPresetStandard = "standard"
	// SafetyPresetOpen remains a VALID name (GAP-116 configs keep working);
	// it resolves to the same knob set as standard until GAP-118/119
	// differentiate the tiers.
	SafetyPresetOpen = "open"
	// SafetyPresetHardened is a VALID name that resolves to the same knob
	// set as standard until GAP-118/119 differentiate the tiers.
	SafetyPresetHardened = "hardened"
	// SafetyPresetDefault is the effective preset when every source is unset:
	// the spec's default tier, standard.
	SafetyPresetDefault = SafetyPresetStandard
	// SafetyPresetEnv is the env override between the per-spawn flag and the
	// config global (GAP-116 precedence: flag > env > config > default).
	SafetyPresetEnv = "BUNKERD_SAFETY_PRESET"
)

// ValidSafetyPresets lists the accepted preset names in display order —
// the shipped/default tier first (GAP-117), then the aliases.
func ValidSafetyPresets() []string {
	return []string{SafetyPresetStandard, SafetyPresetOpen, SafetyPresetHardened}
}

// ValidSafetyPreset reports whether name is a member of the preset vocabulary
// (exact match after trimming surrounding whitespace — an empty name is NOT
// valid here; absence is expressed by the empty string and handled by the
// precedence resolver, not by validation).
func ValidSafetyPreset(name string) bool {
	name = strings.TrimSpace(name)
	for _, p := range ValidSafetyPresets() {
		if name == p {
			return true
		}
	}
	return false
}

// SafetyConfig holds the GAP-116 safety-preset default. Admin-controlled and
// hidden-by-default in the GAP-067 sense: the zero value changes nothing.
type SafetyConfig struct {
	// Preset is the daemon-wide default preset name. Empty = unset = the
	// built-in default (SafetyPresetDefault). Validate rejects any other
	// value outside the vocabulary — a typo must never silently resolve to
	// a different knob set.
	Preset string `mapstructure:"preset"`
}

// Validate checks the configured preset against the vocabulary. Empty is the
// unset default and always passes.
func (s SafetyConfig) Validate() error {
	if s.Preset == "" {
		return nil
	}
	if !ValidSafetyPreset(s.Preset) {
		return fmt.Errorf("safety.preset must be one of %v, got %q", ValidSafetyPresets(), s.Preset)
	}
	return nil
}

// GlobalSafetyPresetOrDefault returns the config-level preset, resolving the
// unset (empty) value to SafetyPresetDefault. The stored value must already
// be valid (Validate runs at config load); an invalid hand-built value fails
// LOUD here too rather than silently degrading — fail loud is the row's rule.
func (s SafetyConfig) GlobalSafetyPresetOrDefault() (string, error) {
	if s.Preset == "" {
		return SafetyPresetDefault, nil
	}
	if !ValidSafetyPreset(s.Preset) {
		return "", fmt.Errorf("safety.preset: %w", errUnknownSafetyPreset(s.Preset))
	}
	return s.Preset, nil
}

// errUnknownSafetyPreset builds the shared unknown-preset error.
func errUnknownSafetyPreset(name string) error {
	return fmt.Errorf("unknown safety preset %q (valid: %v)", name, ValidSafetyPresets())
}

// ResolveSafetyPreset is the SINGLE precedence resolver for the safety preset
// (GAP-116): per-spawn flag > BUNKERD_SAFETY_PRESET env > the config global >
// the built-in default. Every spawn-shaped code path (spawn, detached run)
// resolves through this function so the sources can never disagree.
//
// An unknown name from ANY source is a hard error naming the source — never a
// silent fallback to a weaker set. Precedence means first-WIN: a valid flag
// short-circuits even when a lower source holds an invalid name, exactly like
// the env-file secret chain (a lower source is only consulted when no higher
// source matched).
func (c *Config) ResolveSafetyPreset(flagPreset string) (string, error) {
	if p := strings.TrimSpace(flagPreset); p != "" {
		if !ValidSafetyPreset(p) {
			return "", fmt.Errorf("--preset: %w", errUnknownSafetyPreset(p))
		}
		return p, nil
	}
	if p := strings.TrimSpace(os.Getenv(SafetyPresetEnv)); p != "" {
		if !ValidSafetyPreset(p) {
			return "", fmt.Errorf("%s: %w", SafetyPresetEnv, errUnknownSafetyPreset(p))
		}
		return p, nil
	}
	return c.Safety.GlobalSafetyPresetOrDefault()
}

// ContainmentConfig holds the GAP-067 containment-exposure disclosure
// settings. Disclosure is an admin-controlled, HIDDEN-BY-DEFAULT feature:
// when enabled, managed agents honestly disclose that they run in a managed
// sandbox — a BUNKER_SANDBOX=1 env var in every agent session and a
// self-describing marker line after allowed system-info probe output. When
// disabled (the default) behavior is byte-identical to a daemon without the
// feature. See specs/containment-disclosure.md.
type ContainmentConfig struct {
	Disclosure bool `mapstructure:"disclosure"`
}

// ContainmentSandboxEnv is the canonical KEY=VALUE env var injected into
// EVERY agent session (shell exec, raw exec, script exec, detached
// RunAgent) when containment disclosure is enabled (GAP-067). It rides the
// same explicit env injection path as PATH/DOCKER_HOST/TMPDIR and is absent
// when disclosure is disabled. Single definition here — the server and
// agent packages both reference this constant; never duplicate the literal.
const ContainmentSandboxEnv = "BUNKER_SANDBOX=1"

// IsolationTmpDir is the temporary directory every agent process is pointed
// at (GAP-075). It is the plain "/tmp" on purpose: /tmp is what the isolation
// boundary makes private — per SSH session through pam_namespace, and per
// transient unit through systemd PrivateTmp=yes. A per-agent directory
// elsewhere (/run/bunker/<id>/tmp) is NOT a boundary and is no longer
// advertised as TMPDIR. Single definition — the agent and server packages both
// reference this constant; never duplicate the literal.
const IsolationTmpDir = "/tmp"

// ContainmentSandboxEnvKey is the env-var KEY of ContainmentSandboxEnv, for
// callers that must match the key alone (e.g. the detached-run builder
// rejecting agent-supplied overrides of the admin-controlled disclosure
// var). It is the literal prefix of ContainmentSandboxEnv — consistency is
// pinned by TestContainmentSandboxEnvKeyMatchesValue in this package.
const ContainmentSandboxEnvKey = "BUNKER_SANDBOX"

// ServerConfig holds gRPC and REST listener addresses and timeouts.
type ServerConfig struct {
	GRPCAddr       string        `mapstructure:"grpc_addr"`
	RESTAddr       string        `mapstructure:"rest_addr"`
	RequestTimeout time.Duration `mapstructure:"request_timeout"`
	// SpawnRequestTimeout (DOGFOOD-015) is the budget for ONE SpawnAgent
	// request, applied by the same chi timeout middleware that applies
	// request_timeout to every other RPC. 0 (the default) = derive it from the
	// work a cold spawn performs (config.SpawnRequestTimeout: base + rootless
	// install + tools image build, ~20m), because a flat 300s budget killed
	// `bunker spawn --tools-at-spawn` twice on a cold host. The effective
	// value is reported to clients through ServerInfo so a client deadline can
	// never undercut the daemon's own work.
	SpawnRequestTimeout time.Duration `mapstructure:"spawn_request_timeout"`
	// H2CEnabled turns on the stdlib's cleartext prior-knowledge HTTP/2
	// (net/http.Protocols.SetUnencryptedHTTP2, Go 1.24+; zero dependencies).
	// It is OFF by default and is only for loopback/LAN or our own client:
	// net/http does NOT implement the RFC 7540 `Upgrade: h2c` dance, so a
	// generic client that tries `curl --http2` over cleartext silently gets
	// HTTP/1.1. HTTP/1.1 is unaffected either way.
	H2CEnabled bool `mapstructure:"h2c_enabled"`
	// WebDAVEnabled mounts the BFS-004 WebDAV surface under /dav on the
	// existing listeners. OFF by default: it exposes a served tree, so it is
	// an explicit operator decision.
	WebDAVEnabled bool `mapstructure:"webdav_enabled"`
	// MetricsEnabled exposes the unauthenticated Prometheus endpoint. It is
	// restricted to a loopback REST listener by Validate.
	MetricsEnabled bool `mapstructure:"metrics_enabled"`
	// WebDAVRoot is the directory served under /dav. Required (and required
	// to be absolute) when WebDAVEnabled is set.
	WebDAVRoot string `mapstructure:"webdav_root"`
	// H3Enabled adds the HTTP/3 (QUIC) listener: a UDP socket served by
	// quic-go's HTTP/3 server, carrying the SAME handler as the TCP listeners
	// — and, by default, the same port NUMBER as the WebDAV/REST listener, so
	// one port is exposed and one port is firewalled (BFS-002 §3, O-5).
	// It is OFF by default, and it REQUIRES tls.enabled: QUIC always
	// encrypts, so h3 cannot exist on a cleartext listener at all (BFS-002
	// §4). TCP clients are unaffected either way — h3 is a second transport,
	// announced with Alt-Svc on h1/h2 responses only while its socket is up.
	H3Enabled bool `mapstructure:"h3_enabled"`
	// H3Addr is the UDP address the HTTP/3 listener binds. Empty (the
	// default) derives it from the TCP listeners: server.rest_addr when set,
	// otherwise server.grpc_addr. It may name a different port — Alt-Svc
	// carries the authority explicitly — but the default is one port number
	// for both transports.
	H3Addr string `mapstructure:"h3_addr"`
	// Invalidation is the server-side invalidation config surface (BFS-043):
	// the watcher and push knobs. Every field is a POINTER in the Spec, so an
	// ABSENT key takes the declared default in internal/invalidation while a
	// WRITTEN key is validated and refused by name if it is outside its
	// declared range — an omitted key is a fact about the file, a written one
	// is an instruction. A nil block (the common case) means every knob keeps
	// its declared default and the watcher stays off, which is what a
	// deployment gets today.
	Invalidation *invalidation.Spec `mapstructure:"invalidation"`
}

// H3ListenAddr is the effective UDP address of the HTTP/3 listener: the
// explicit server.h3_addr when one is configured, otherwise the same port
// number as the WebDAV/REST listener (or the gRPC listener when no REST
// listener exists). It is the address startH3 binds, and the daemon logs it —
// never a second, independent default that could drift from the header.
func (c *Config) H3ListenAddr() string {
	if c.Server.H3Addr != "" {
		return c.Server.H3Addr
	}
	if c.Server.RESTAddr != "" {
		return c.Server.RESTAddr
	}
	return c.Server.GRPCAddr
}

// TLSConfig holds TLS settings.
type TLSConfig struct {
	Enabled    bool     `mapstructure:"enabled"`
	CertFile   string   `mapstructure:"cert_file"`
	KeyFile    string   `mapstructure:"key_file"`
	AutoTLS    bool     `mapstructure:"auto_tls"`
	SelfSigned bool     `mapstructure:"self_signed"`
	Domain     string   `mapstructure:"domain"`
	MTLS       bool     `mapstructure:"mtls"`
	CAFile     string   `mapstructure:"ca_file"`
	VerifyCN   string   `mapstructure:"verify_cn"`
	Hosts      []string `mapstructure:"hosts"`
	// InsecureDev is the GAP-126 / REQ-T1 explicit opt-in for binding a
	// NON-loopback listener while TLS is disabled. It exists so the insecure
	// configuration is a deliberate, named, auditable decision instead of a
	// silent default: with it false (the default) CheckTLS REFUSES to start on
	// a non-loopback plaintext bind, and with it true the daemon starts, logs a
	// loud INSECURE warning, and stamps every audit record with
	// InsecurePlaintextMarker. It has no effect while tls.enabled is true, and
	// a loopback-only bind never needs it. Never set this on a shared or
	// internet-reachable host.
	InsecureDev bool `mapstructure:"insecure_dev"`
}

// InsecurePlaintextMarker is the audit-record marker stamped on every record
// while the daemon serves a non-loopback plaintext listener under the explicit
// tls.insecure_dev: true opt-in (GAP-126 / REQ-T1). It prefixes the record's
// Summary field, so a reader of the audit trail can never mistake a request
// that arrived over plaintext for one that arrived over TLS. The Record JSON
// field set is deliberately unchanged — the marker rides the existing
// human-readable Summary. Single definition here — internal/audit and the
// startup gate both reference this constant; never duplicate the literal.
const InsecurePlaintextMarker = "[INSECURE-PLAINTEXT]"

// APIKey holds a generated API key with metadata.
type APIKey struct {
	KeyID     string    `mapstructure:"key_id"`
	TokenHash string    `mapstructure:"token_hash"`
	AgentID   string    `mapstructure:"agent_id"`
	CreatedAt time.Time `mapstructure:"created_at"`
	ExpiresAt time.Time `mapstructure:"expires_at"`
}

// AuthConfig holds authentication settings.
//
// GAP-129 (SEC-14 / REQ-I5) secret storage: every credential has three
// accepted sources, resolved by ResolveSecrets in this precedence order
// (inline < file path < env-file). Only the LAST level keeps the secret out
// of the config file entirely:
//
//  1. inline   — auth.token / auth.jwt_secret in the config file (or the
//     BUNKERD_AUTH_TOKEN / BUNKERD_AUTH_JWT_SECRET env vars).
//     Legacy: still supported, but CheckAuth warns about it.
//  2. file path — auth.token_file / auth.jwt_secret_file point at a file
//     holding the secret (mode 0600); the file value wins over an
//     inline value so an operator can move a secret out of the
//     config without deleting the old line in the same edit.
//  3. env-file  — BUNKER_AUTH_TOKEN_FILE / BUNKER_AUTH_JWT_SECRET_FILE name
//     the file. Wins over both of the above. A set-but-unreadable
//     env path is a hard error (fail-before-listen), never a
//     silent fallback to a weaker source.
//
// A missing/unreadable file named by the CONFIG is also a hard error: a
// daemon that silently ignored it would run with a weaker credential than
// the operator asked for.
type AuthConfig struct {
	Enabled   bool          `mapstructure:"enabled"`
	Token     string        `mapstructure:"token"`
	JWTSecret string        `mapstructure:"jwt_secret"`
	JWTTTL    time.Duration `mapstructure:"jwt_ttl"`
	// TokenFile / JWTSecretFile are the config-file level indirection: the
	// path to a file holding the secret (trailing whitespace trimmed).
	// Env-file override: BUNKER_AUTH_TOKEN_FILE / BUNKER_AUTH_JWT_SECRET_FILE.
	TokenFile string `mapstructure:"token_file"`
	// JWTSecretFile — see TokenFile.
	JWTSecretFile string `mapstructure:"jwt_secret_file"`
}

// Env vars for the *_FILE indirection (GAP-129). The BUNKER_ prefix matches
// the daemon's other secret-bearing knobs (BUNKER_ROOTLESS_INSTALLER_CACHE_DIR)
// and keeps the credential path out of the BUNKERD_* config-key namespace.
const (
	// AuthTokenFileEnv names a file holding the master token.
	AuthTokenFileEnv = "BUNKER_AUTH_TOKEN_FILE"
	// AuthJWTSecretFileEnv names a file holding the JWT signing secret.
	AuthJWTSecretFileEnv = "BUNKER_AUTH_JWT_SECRET_FILE"
	// SecretsDirEnv overrides where the daemon persists generated secrets.
	SecretsDirEnv = "BUNKER_SECRETS_DIR"
)

// Secrets-location defaults: the generated jwt_secret file, the file it is
// persisted in, and the permission bits the daemon creates (dir 0700, file
// 0600 — owner-only, never group/world readable).
const (
	// DefaultSecretsDir is the legacy ambient location, relative to $HOME,
	// where generated secrets are persisted when NO config-derived location
	// exists (no agent.base_data_dir / agent.registry.path) and
	// BUNKER_SECRETS_DIR is unset (REV-BUNKER-SECRET-PATH).
	DefaultSecretsDir = ".config/bunkerd/secrets"
	// JWTSecretFileName is the persisted auto-generated JWT signing secret.
	JWTSecretFileName = "jwt_secret"
	// SecretsDirMode is the mode of the secrets directory (owner rwx only).
	SecretsDirMode os.FileMode = 0o700
	// SecretsFileMode is the mode of each persisted secret file.
	SecretsFileMode os.FileMode = 0o600
	// GeneratedJWTSecretBytes is the size of an auto-generated JWT secret.
	// 32 bytes (64 hex chars) is the HS256 key size.
	GeneratedJWTSecretBytes = 32
)

// errAmbientSecretOutsideStateTree marks the REV-BUNKER-SECRET-PATH
// fail-closed refusal: a persisted jwt_secret was found OUTSIDE the
// configured state tree and was not adopted. Tests assert on it to keep the
// ambient refusal distinct from the unreadable-file error.
type errAmbientSecretOutsideStateTree struct{}

func (errAmbientSecretOutsideStateTree) Error() string {
	return "ambient jwt_secret outside the configured state tree"
}

// SecretsDirOrDefault returns the directory the daemon persists generated
// secrets in, resolved with config containment first (REV-BUNKER-SECRET-PATH):
//
//  1. BUNKER_SECRETS_DIR when set — the operator named the location
//     explicitly, it wins over everything;
//  2. otherwise a dir derived from the CONFIGURED state tree —
//     <agent.base_data_dir>/secrets, or, when only the registry path is
//     configured, <registry parent>/secrets. Never os.UserHomeDir: a
//     config that names a state tree keeps every daemon-scoped file inside
//     it, so the same config file yields the same secret location on every
//     host and every HOME;
//  3. otherwise the legacy ambient default $HOME/<DefaultSecretsDir> —
//     preserved for configs that name no state tree at all: generation
//     still lands there (with a loud startup WARN, see
//     ResolveSecretsLocation), but a PRE-EXISTING secret at an ambient
//     location is never silently adopted (REV-BUNKER-SECRET-PATH).
//
// It is a lookup, not a create — the caller creates it 0700 on write. With no
// HOME and no tree it yields the relative default, which fails loudly at
// write time rather than silently scattering secrets into the process CWD.
func SecretsDirOrDefault(baseDataDir, registryPath string) string {
	if env := strings.TrimSpace(os.Getenv(SecretsDirEnv)); env != "" {
		return env
	}
	if dir := strings.TrimSpace(baseDataDir); dir != "" {
		return filepath.Join(dir, secretsDirName)
	}
	if reg := strings.TrimSpace(registryPath); reg != "" {
		return filepath.Join(filepath.Dir(reg), "secrets")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, DefaultSecretsDir)
	}
	return DefaultSecretsDir
}

// SecretsDirOrDefault returns the directory the daemon persists generated
// secrets in for THIS config (the method form of SecretsDirOrDefault).
func (c *Config) SecretsDirOrDefault() string {
	return SecretsDirOrDefault(c.Agent.BaseDataDir, c.Agent.Registry.Path)
}

// InstanceIdentityFileName is the daemon-scoped file under agent.base_data_dir
// holding this daemon's restart-stable instance identity. internal/agent
// declares the same name as instanceIDFile (config cannot import that package,
// which imports config); the two MUST stay equal, because DF-BUNKER-95's boot
// gate detects an already-occupied default tree by this file's presence and
// loadOrCreateDaemonInstanceID reads it to ADOPT that tree's identity.
const InstanceIdentityFileName = "instance"

// secretsDirName is the subdirectory of agent.base_data_dir holding generated
// secrets (<base_data_dir>/secrets). Declared once so the resolver above and
// the DF-BUNKER-95 collision gate cannot drift apart.
const secretsDirName = "secrets"

// ForeignInstanceCollisionError reports the DF-BUNKER-95 boot refusal: this
// daemon is configured with the DEFAULT agent.base_data_dir, another daemon's
// state tree already lives there, and this daemon's own durable registry lives
// somewhere else — i.e. the daemon would borrow another daemon's identity while
// writing its state into its own tree.
//
// The failure it prevents: loadOrCreateDaemonInstanceID (internal/agent)
// READS <base_data_dir>/instance whenever the file already exists, so a
// scratch daemon that repointed ports/registry/ssh_dir but left
// agent.base_data_dir at the default inherits the production daemon's instance
// id. classifyOrphan (internal/agent/reconcile.go) then reads every production
// agent's ownership marker as this daemon's own (orphanOurs) and the boot
// sweep destroys LIVE production agents (observed live as a 662 MB archive of
// a production agent plus its imminent destroy). The refusal is fail-closed at
// boot and names every path plus the one-line fix.
type ForeignInstanceCollisionError struct {
	// BaseDataDir is the colliding (default) agent.base_data_dir.
	BaseDataDir string
	// RegistryPath is the foreign tree's registry file.
	RegistryPath string
	// InstancePath is the foreign tree's instance identity file — the exact
	// file loadOrCreateDaemonInstanceID would have adopted.
	InstancePath string
	// SecretsDir is the foreign tree's generated-secrets directory.
	SecretsDir string
}

// Error names the conflict (all three paths) and the fix. Kept free of the
// "refusing to start: " prefix so both call sites (cmd/bunkerd and
// server.Run) can add it once, the same way the auth and TLS gates do.
func (e *ForeignInstanceCollisionError) Error() string {
	return fmt.Sprintf(
		"agent.base_data_dir is at the default %s but a foreign daemon's state tree already exists there "+
			"(registry=%s, instance=%s, secrets=%s): this daemon would INHERIT that daemon's instance identity "+
			"and classify its live agents as its own, destroying them during startup reconciliation. "+
			"Fix: set agent.base_data_dir to a path this daemon owns (e.g. %s-daemon2)",
		e.BaseDataDir, e.RegistryPath, e.InstancePath, e.SecretsDir, e.BaseDataDir)
}

// DetectForeignInstanceCollision reports, as a non-nil error, the boot-time
// collision between this config's DEFAULT agent.base_data_dir and another
// daemon's state tree (DF-BUNKER-95); nil means "safe to continue". It is a
// READ-ONLY probe — no directory is created and no file content is read — so
// it is safe to call before EnsureJWTSecret (which can WRITE a generated
// secret into the tree) and before the agent manager resolves the instance
// identity.
func (c *Config) DetectForeignInstanceCollision() error {
	return detectForeignInstanceCollision(DefaultAgentBaseDataDir, c)
}

// detectForeignInstanceCollision is the gate behind
// DetectForeignInstanceCollision. defaultBaseDataDir is a parameter (rather
// than the constant read inline) so the refusal is provable against a scratch
// tree instead of the host's real /var/lib/bunkerd.
//
// A collision requires ALL of:
//
//  1. agent.base_data_dir IS the default dir (trailing slashes and other
//     cosmetic spellings normalised). Any other value means the operator gave
//     this daemon its own tree to hold the instance identity, the registry and
//     the secrets: nothing is shared, nothing to refuse (DF-BUNKER-95
//     acceptance 2).
//  2. this daemon's own durable registry lives OUTSIDE that default dir, so
//     the tree at the default location is NOT this daemon's tree. A config
//     whose registry sits in the default dir is claiming that tree — the
//     ordinary production restart, whose own registry/agents/secrets are all
//     in it — and there is then no FOREIGN tree to collide with, so the daemon
//     must start. (A SECOND daemon that shares the whole default tree is
//     indistinguishable from that restart in config alone; it collides on the
//     listen ports instead.)
//  3. the default dir already holds a COMPLETE daemon state tree: its registry
//     file, its instance identity file and its generated-secrets directory.
//     Any subset is not proof of another daemon — a first boot creates the dir
//     empty, and the identity file alone is written by the very boot that
//     misconfigures this — so a partial tree fails OPEN (acceptance 3).
//
// The secrets signal is the DEFAULT tree's own <dir>/secrets, deliberately not
// this config's resolved secrets dir: the question is what already exists at
// the default location, and BUNKER_SECRETS_DIR pointing this daemon's secrets
// elsewhere must not hide a foreign tree.
//
// Residual (stated, not hidden): a config with agent.base_data_dir at the
// default whose registry path still resolves INSIDE the default dir is exempt
// by rule 2 even when the registry is disabled, so that shape is not gated
// here.
func detectForeignInstanceCollision(defaultBaseDataDir string, c *Config) error {
	base := strings.TrimSpace(c.Agent.BaseDataDir)
	if base == "" {
		return nil
	}
	defaultDir := filepath.Clean(defaultBaseDataDir)
	if filepath.Clean(base) != defaultDir {
		return nil
	}

	// The registry this daemon will actually use. config.Load may leave it
	// empty until Validate() applies RegistryConfig.Defaults, so a hand-built
	// Config gets the documented default here too.
	registryPath := strings.TrimSpace(c.Agent.Registry.Path)
	if registryPath == "" {
		registryPath = DefaultRegistryPath
	}
	if pathWithinDir(defaultDir, registryPath) {
		// This daemon's registry is part of the default tree: the tree is
		// OURS to adopt, so it is not foreign.
		return nil
	}

	foreign := ForeignInstanceCollisionError{
		BaseDataDir: defaultDir,
		// The foreign tree's registry file is the documented production
		// registry name inside the default dir; the name comes from
		// DefaultRegistryPath so the two cannot drift.
		RegistryPath: filepath.Join(defaultDir, filepath.Base(DefaultRegistryPath)),
		InstancePath: filepath.Join(defaultDir, InstanceIdentityFileName),
		SecretsDir:   filepath.Join(defaultDir, secretsDirName),
	}
	// Every check may only refuse on POSITIVE evidence: an unreadable path
	// (EACCES for a non-root daemon) is "not proven", never a foreign tree.
	if !statePathExists(foreign.RegistryPath) ||
		!statePathExists(foreign.InstancePath) ||
		!statePathExists(foreign.SecretsDir) {
		return nil
	}
	return &foreign
}

// statePathExists reports whether path exists at all (file, dir or symlink).
// An error of any kind — including a permission error on a root-owned tree
// read by a non-root daemon — reports false, so the DF-BUNKER-95 gate fails
// OPEN: it may only refuse on evidence it could actually observe.
func statePathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// pathWithinDir reports whether path is dir itself or lives underneath it.
func pathWithinDir(dir, path string) bool {
	dir = filepath.Clean(dir)
	path = filepath.Clean(path)
	if path == dir {
		return true
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}

// BorrowedRegistryCollisionError reports the DF-BUNKER-102 boot refusal: this
// daemon was given its OWN agent.base_data_dir, but its durable registry still
// resolves into the DEFAULT tree — i.e. the daemon would open another daemon's
// registry as its own while keeping a private identity.
//
// The failure it prevents (bunker-mvp incident, 2026-10-16): a scratch daemon
// started with a private --config gave itself its own base_data_dir but left
// agent.registry.path unset, so the compiled default
// (/var/lib/bunkerd/agents.jsonl) applied. The daemon replayed the PRODUCTION
// registry (11497 events, 5 live agents) and within 60s began reconciling
// agents it did not own: it restored one foreign agent and started DESTROYING
// a live one (killed mid-archive). The refusal is fail-closed at boot and
// names every path plus the one-line fix.
type BorrowedRegistryCollisionError struct {
	// BorrowedRegistryPath is the registry file inside the default tree that
	// this daemon would have opened as its own.
	BorrowedRegistryPath string
	// OwningBaseDataDir is the default agent.base_data_dir the borrowed
	// registry belongs to.
	OwningBaseDataDir string
	// InstancePath is the owning daemon's instance identity file — the
	// evidence that the default tree belongs to a configured daemon.
	InstancePath string
	// OwnBaseDataDir is THIS daemon's own base_data_dir, named so the fix
	// can point the registry into it.
	OwnBaseDataDir string
}

// Error names the borrowed registry, the tree that owns it and the fix. Kept
// free of the "refusing to start: " prefix so both call sites (cmd/bunkerd and
// server.Run) can add it once, exactly like the DF-BUNKER-95 gate's error.
func (e *BorrowedRegistryCollisionError) Error() string {
	return fmt.Sprintf(
		"agent.registry.path resolves to %s inside the default tree at %s (instance=%s), but this daemon's agent.base_data_dir is %s: "+
			"the daemon would replay ANOTHER daemon's registry and reconcile its live agents as its own — restoring or destroying agents it does not own. "+
			"Fix: set agent.registry.path to a path inside your own agent.base_data_dir (e.g. %s)",
		e.BorrowedRegistryPath, e.OwningBaseDataDir, e.InstancePath, e.OwnBaseDataDir,
		filepath.Join(e.OwnBaseDataDir, filepath.Base(DefaultRegistryPath)))
}

// DetectBorrowedRegistryCollision reports, as a non-nil error, the boot-time
// collision where this config has its OWN agent.base_data_dir but its durable
// registry still resolves into the DEFAULT tree (DF-BUNKER-102); nil means
// "safe to continue". Like DetectForeignInstanceCollision it is a READ-ONLY
// probe — no directory is created and no file content is read — so it is safe
// to call before EnsureJWTSecret (which can WRITE a generated secret into the
// tree) and before the agent manager resolves the instance identity.
func (c *Config) DetectBorrowedRegistryCollision() error {
	return detectBorrowedRegistryCollision(DefaultAgentBaseDataDir, c)
}

// detectBorrowedRegistryCollision is the gate behind
// DetectBorrowedRegistryCollision. defaultBaseDataDir is a parameter (rather
// than the constant read inline) so the refusal is provable against a scratch
// tree instead of the host's real /var/lib/bunkerd.
//
// It is the mirror image of detectForeignInstanceCollision (DF-BUNKER-95):
// there the TREE is the default and the registry lives elsewhere; here the
// tree is custom and the REGISTRY is the borrowed one. A collision requires
// ALL of:
//
//  1. agent.base_data_dir is set and is NOT the default dir (normalised). The
//     default-dir shapes are the first gate's jurisdiction, and a config
//     without a base dir names no tree of its own to contrast against.
//  2. this daemon's own resolved registry path (falling back to
//     DefaultRegistryPath when config.Load has not applied the default yet —
//     the exact shape of the 2026-10-16 incident) lives INSIDE that default
//     dir, so the registry this daemon will open as its own belongs to the
//     default tree.
//  3. the default dir already holds the owning daemon's evidence: its registry
//     file AND its instance identity file. Any subset is not proof of another
//     daemon — a first boot creates the dir empty — so a partial tree fails
//     OPEN.
//
// Residual (stated, not hidden): the registry cross-process lock
// (internal/registry lockCrossProcess) is held only for the duration of a
// write, so its presence or absence proves nothing about a live owner and is
// deliberately not used as evidence; the instance identity file is the
// ownership signal instead.
func detectBorrowedRegistryCollision(defaultBaseDataDir string, c *Config) error {
	base := strings.TrimSpace(c.Agent.BaseDataDir)
	if base == "" {
		return nil
	}
	defaultDir := filepath.Clean(defaultBaseDataDir)
	if filepath.Clean(base) == defaultDir {
		// The default tree IS this daemon's tree: every shape with
		// base_data_dir at the default belongs to the DF-BUNKER-95 gate.
		return nil
	}

	// The registry this daemon will actually use. config.Load may leave it
	// empty until Validate() applies RegistryConfig.Defaults, so a hand-built
	// Config gets the documented default here too.
	registryPath := resolveOwnRegistryPath(c)
	if !pathWithinDir(defaultDir, registryPath) {
		// The registry lives in this daemon's own tree: nothing borrowed.
		return nil
	}

	collision := BorrowedRegistryCollisionError{
		BorrowedRegistryPath: filepath.Clean(registryPath),
		OwningBaseDataDir:    defaultDir,
		InstancePath:         filepath.Join(defaultDir, InstanceIdentityFileName),
		OwnBaseDataDir:       filepath.Clean(base),
	}
	// Every check may only refuse on POSITIVE evidence: an unreadable path
	// (EACCES for a non-root daemon) is "not proven", never a borrowed
	// registry. Both files of the owning daemon's tree are required — a
	// partial tree may be a first boot.
	if !statePathExists(filepath.Join(defaultDir, filepath.Base(DefaultRegistryPath))) ||
		!statePathExists(collision.InstancePath) {
		return nil
	}
	return &collision
}

// resolveOwnRegistryPath returns the registry path this daemon will open as
// its own: the configured agent.registry.path, or the documented default when
// config.Load has not applied RegistryConfig.Defaults yet. The fallback is the
// exact mechanism of the DF-BUNKER-102 incident: an unset
// agent.registry.path with a CUSTOM base_data_dir resolves to the DEFAULT
// tree's registry, and the constants make that containment structural —
// DefaultRegistryPath is DefaultAgentBaseDataDir/agents.jsonl by definition.
func resolveOwnRegistryPath(c *Config) string {
	if p := strings.TrimSpace(c.Agent.Registry.Path); p != "" {
		return p
	}
	return DefaultRegistryPath
}

// SecretsSourceKind says which resolution rule produced the secrets dir:
// "env" (BUNKER_SECRETS_DIR), "config" (derived from the configured state
// tree) or "home" (the ambient $HOME default — no config tree was named).
type SecretsSourceKind string

const (
	// SecretsSourceEnv: BUNKER_SECRETS_DIR named the location explicitly.
	SecretsSourceEnv SecretsSourceKind = "env"
	// SecretsSourceConfig: derived from agent.base_data_dir /
	// agent.registry.path — inside the configured state tree.
	SecretsSourceConfig SecretsSourceKind = "config"
	// SecretsSourceHome: the ambient $HOME/<DefaultSecretsDir> fallback.
	SecretsSourceHome SecretsSourceKind = "home"
)

// ResolveSecretsLocation resolves WHERE this config's generated secrets live
// and WHY that location was chosen: the dir, the jwt_secret path inside it,
// the source kind, and — for the ambient fallback — the config/env keys the
// operator can set to contain it. Every startup notice about generated
// secrets names these paths, so a location that surprises the operator is
// visible instead of discovered after an incident.
func (c *Config) ResolveSecretsLocation() (dir, path string, kind SecretsSourceKind, hintKeys []string) {
	switch {
	case strings.TrimSpace(os.Getenv(SecretsDirEnv)) != "":
		kind = SecretsSourceEnv
	case strings.TrimSpace(c.Agent.BaseDataDir) != "" || strings.TrimSpace(c.Agent.Registry.Path) != "":
		kind = SecretsSourceConfig
	default:
		kind = SecretsSourceHome
		hintKeys = []string{"agent.base_data_dir", "agent.registry.path", SecretsDirEnv}
	}
	dir = c.SecretsDirOrDefault()
	return dir, filepath.Join(dir, JWTSecretFileName), kind, hintKeys
}

// AuditConfig holds the daemon-side audit trail settings. When enabled, every
// authenticated RPC appends one JSONL record to Path (mode 0600). The log
// never contains token values.
//
// GAP-073 retention hardening (both opt-in, OFF by default — a config that
// does not set them gets the exact pre-GAP-073 behavior):
//   - ShipTo: remote ship endpoint for rotated segments. Supported schemes:
//     https:// or http:// webhook (segment POSTed as the request body with
//     X-Bunker-Chain-Head set) and syslog://host[:port] (RFC 3164 datagrams
//     over UDP — the lossless copy is the webhook). Empty = off. Shipping is
//     fire-and-forget: a dead endpoint never blocks or fails the audit write.
//   - SealKey: when set, every rotation appends a chained SEAL record to the
//     fresh log carrying HMAC-SHA256(key=SealKey, msg=<sealed chain head>),
//     which lets holders of shipped copies prove a local file was truncated
//     or replaced. Empty = no seal records.
type AuditConfig struct {
	Enabled bool   `mapstructure:"enabled"`
	Path    string `mapstructure:"path"`
	ShipTo  string `mapstructure:"ship_to"`
	SealKey string `mapstructure:"seal_key"`
}

// AgentConfig holds agent lifecycle settings.
type AgentConfig struct {
	BaseDataDir       string `mapstructure:"base_data_dir"`
	SSHDir            string `mapstructure:"ssh_dir"`
	PortRangeStart    uint32 `mapstructure:"port_range_start"`
	PortRangeEnd      uint32 `mapstructure:"port_range_end"`
	PortRangePerAgent uint32 `mapstructure:"port_range_per_agent"`
	// NetworkMode is the daemon-wide DEFAULT network-isolation mode
	// (NET-BUNKER-010) new spawns resolve to when the spawn request does not
	// name one: "shared" (the declared default, spec §5.1), "systemd"
	// (NET-BUNKER-002, PrivateNetwork=yes on the dockerd unit), or "hidepid"
	// (NET-BUNKER-011, the config alias for procvis/ProtectProc=invisible).
	// Empty = unset = the built-in default (netmode.DefaultMode), which keeps
	// every spawn byte-identical to pre-surface behavior. Per-agent selection
	// rides SpawnAgentRequest.network_mode; precedence flag > env
	// (BUNKERD_NETWORK_MODE) > this config > default via
	// Config.ResolveNetworkMode. An unknown value fails config Validate
	// (refuse to start) and re-fails loudly in the resolver — a typo can
	// never silently resolve to a different boundary.
	NetworkMode string `mapstructure:"network_mode"`
	// ProcVis carries the ISO-001 real-host /proc gate inputs: the proc
	// group the daemon holds on the /proc mount when the procvis mode is
	// served. The gate is per-spawn (refuse when the host cannot provide
	// the boundary), so the config only decides whether the daemon opted
	// into the group-holding posture — no boot-time host change is made
	// by this field (never a remount at boot; that is an operator action).
	ProcVis            ProcVisConfig `mapstructure:",squash"`
	MaxAgents          uint32        `mapstructure:"max_agents"`
	DefaultCPUQuota    float64       `mapstructure:"default_cpu_quota"`
	DefaultMemoryBytes uint64        `mapstructure:"default_memory_bytes"`
	// DefaultDiskBytes is the per-agent PER-FILE size cap (systemd
	// LimitFSIZE → RLIMIT_FSIZE) applied to a spawned agent's dockerd unit
	// and user slice. It is NOT a total-disk quota: no mechanism in bunker
	// counts an agent's aggregate on-disk usage, so a value of N does not
	// bound the agent to N bytes (DF-BUNKER-54). Real total-disk
	// enforcement — per-user filesystem quotas — is GAP-161 and is not
	// implemented; reporting surfaces must therefore present this number as
	// a per-file cap. Note also that a finite RLIMIT_FSIZE crash-loops .NET
	// apps that ftruncate a large sparse file at first boot (EFBIG →
	// SIGXFSZ), which is why internal/agent/SKILL.md documents 0 (off) as
	// the good configuration.
	DefaultDiskBytes           uint64        `mapstructure:"default_disk_bytes"`
	DefaultMaxProcesses        uint64        `mapstructure:"default_max_processes"`
	DefaultMaxOpenFiles        uint64        `mapstructure:"default_max_open_files"`
	DefaultMaxDockerContainers uint32        `mapstructure:"default_max_docker_containers"`
	DefaultTTL                 time.Duration `mapstructure:"default_ttl"`
	// GAP-118 DoS-containment knobs. These are ADMIN-OVERRIDE inputs to the
	// tier table (internal/agent/isolation.go containmentForPreset), NOT a
	// second source of tier values: the docs/presets/knob-safety-matrix.md
	// verdicts decide what each tier emits, and a zero value here means "the
	// tier table decides". -1 (or a positive value) overrides the tier for
	// operators who must deviate; anything below -1 is a misconfiguration and
	// fails validation.
	//
	// DefaultMemorySwapMaxBytes maps to systemd MemorySwapMax / cgroup v2
	// memory.swap.max. The matrix's tiers emit 0 (bar swap — under-
	// provisioning must fail loudly) or leave the host default (open tier);
	// 0 here is INDISTINGUISHABLE from "tier table decides", so an operator
	// who wants the open tier to bar swap explicitly sets -1... which is the
	// measured-UNSAFE direction (matrix: bar-swap on open converts a
	// would-have-completed run into an OOM), so -1 means "host default /
	// opt OUT of the tier's bar-swap", never "infinity". Validation rejects
	// everything below -1.
	DefaultMemorySwapMaxBytes int64 `mapstructure:"default_memory_swap_max_bytes"`
	// DefaultMemoryHighBytes maps to systemd MemoryHigh / cgroup v2
	// memory.high (the soft throttle). 0 = the tier table decides (matrix:
	// 90%/90% of MemoryMax for standard/hardened, off for open). A positive
	// value overrides the tier's cushion in bytes.
	DefaultMemoryHighBytes int64 `mapstructure:"default_memory_high_bytes"`
	// DefaultMemoryOOMGroup would map to systemd MemoryOOMGroup / cgroup v2
	// memory.oom.group. It is a BREAK-GLASS flag and validation REJECTS true:
	// the GAP-114 matrix measured the knob UNMEASURED-here (the systemd 259
	// user manager refuses the property; delegated cgroupfs writes EACCES)
	// and blocked it from default-on. The only sanctioned way to arm it is a
	// tier that requests it (hostile), never a daemon-wide default that
	// bypasses the tier table. Left as a config field so the refusal carries
	// a name operators can grep, and so a capable-host measurement can flip
	// the matrix verdict in one later row.
	DefaultMemoryOOMGroup bool `mapstructure:"default_memory_oom_group"`
	// DefaultIOWeight maps to systemd IOWeight / cgroup v2 io.weight. The
	// matrix measured the knob INERT on uncontended NVMe: no tier defaults
	// it; a positive value opts this daemon in (spinning-disk/shared-bus
	// hosts) for every tier. Range 1..10000 (kernel io.weight range).
	DefaultIOWeight int64 `mapstructure:"default_io_weight"`
	// DefaultIOWriteBps maps to systemd IOWriteBandwidthMax / cgroup v2
	// io.max wbps, applied to the WHOLE disk device (io.max rejects
	// partitions — measured). 0 = the tier table decides (matrix: opt-in on
	// standard, off on open). The floor for a positive value is the matrix's
	// measured 20MiB/s: nothing below it was ever measured, and under the
	// experience-budget rule an unmeasured cost may not ship.
	DefaultIOWriteBps int64 `mapstructure:"default_io_write_bps"`
	// ImageSpec holds the GAP-064 image-customization policy.
	ImageSpec ImageSpecConfig `mapstructure:"image_spec"`
	// Egress holds the GAP-134 per-agent egress policy defaults (the
	// daemon-wide mode + the admin-managed allowlist). Zero value = open =
	// exactly the pre-GAP-134 behavior, byte for byte. The per-spawn
	// override rides SpawnAgentRequest.egress_mode; the vocabulary and the
	// firewall mechanics live in internal/egress.
	Egress EgressConfig `mapstructure:"egress"`
	// RootlessInstallerCacheDir is the host-level directory where downloaded
	// rootless Docker installers are cached between spawns (GAP-091). On a
	// cache hit a fresh-agent spawn skips the ~93MB get.docker.com download
	// entirely. Empty string keeps the legacy behavior: every spawn downloads
	// from the network. Env override: BUNKER_ROOTLESS_INSTALLER_CACHE_DIR.
	RootlessInstallerCacheDir string `mapstructure:"rootless_installer_cache_dir"`
	// Registry holds the GAP-070 durable agent registry settings.
	Registry RegistryConfig `mapstructure:"registry"`
	// Reconciliation holds the GAP-070 startup reconciliation policy.
	Reconciliation ReconciliationConfig `mapstructure:"reconciliation"`
	// Isolation holds the GAP-075 per-agent /tmp + shared-scratch policy.
	Isolation IsolationConfig `mapstructure:"isolation"`
	// HardenedUnitProperties arms the GAP-119 unit-sandboxing property set on
	// every agent spawn unit (the per-agent rootless-dockerd transient unit).
	// It is the guarded/hostile-deployment opt-in and it is OFF by default:
	// with it off no property is added and the systemd-run argv stays
	// byte-identical to a daemon without the feature.
	//
	// The set is not a menu — the daemon renders exactly the properties
	// MEASURED to leave the rootless userns start path working
	// (RestrictSUIDSGID, ProtectKernelTunables, ProtectKernelModules,
	// ProtectClock, ProtectHostname), and it deliberately omits the candidates
	// measured to break that path (NoNewPrivileges, CapabilityBoundingSet=,
	// RestrictNamespaces, SystemCallFilter, ProtectSystem=strict,
	// ProtectHome) — see internal/agent/unit_hardening.go for the per-property
	// classification, risk line and re-runnable evidence
	// (probes/knob-safety/probe-h-unit-hardening.sh). A knob that cannot be
	// applied safely is not a weaker knob, it is a spawn failure: rootlesskit
	// cannot map uids and dockerd never starts.
	//
	// Env override: BUNKERD_AGENT_HARDENED_UNIT_PROPERTIES.
	HardenedUnitProperties bool `mapstructure:"hardened_unit_properties"`
	// DestroyHomePolicy selects what destroy does with an agent's home
	// directory before the Linux user is removed (DF-BUNKER-33):
	// "archive" (the default) tars the home into DestroyArchiveDir and
	// VERIFIES the archive before running `userdel -rf`; "purge" keeps the
	// historical behavior and destroys the home together with the user.
	// Any other value resolves to the default — a typo must never silently
	// re-enable the unrecoverable delete.
	DestroyHomePolicy string `mapstructure:"destroy_home_policy"`
	// DestroyArchiveDir is the host-level directory destroy writes home
	// archives into (one <agent-id>-<UTC timestamp>.tar.gz per destroy,
	// containing everything userdel -rf is about to delete). The daemon
	// (root) creates it on demand as 0700. Empty string keeps the
	// documented default below: an empty value NEVER disarms the archive —
	// destroy_home_policy: purge is the documented way to opt out.
	// Env override: BUNKERD_AGENT_DESTROY_ARCHIVE_DIR (empty = unset).
	DestroyArchiveDir string `mapstructure:"destroy_archive_dir"`
	// DestroyArchiveKeep bounds the archive directory's retention (INFRA-
	// BACKUP-01): after each SUCCESSFUL destroy archive, the oldest
	// *.tar.gz files are pruned so only the newest N remain. Without this
	// bound the archive dir grows forever — on 2026-09-21 bunker-mvp
	// accumulated 1394 tarballs (~130G, no pruning anywhere) and filled
	// its disk to 100%, red-flagging the root-suite CI. The default is 20
	// (matching the manual emergency cleanup that kept the 20 newest).
	// 0 = explicit OPT-OUT: pruning is disabled entirely. Unset defaults
	// to 20 via the viper default below. Negative values are treated as
	// 0 (disabled), not as the default. Env override:
	// BUNKERD_AGENT_DESTROY_ARCHIVE_KEEP.
	DestroyArchiveKeep int `mapstructure:"destroy_archive_keep"`
	// DestroyArchiveMaxBytes is an optional TOTAL-SIZE cap on the archive
	// directory: when the sum of the archive files exceeds it, the oldest
	// files are deleted oldest-first until the total is under the cap
	// (always retaining the single newest archive). 0 (the default)
	// disables the cap. It applies alongside DestroyArchiveKeep, after
	// the keep pass. Env override:
	// BUNKERD_AGENT_DESTROY_ARCHIVE_MAX_BYTES.
	DestroyArchiveMaxBytes int64 `mapstructure:"destroy_archive_max_bytes"`
	// GAP-118 DoS-containment admin overrides. See the per-field comments
	// above (search DefaultMemorySwapMaxBytes): zero = the tier table in
	// internal/agent/isolation.go decides, -1/positive = an operator
	// override, and Validate() rejects values outside the measured envelope.
	Containment ContainmentKnobs `mapstructure:"containment"`
}

// Measured bounds for the GAP-118 containment knobs. Every number here comes
// from docs/presets/knob-safety-matrix.md (GAP-114, measured on this host
// 2026-09-22); nothing is guessed. If the matrix is re-measured, these bounds
// move with it.
const (
	// MinContainmentIOWriteBps is the LOWEST measured-enforced write bound
	// (the matrix's hostile 20MiB/s cell, probe-e-iobounds.sh: "21.0 MB/s
	// against a 20MiB/s cap"). A configured bound below it was never
	// measured and is refused.
	MinContainmentIOWriteBps = 20 * 1024 * 1024
	// MaxContainmentIOWriteBps is a sanity ceiling: above it the knob no
	// longer bounds anything on any host this code base targets, and a typo
	// (a GB/s value) must fail at load, not throttle nothing in production.
	MaxContainmentIOWriteBps = 2 * 1024 * 1024 * 1024
	// MinContainmentIOWeight / MaxContainmentIOWeight are the kernel
	// io.weight range (1..10000; the matrix measured docker mapping
	// `--blkio-weight 150` to io.weight default 1415).
	MinContainmentIOWeight = 1
	MaxContainmentIOWeight = 10000
)

// ContainmentKnobs carries the GAP-118 DoS-containment admin overrides on the
// agent config. Zero values mean "the tier table decides"; see the per-field
// comments on AgentConfig for the exact override semantics.
type ContainmentKnobs struct {
	// MemorySwapMaxBytes, MemoryHighBytes and IOWriteBps mirror the
	// AgentConfig fields of the same purpose; kept on the nested block so
	// operators configure a coherent group under agent.containment.*.
	// Validate() enforces that the nested block and the flat fields never
	// disagree.
	MemorySwapMaxBytes int64 `mapstructure:"memory_swap_max_bytes"`
	MemoryHighBytes    int64 `mapstructure:"memory_high_bytes"`
	IOWriteBps         int64 `mapstructure:"io_write_bps"`
	// MemoryOOMGroup is refused true by Validate (matrix: UNMEASURED,
	// blocked from default-on; the user manager refuses the property).
	MemoryOOMGroup bool `mapstructure:"memory_oom_group"`
	// IOWeight opts this daemon into the IOWeight knob on every tier (no
	// tier defaults it — matrix: inert on uncontended NVMe).
	IOWeight int64 `mapstructure:"io_weight"`
}

// Validate rejects containment values outside the measured envelope. It is
// the config-load half of the fail-loud rule: a bad knob must never reach
// spawn as a silently degraded set.
func (k ContainmentKnobs) Validate() error {
	for _, c := range []struct {
		name  string
		value int64
		min   int64
		max   int64
	}{
		// The only accepted negative is -1 (release the tier knob back to
		// the host default); 0 means "the tier table decides"; positive
		// values are byte overrides (memory_high) or opt-ins within their
		// measured/range bounds.
		{"agent.containment.memory_swap_max_bytes", k.MemorySwapMaxBytes, -1, -1},
		{"agent.containment.memory_high_bytes", k.MemoryHighBytes, -1, math.MaxInt64},
		{"agent.containment.io_weight", k.IOWeight, MinContainmentIOWeight, MaxContainmentIOWeight},
		{"agent.containment.io_write_bps", k.IOWriteBps, MinContainmentIOWriteBps, MaxContainmentIOWriteBps},
	} {
		if c.value == 0 {
			continue
		}
		if c.value < c.min || c.value > c.max {
			if c.min == c.max {
				return fmt.Errorf("%s: only -1 (release the tier knob / host default) is accepted, got %d", c.name, c.value)
			}
			return fmt.Errorf("%s: must be 0 (tier table decides), -1 (release), or between %d and %d — got %d", c.name, c.min, c.max, c.value)
		}
	}
	if k.MemoryOOMGroup {
		return fmt.Errorf("agent.containment.memory_oom_group is refused: the knob is UNMEASURED on this host (systemd user manager refuses MemoryOOMGroup=; see docs/presets/knob-safety-matrix.md) and is blocked from any default-on; it can only be armed by a tier that requests it")
	}
	return nil
}

// mergeErr reports an inconsistency between the flat AgentConfig overrides
// and the nested containment block.
func containmentMergeErr(name string) error {
	return fmt.Errorf("agent.%s and agent.containment.* disagree; set only one (containment.* wins)", name)
}

// Destroy-home policy values accepted by AgentConfig.DestroyHomePolicy.
const (
	// DestroyPolicyArchive archives an agent's home before the recursive
	// delete and only deletes once the archive is verified. Default.
	DestroyPolicyArchive = "archive"
	// DestroyPolicyPurge deletes the home with the user (legacy behavior).
	DestroyPolicyPurge = "purge"
)

// DefaultDestroyArchiveDir is where agent home archives are written when no
// archive directory is configured. It follows the other /var/backups-style
// host data directories: root-owned, created on demand.
const DefaultDestroyArchiveDir = "/var/backups/bunker"

// DefaultDestroyArchiveKeep is how many archived agent homes survive in the
// archive dir when destroy_archive_keep is unset (INFRA-BACKUP-01). It
// matches the 2026-09-21 bunker-mvp emergency cleanup precedent, which kept
// the 20 newest of 1394 accumulated archive tarballs.
const DefaultDestroyArchiveKeep = 20

// DestroyHomePolicyOrDefault returns the effective destroy-home policy.
// Anything other than an explicit "purge" resolves to "archive": the archive
// is the recoverable direction, so a typo, an empty value or a config file
// written before DF-BUNKER-33 can never silently restore the destructive
// default.
func (a *AgentConfig) DestroyHomePolicyOrDefault() string {
	if strings.EqualFold(strings.TrimSpace(a.DestroyHomePolicy), DestroyPolicyPurge) {
		return DestroyPolicyPurge
	}
	return DestroyPolicyArchive
}

// DestroyArchiveDirOrDefault returns the directory home archives are written
// into, falling back to DefaultDestroyArchiveDir for an empty value (see the
// field comment: an empty value never disarms the archive).
func (a *AgentConfig) DestroyArchiveDirOrDefault() string {
	if dir := strings.TrimSpace(a.DestroyArchiveDir); dir != "" {
		return dir
	}
	return DefaultDestroyArchiveDir
}

// DestroyArchiveKeepOrZero returns the effective post-archive keep count.
// The distinction between "unset" and "explicit 0" lives in the env/viper
// binding, not here: Load() applies DefaultDestroyArchiveKeep through
// viper.SetDefault so an UNSET or ABSENT key arrives as 20, while an
// explicit destroy_archive_keep: 0 (from YAML or env) reaches the struct as
// 0 and disables pruning entirely. This getter treats 0 and any negative
// value as disabled (returning 0) — it never converts a 0 back to the
// default, so an operator's explicit opt-out survives the round trip.
func (a *AgentConfig) DestroyArchiveKeepOrZero() int {
	if a.DestroyArchiveKeep < 0 {
		return 0
	}
	return a.DestroyArchiveKeep
}

// IsolationConfig is the GAP-075 isolation policy. Every agent runs with an
// ENFORCED private /tmp (a per-session pam_namespace instance for SSH
// sessions, PrivateTmp=yes for every transient systemd unit). The ONLY
// sanctioned cross-agent exchange point is the shared scratch directory,
// which is group/setgid and bounded per agent.
//
// The private-/tmp half has no toggle: an isolation boundary that can be
// switched off silently is not a boundary. The knobs below say WHERE the
// exchange point lives and HOW MUCH each agent may leave there.
type IsolationConfig struct {
	// AgentGroup is the isolation group every agent joins. It has two jobs:
	// the fail-closed pam_exec precondition requires the membership of every
	// agent session it verifies (ordinary operator sessions are scoped out by
	// name and never reach it), and it owns the shared-scratch tree so peers
	// can read each other's exchanged files. Membership is granted to every
	// agent at spawn whether or not SharedScratchEnabled is set — the group is
	// the isolation identity, not a feature toggle. Default bunker-agents.
	AgentGroup string `mapstructure:"agent_group"`
	// SharedScratchEnabled gates the cross-agent exchange directory. When
	// false, agents keep their private /tmp and simply have no sanctioned
	// way to hand files to one another.
	SharedScratchEnabled bool `mapstructure:"shared_scratch_enabled"`
	// SharedScratchRoot is the exchange directory (root-owned, setgid,
	// group-visible). Default /srv/bunker-share.
	SharedScratchRoot string `mapstructure:"shared_scratch_root"`
	// SharedScratchGroup is accepted as a legacy alias for AgentGroup: the
	// first GAP-075 revision called the (single) group "shared_scratch_group".
	// Prefer agent_group.
	SharedScratchGroup string `mapstructure:"shared_scratch_group"`
	// SharedScratchPerAgentBytes caps ONE agent's scratch directory
	// (kernel-enforced tmpfs size). A scratch that cannot be mounted at the
	// cap is not created at all — the bound is never skipped.
	SharedScratchPerAgentBytes uint64 `mapstructure:"shared_scratch_per_agent_bytes"`
	// PrivateTmpRoot is the pam_namespace instance parent for /tmp. One
	// instance directory per agent holds that agent's private /tmp.
	PrivateTmpRoot string `mapstructure:"private_tmp_root"`
}

// Defaults fills unset isolation fields with the values hostsetup provisions
// and hostsetup.DefaultOptions() expects. Kept in one place so config,
// installer and daemon can never disagree about where the boundary lives.
func (c *IsolationConfig) Defaults() {
	if c.AgentGroup == "" {
		// Legacy alias: an explicit shared_scratch_group wins over the
		// default so an existing deployment keeps its group name.
		if c.SharedScratchGroup != "" {
			c.AgentGroup = c.SharedScratchGroup
		} else {
			c.AgentGroup = hostsetup.DefaultAgentGroup
		}
	}
	if c.SharedScratchGroup == "" {
		c.SharedScratchGroup = c.AgentGroup
	}
	if c.SharedScratchRoot == "" {
		c.SharedScratchRoot = hostsetup.DefaultScratchRoot
	}
	if c.SharedScratchPerAgentBytes == 0 {
		c.SharedScratchPerAgentBytes = hostsetup.DefaultScratchMaxBytes
	}
	if c.PrivateTmpRoot == "" {
		c.PrivateTmpRoot = hostsetup.DefaultTmpInstanceRoot
	}
}

// RegistryConfig is the GAP-070 durable agent lifecycle registry policy: an
// append-only JSONL event log (spawn/heartbeat/destroy) that bunkerd replays
// at startup so agent state survives a daemon restart.
type RegistryConfig struct {
	// Enabled gates durable persistence. When false the daemon behaves
	// exactly as before GAP-070 (in-memory tracker only) and `bunker
	// registry compact` has nothing to compact.
	Enabled bool `mapstructure:"enabled"`
	// Path is the active registry file (mode 0600). Rotated backups are
	// Path.1 … Path.<max_backups>.
	Path string `mapstructure:"path"`
	// MaxBytes caps the active file before it is rotated.
	MaxBytes int64 `mapstructure:"max_bytes"`
	// MaxBackups is the number of rotated files retained.
	MaxBackups int `mapstructure:"max_backups"`
	// KnownIDCap bounds the destroyed-agent ID index that compaction
	// persists (newest kept), which is what keeps a repeated destroy
	// idempotent after compaction.
	KnownIDCap int `mapstructure:"known_id_cap"`
}

// ReconciliationConfig controls what bunkerd does at startup with agents
// found in one store but not the other.
type ReconciliationConfig struct {
	// Mode is "destroy" (default) or "adopt".
	//
	//   destroy — a bunker-* system user that the registry does not know is
	//             removed from the host.
	//   adopt   — such an orphan is re-registered in the tracker and its
	//             exact persisted port reservation is restored, so a later
	//             spawn cannot double-allocate the same ports.
	Mode string `mapstructure:"mode"`

	// OrphanSweepGuardDisabled turns OFF the boot-time bulk-destroy guard
	// (REV-BUNKER-P1-PATCH). The guard refuses the whole orphan sweep —
	// destroys nothing — when the durable registry cannot vouch for the
	// host AND the sweep would remove more than UnprovenOrphanLimit users.
	//
	// The knob is expressed as a DISABLE on purpose: a zero-valued struct
	// (every hand-built config, every test that does not set it) then gets
	// the guard, not the hole. "Fail closed" has to survive not being
	// configured at all. Disabling it is logged as a WARNING at boot.
	OrphanSweepGuardDisabled bool `mapstructure:"orphan_sweep_guard_disabled"`

	// UnprovenOrphanLimit is the largest number of orphans an UNPROVEN
	// sweep may destroy. Above it, the sweep is refused and counted instead
	// (see OrphanSweepGuardDisabled). Provenance is unproven when the
	// replayed live set is EMPTY, or when the registry file did not exist
	// before this boot created it.
	//
	// 0 is meaningful and is the STRICTEST setting — refuse every unproven
	// sweep, even one that would remove a single user — so there is no
	// "unlimited" value here and a zero-valued config can never read as
	// "no limit". There is no upper clamp for the same reason: a large
	// number is a deliberate, greppable operator decision.
	UnprovenOrphanLimit int `mapstructure:"unproven_orphan_limit"`
}

// ReconcileModes are the accepted reconciliation.mode values.
const (
	ReconcileModeDestroy = "destroy"
	ReconcileModeAdopt   = "adopt"
)

// DefaultUnprovenOrphanLimit is how many orphans an unproven sweep may destroy
// before the boot-time bulk-destroy guard refuses the pass
// (REV-BUNKER-P1-PATCH).
//
// The number is derived from the populations on either side, measured rather
// than chosen for comfort:
//
//   - ABOVE the guard must catch a DEPLOYMENT. The production host
//     (bunker-mvp, measured while this row was open) runs FIVE real bunker-*
//     agents, and the legacy H4F host ran seven; the pool geometry allows far
//     more (max_agents). A deployment is therefore a population of 4+ users,
//     and a limit of 5 — the obvious first guess, since e2e-full-battery.sh's
//     section 8 spawns a five-agent burst (e2e-agent-2..5 beside e2e-main) —
//     would leave that very host unprotected: five unknown users, five
//     allowed, sweep proceeds. A threshold that does not cover the deployment
//     we can actually point at is not a guard.
//
//   - BELOW it must not turn into a blanket refusal. A host with a handful of
//     genuine leftovers still sweeps: three unknown users on an unproven
//     registry are removed exactly as before. Four or more now REFUSES, and
//     that refusal is the deliberate cost — it is loud, counted, and names the
//     one config line (or one env var) that raises the limit. A refused sweep
//     costs an operator a restart; a missed one costs the agents.
//
// The residual is inherent to a threshold and is stated in the evidence bundle:
// a deployment SMALLER than the limit (a single-tenant host, say) is not
// protected by it — that is what unproven_orphan_limit: 0 is for, and it is why
// the knob has no "unlimited" encoding for anyone to reach by accident.
const DefaultUnprovenOrphanLimit = 3

// Agent base-data-dir and registry defaults. Kept in sync with
// internal/registry's documented defaults by
// TestRegistryConfigDefaultsMatchRegistryPackage.
const (
	// DefaultAgentBaseDataDir is the production default for
	// agent.base_data_dir: the directory holding this daemon's instance
	// identity, durable registry, API-key store, operator registry and
	// generated secrets. A SECOND daemon on the same host must point
	// agent.base_data_dir at a path of its own — sharing it makes the two
	// daemons share one instance identity, which is what DF-BUNKER-95's boot
	// gate refuses (see DetectForeignInstanceCollision).
	DefaultAgentBaseDataDir = "/var/lib/bunkerd"
	// DefaultRegistryPath is the production registry file.
	DefaultRegistryPath = "/var/lib/bunkerd/agents.jsonl"
	// DefaultRegistryMaxBytes caps the active file at 5 MiB.
	DefaultRegistryMaxBytes int64 = 5 << 20
	// DefaultRegistryMaxBackups is the number of rotated files kept.
	DefaultRegistryMaxBackups = 3
	// DefaultRegistryKnownIDCap bounds the persisted destroyed-ID index.
	DefaultRegistryKnownIDCap = 10000
)

// ImageSpecConfig is server policy for the GAP-064 per-agent image
// customization feature: where customized images are cached and how long a
// single rootless build may take. The validation grammar itself (what a spec
// may contain) is code, not config — see internal/imagespec.
type ImageSpecConfig struct {
	// Enabled gates the feature; when false a spawn carrying an image_spec is
	// rejected with CodeInvalidArgument before any side effect.
	Enabled bool `mapstructure:"enabled"`
	// CacheDir is where canonicalized spec builds are cached on the server
	// (one directory per spec cache key).
	CacheDir string `mapstructure:"cache_dir"`
	// BuildTimeout bounds a single rootless image build.
	BuildTimeout time.Duration `mapstructure:"build_timeout"`
}

// TunnelConfig holds Cloudflare TryCloudflare tunnel settings.
type TunnelConfig struct {
	Enabled        bool          `mapstructure:"enabled"`
	BinaryPath     string        `mapstructure:"binary_path"`
	TunnelPort     uint32        `mapstructure:"tunnel_port"`
	NoAutoupdate   bool          `mapstructure:"no_autoupdate"`
	StartupTimeout time.Duration `mapstructure:"startup_timeout"`
}

// NamedTunnelConfig holds Cloudflare named tunnel settings for custom domain routing.
type NamedTunnelConfig struct {
	Enabled         bool   `mapstructure:"enabled"`
	Name            string `mapstructure:"name"`
	CredentialsFile string `mapstructure:"credentials_file"`
	Domain          string `mapstructure:"domain"`
}

// TailscaleConfig holds Tailscale mesh networking settings for per-agent tailnet IPs.
type TailscaleConfig struct {
	Enabled        bool          `mapstructure:"enabled"`
	BinaryPath     string        `mapstructure:"binary_path"`
	AuthKey        string        `mapstructure:"authkey"`
	StartupTimeout time.Duration `mapstructure:"startup_timeout"`
}

// DefaultServerRequestTimeout is the daemon's default per-request budget
// (server.request_timeout), and it is ALSO the budget a client must not
// undercut. Server handlers wrap the request context in chi's
// middleware.Timeout(server.request_timeout) (internal/server/server.go), and
// a handler that runs an external command with exec.CommandContext hands that
// context straight to the child — when the deadline fires, os/exec SIGKILLs
// the child mid-flight. `bunker destroy`'s fail-closed home archive is exactly
// that shape (the daemon tars the whole agent home before userdel), so a
// client deadline SHORTER than this budget kills the archive and turns every
// destroy of a large home into a home_retained refusal with the agent left
// behind (INT-CI-050: run 36487719950, section 13, `archive home …: signal:
// killed` at 25s against a 30s client deadline).
const DefaultServerRequestTimeout = 300 * time.Second

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		// SURF-014: bulk transfer routes via `bunker cp` by default.
		BulkTransferUsesBunkerCP: true,
		Server: ServerConfig{
			GRPCAddr:       ":9090",
			RESTAddr:       ":8080",
			RequestTimeout: DefaultServerRequestTimeout,
		},
		TLS: TLSConfig{
			Enabled:    false,
			SelfSigned: false,
			MTLS:       false,
			CAFile:     "",
			VerifyCN:   "",
			Hosts:      []string{"localhost"},
		},
		Auth: AuthConfig{
			Enabled:   true,
			Token:     "",
			JWTSecret: "",
			JWTTTL:    6 * time.Hour,
		},
		Agent: AgentConfig{
			BaseDataDir:                "/var/lib/bunkerd",
			SSHDir:                     "/etc/bunkerd/ssh",
			PortRangeStart:             10000,
			PortRangeEnd:               19999,
			PortRangePerAgent:          100,
			MaxAgents:                  100,
			ProcVis:                    ProcVisConfig{ProcGroup: ""},
			DefaultCPUQuota:            2.0,
			DefaultMemoryBytes:         4 * 1024 * 1024 * 1024,  // 4 GiB
			DefaultDiskBytes:           20 * 1024 * 1024 * 1024, // 20 GiB per-file cap (LimitFSIZE), NOT a quota
			DefaultMaxProcesses:        4096,
			DefaultMaxOpenFiles:        65536,
			DefaultMaxDockerContainers: 10,
			DefaultTTL:                 6 * time.Hour,
			ImageSpec: ImageSpecConfig{
				Enabled:      true,
				CacheDir:     "/var/cache/bunkerd/imagespec",
				BuildTimeout: 20 * time.Minute,
			},
			// GAP-091: cache downloaded rootless installers under /var/cache
			// so a fresh-agent spawn no longer depends on get.docker.com
			// throughput. Root-owned mode 0755, one ~93MB file; setting
			// rootless_installer_cache_dir: "" explicitly opts out.
			RootlessInstallerCacheDir: "/var/cache/bunker/rootless-installer",
			// GAP-070: durable registry is ON by default so a daemon
			// restart never forgets its agents. Reconciliation defaults to
			// destroy — an unmanaged bunker-* user is a leftover, not an
			// agent the operator asked to keep.
			Registry: RegistryConfig{
				Enabled:    true,
				Path:       "/var/lib/bunkerd/agents.jsonl",
				MaxBytes:   5 << 20, // 5 MiB
				MaxBackups: 3,
				KnownIDCap: 10000,
			},
			Reconciliation: ReconciliationConfig{
				Mode: ReconcileModeDestroy,
				// REV-BUNKER-P1-PATCH: destroy stays the default — it is
				// the documented semantic (an unmanaged bunker-* user is a
				// leftover) and adopt has its own residual (an adopted
				// orphan carries no TTL, so nothing ever expires it) — but
				// it is DESTROY BEHIND A GUARD: a sweep the registry
				// cannot vouch for is refused, not executed. See
				// DefaultUnprovenOrphanLimit for the threshold's
				// derivation.
				OrphanSweepGuardDisabled: false,
				UnprovenOrphanLimit:      DefaultUnprovenOrphanLimit,
			},
			// DF-BUNKER-33: destroy archives the agent home BEFORE the
			// recursive delete, so a TTL expiry can never again destroy
			// cloned repos (or any other host-owned data an agent held)
			// with no way back. destroy_home_policy: purge restores the
			// historical userdel-only behavior. INFRA-BACKUP-01: retention is
			// bounded by default (keep 20) so the archive dir can never again
			// grow unbounded — an explicit destroy_archive_keep: 0 disables
			// pruning.
			DestroyHomePolicy:  DestroyPolicyArchive,
			DestroyArchiveDir:  DefaultDestroyArchiveDir,
			DestroyArchiveKeep: DefaultDestroyArchiveKeep,
			// GAP-075: the exchange point is ON by default (agents need a
			// sanctioned way to exchange artifacts) and every directory in it
			// is size-capped, so "on" never means "unbounded".
			Isolation: IsolationConfig{
				AgentGroup:                 hostsetup.DefaultAgentGroup,
				SharedScratchEnabled:       true,
				SharedScratchRoot:          hostsetup.DefaultScratchRoot,
				SharedScratchGroup:         hostsetup.DefaultAgentGroup,
				SharedScratchPerAgentBytes: hostsetup.DefaultScratchMaxBytes,
				PrivateTmpRoot:             hostsetup.DefaultTmpInstanceRoot,
			},
		},
		Tunnel: TunnelConfig{
			Enabled:        true,
			BinaryPath:     "cloudflared",
			TunnelPort:     8080,
			NoAutoupdate:   true,
			StartupTimeout: 30 * time.Second,
		},
		NamedTunnel: NamedTunnelConfig{
			Enabled: false,
		},
		Tailscale: TailscaleConfig{
			Enabled:        false,
			BinaryPath:     "tailscale",
			StartupTimeout: 30 * time.Second,
		},
		Audit: AuditConfig{
			Enabled: true,
			Path:    "/var/log/bunkerd/audit.log",
		},
		// GAP-067: containment disclosure is hidden by default. Enabling it
		// changes observable behavior (env var + probe marker), so it must
		// never be on unless the operator asked for it.
		Containment: ContainmentConfig{
			Disclosure: false,
		},
		// GAP-116: the safety preset default is the EMPTY string — the
		// built-in default ("standard" = the shipped five-knob tier,
		// GAP-117). An unset key must produce the exact pre-GAP-116
		// behavior, so the default config never names a preset explicitly.
		Safety: SafetyConfig{
			Preset: "",
		},
	}
}

// Load reads config from the specified path, with env var overrides.
// Config keys are mapped to env vars as BUNKERD_SERVER_GRPC_ADDR, etc.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()

	v := viper.New()
	v.SetConfigFile(path)
	v.SetConfigType("yaml")

	// Env var mapping: BUNKERD_ prefix, nested with _
	v.SetEnvPrefix("BUNKERD")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	// Bind specific env vars to config keys
	_ = v.BindEnv("bulk_transfer_uses_bunker_cp") // same explicit-bind list as the keys below
	_ = v.BindEnv("container_mode_persistent")
	v.BindEnv("server.grpc_addr")
	v.BindEnv("server.rest_addr")
	v.BindEnv("server.request_timeout")
	v.BindEnv("server.h2c_enabled")
	v.BindEnv("server.webdav_enabled")
	v.BindEnv("server.metrics_enabled")
	v.BindEnv("server.webdav_root")
	v.BindEnv("server.h3_enabled")
	v.BindEnv("server.h3_addr")
	v.BindEnv("tls.enabled")
	v.BindEnv("tls.cert_file")
	v.BindEnv("tls.key_file")
	v.BindEnv("tls.auto_tls")
	v.BindEnv("tls.self_signed")
	v.BindEnv("tls.domain")
	v.BindEnv("tls.mtls")
	v.BindEnv("tls.ca_file")
	v.BindEnv("tls.verify_cn")
	v.BindEnv("tls.insecure_dev")
	v.BindEnv("auth.enabled")
	v.BindEnv("auth.token")
	v.BindEnv("auth.jwt_secret")
	v.BindEnv("auth.jwt_ttl")
	// GAP-129 *_FILE indirection. The config-file paths are bound as
	// BUNKERD_AUTH_TOKEN_FILE / BUNKERD_AUTH_JWT_SECRET_FILE; the higher
	// precedence BUNKER_*_FILE vars are read directly in resolveSecret.
	v.BindEnv("auth.token_file")
	v.BindEnv("auth.jwt_secret_file")
	v.BindEnv("agent.base_data_dir")
	v.BindEnv("agent.ssh_dir")
	v.BindEnv("agent.port_range_start")
	v.BindEnv("agent.port_range_end")
	v.BindEnv("agent.port_range_per_agent")
	v.BindEnv("agent.network_mode")
	v.BindEnv("agent.max_agents")
	v.BindEnv("agent.default_cpu_quota")
	v.BindEnv("agent.default_memory_bytes")
	v.BindEnv("agent.default_max_processes")
	v.BindEnv("agent.default_max_open_files")
	v.BindEnv("agent.default_disk_bytes")
	v.BindEnv("agent.default_max_docker_containers")
	v.BindEnv("agent.default_ttl")
	v.BindEnv("agent.rootless_installer_cache_dir")
	v.BindEnv("agent.registry.enabled")
	v.BindEnv("agent.registry.path")
	v.BindEnv("agent.registry.max_bytes")
	v.BindEnv("agent.registry.max_backups")
	v.BindEnv("agent.registry.known_id_cap")
	v.BindEnv("agent.reconciliation.mode")
	v.BindEnv("agent.destroy_home_policy")
	// INFRA-BACKUP-01: destroy_archive_keep gets a viper DEFAULT of 20 so
	// "unset" and "explicitly 0" are distinguishable at the struct — unset
	// resolves to the default keep-20, an explicit 0 (file or env) arrives
	// as 0 and disables pruning. See DestroyArchiveKeepOrZero.
	v.SetDefault("agent.destroy_archive_keep", DefaultDestroyArchiveKeep)
	v.BindEnv("agent.destroy_archive_keep")
	v.BindEnv("agent.destroy_archive_max_bytes")
	v.BindEnv("agent.destroy_archive_dir")
	v.BindEnv("agent.isolation.agent_group")
	v.BindEnv("agent.isolation.shared_scratch_enabled")
	v.BindEnv("agent.isolation.shared_scratch_root")
	v.BindEnv("agent.isolation.shared_scratch_group")
	v.BindEnv("agent.isolation.shared_scratch_per_agent_bytes")
	v.BindEnv("agent.isolation.private_tmp_root")
	// GAP-119: the guarded/hostile unit-sandboxing opt-in. Off unless an
	// operator sets it (file or env); the set itself is code-owned (see
	// internal/agent/unit_hardening.go) — there is no config knob for the
	// individual properties, because the measured-breaker classification is
	// not something a config typo should be able to override.
	// The result is assigned explicitly (errcheck): the only failure mode is a
	// malformed key, and this key is a literal, so the error cannot occur.
	_ = v.BindEnv("agent.hardened_unit_properties")
	v.BindEnv("tunnel.enabled")
	v.BindEnv("tunnel.binary_path")
	v.BindEnv("tunnel.tunnel_port")
	v.BindEnv("tunnel.no_autoupdate")
	v.BindEnv("tunnel.startup_timeout")
	v.BindEnv("named_tunnel.enabled")
	v.BindEnv("named_tunnel.name")
	v.BindEnv("named_tunnel.credentials_file")
	v.BindEnv("named_tunnel.domain")
	v.BindEnv("tailscale.enabled")
	v.BindEnv("tailscale.binary_path")
	v.BindEnv("tailscale.authkey")
	v.BindEnv("tailscale.startup_timeout")
	v.BindEnv("audit.enabled")
	v.BindEnv("audit.path")
	v.BindEnv("audit.ship_to")
	v.BindEnv("audit.seal_key")
	v.BindEnv("containment.disclosure")
	// GAP-116: the config-global safety preset and its env override. The env
	// var is ALSO read directly by ResolveSafetyPreset (it beats the config
	// global there, matching the GAP-067 precedence rule); this binding keeps
	// the viper/automatic-env surface complete for operator introspection.
	v.BindEnv("safety.preset")
	// GAP-118: the DoS-containment admin overrides. The nested block is the
	// documented configuration surface (agent.containment.*); the flat
	// agent.default_* bindings keep the BUNKERD_* env surface complete.
	v.BindEnv("agent.containment.memory_swap_max_bytes")
	v.BindEnv("agent.containment.memory_high_bytes")
	v.BindEnv("agent.containment.memory_oom_group")
	v.BindEnv("agent.containment.io_weight")
	v.BindEnv("agent.containment.io_write_bps")
	v.BindEnv("agent.default_memory_swap_max_bytes")
	v.BindEnv("agent.default_memory_high_bytes")
	v.BindEnv("agent.default_memory_oom_group")
	v.BindEnv("agent.default_io_weight")
	v.BindEnv("agent.default_io_write_bps")

	// BFS-043: the invalidation surface's env bindings, so the BUNKERD_* surface
	// is complete for every declared knob (config file OR env, one spelling).
	v.BindEnv("server.invalidation.watch.enabled")
	v.BindEnv("server.invalidation.watch.heartbeat_ms")
	v.BindEnv("server.invalidation.watch.install_headroom")
	v.BindEnv("server.invalidation.watch.flush_every_ms")
	v.BindEnv("server.invalidation.watch.flush_max_paths")
	v.BindEnv("server.invalidation.watch.scan_limit")
	v.BindEnv("server.invalidation.watch.max_watches")
	v.BindEnv("server.invalidation.push.subscriber_buffer_bytes")
	v.BindEnv("server.invalidation.push.subscriber_buffer_events")
	v.BindEnv("server.invalidation.push.max_subscribers")
	v.BindEnv("server.invalidation.push.write_deadline_ms")
	v.BindEnv("server.invalidation.push.max_event_bytes")

	// Read config file if it exists
	if _, err := os.Stat(path); err == nil {
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("read config %s: %w", path, err)
		}
	}

	if err := v.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}

	// GAP-129: resolve the control-plane credentials from their *_FILE
	// sources BEFORE anything can gate on them (CheckAuth, server.New, the
	// apikey manager). A path that was set but unreadable fails here, i.e.
	// before any listener binds — never as a silently weaker credential.
	if err := cfg.ResolveSecrets(); err != nil {
		return nil, fmt.Errorf("resolve secrets: %w", err)
	}

	return cfg, nil
}

// Validate checks that the configuration is usable.
func (c *Config) Validate() error {
	if c.Server.GRPCAddr == "" {
		return fmt.Errorf("server.grpc_addr is required")
	}
	// DOGFOOD-015: server.spawn_request_timeout is the escape hatch for a host
	// slower than the derived budget (SpawnRequestTimeout). A non-positive
	// value means "derive it", so only a POSITIVE value is range-checked — and
	// a value SHORTER than the ordinary per-request timeout is refused: it
	// would kill spawns at a bound the daemon applies to every other RPC,
	// which is the defect this knob exists to fix.
	if c.Server.SpawnRequestTimeout > 0 && c.Server.SpawnRequestTimeout <= c.Server.RequestTimeout {
		return fmt.Errorf("server.spawn_request_timeout (%s) must be longer than server.request_timeout (%s): a spawn budget at or below the ordinary bound kills spawns mid-stage",
			c.Server.SpawnRequestTimeout, c.Server.RequestTimeout)
	}
	if c.Server.MetricsEnabled {
		host, _, err := net.SplitHostPort(c.Server.RESTAddr)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("server.metrics_enabled requires server.rest_addr to be an IP loopback address (127.0.0.0/8 or ::1), got %q", c.Server.RESTAddr)
		}
	}
	// BFS-006: the WebDAV surface is opt-in and, once opted in, must have a
	// served tree. Fail before any listener opens rather than mounting a
	// surface that answers 500 to every request — and require an absolute
	// path so the served tree cannot silently depend on the daemon's working
	// directory (cron and systemd start it from different places).
	if c.Server.WebDAVEnabled {
		if c.Server.WebDAVRoot == "" {
			return fmt.Errorf("server.webdav_root is required when server.webdav_enabled is true")
		}
		if !filepath.IsAbs(c.Server.WebDAVRoot) {
			return fmt.Errorf("server.webdav_root must be an absolute path (got %q)", c.Server.WebDAVRoot)
		}
	}
	// BFS-043: the invalidation block is resolved and validated HERE, before any
	// listener binds. A knob the daemon cannot obey stops the boot with its name,
	// its value and its range — it is never silently replaced by the declared
	// default (BFS-031/BFS-032's class: a bound reported and not enforced).
	if _, err := c.InvalidationValues(); err != nil {
		return err
	}
	// BFS-007: h3 is the one transport that cannot be offered on an
	// unencrypted listener — QUIC always encrypts — so the incoherent pair is
	// refused here, before any socket opens, rather than silently serving a
	// TCP-only daemon that the operator believes carries HTTP/3 (BFS-002 §4).
	// The address is validated in the same place: a UDP bind needs host:port,
	// and a malformed value must fail at config load, not as a bind error
	// after the other listeners are already up.
	if c.Server.H3Enabled {
		if !c.TLS.Enabled {
			return fmt.Errorf("server.h3_enabled requires tls.enabled: QUIC always encrypts, so HTTP/3 cannot be served on a cleartext listener")
		}
		if c.Server.H3Addr != "" {
			if _, _, err := net.SplitHostPort(c.Server.H3Addr); err != nil {
				return fmt.Errorf("server.h3_addr must be host:port (got %q)", c.Server.H3Addr)
			}
		}
	}
	if c.TLS.Enabled {
		if c.TLS.AutoTLS {
			if c.TLS.Domain == "" {
				return fmt.Errorf("tls.domain is required when auto_tls is enabled")
			}
		} else if c.TLS.SelfSigned {
			if c.TLS.CertFile == "" {
				c.TLS.CertFile = "/etc/bunkerd/tls/cert.pem"
			}
			if c.TLS.KeyFile == "" {
				c.TLS.KeyFile = "/etc/bunkerd/tls/key.pem"
			}
		} else {
			if c.TLS.CertFile == "" {
				return fmt.Errorf("tls.cert_file is required when TLS is enabled without auto_tls or self_signed")
			}
			if c.TLS.KeyFile == "" {
				return fmt.Errorf("tls.key_file is required when TLS is enabled without auto_tls or self_signed")
			}
		}
		if c.TLS.MTLS && c.TLS.CAFile == "" {
			return fmt.Errorf("tls.ca_file is required when mtls is enabled")
		}
	}
	switch c.Agent.Registry.Defaults(); c.Agent.Registry.Enabled {
	case true:
		if c.Agent.Registry.Path == "" {
			return fmt.Errorf("agent.registry.path is required when the registry is enabled")
		}
		if c.Agent.Registry.MaxBytes <= 0 {
			return fmt.Errorf("agent.registry.max_bytes must be > 0")
		}
		if c.Agent.Registry.MaxBackups <= 0 {
			return fmt.Errorf("agent.registry.max_backups must be > 0")
		}
	}
	if err := c.Agent.Reconciliation.Validate(); err != nil {
		return err
	}
	// GAP-116: an unknown safety.preset must refuse to start (fail loud) —
	// a typoed preset name can never silently resolve to a different knob
	// set at spawn time.
	if err := c.Safety.Validate(); err != nil {
		return err
	}
	// NET-BUNKER-010: an unknown agent.network_mode must refuse to start
	// (fail loud, spec §5.2 refuse-loudly) — a typoed mode name can never
	// silently resolve to a different network boundary at spawn time. Empty
	// is the unset default (netmode.DefaultMode = "shared") and always
	// passes.
	if c.Agent.NetworkMode != "" && !ValidNetworkMode(c.Agent.NetworkMode) {
		return fmt.Errorf("agent.network_mode must be one of %v, got %q", ValidNetworkModes(), c.Agent.NetworkMode)
	}
	// ISO-001: a CONFIGURED proc group must be a single, nameable token —
	// a malformed group name never surfaces later as a spawn refusal. An
	// EMPTY group is legitimate: the daemon did not opt into the
	// group-holding posture and serves shared/systemd (which never read
	// this value).
	if err := c.Agent.ProcVis.Validate(); err != nil {
		return err
	}
	// GAP-134: an unknown agent.egress.mode (or a malformed allowlist
	// entry) must refuse to start — a typoed egress mode can never
	// silently resolve to a different (weaker or stronger) network policy
	// at spawn time. Empty is the unset default (open) and always passes.
	if err := c.Agent.Egress.Validate(); err != nil {
		return err
	}
	// GAP-118: the DoS-containment admin overrides are validated where they
	// are configured, so a typoed knob value fails at load — never as a
	// half-applied set at spawn. A knob set in BOTH shapes (flat field and
	// nested block) is ambiguous about intent and rejected; containment.*
	// wins for single-shape configuration.
	if err := c.Agent.Containment.Validate(); err != nil {
		return err
	}
	k := c.Agent.Containment
	switch {
	case c.Agent.DefaultMemorySwapMaxBytes != 0 && k.MemorySwapMaxBytes != 0:
		return containmentMergeErr("default_memory_swap_max_bytes")
	case c.Agent.DefaultMemoryHighBytes != 0 && k.MemoryHighBytes != 0:
		return containmentMergeErr("default_memory_high_bytes")
	case c.Agent.DefaultIOWriteBps != 0 && k.IOWriteBps != 0:
		return containmentMergeErr("default_io_write_bps")
	case c.Agent.DefaultIOWeight != 0 && k.IOWeight != 0:
		return containmentMergeErr("default_io_weight")
	case c.Agent.DefaultMemoryOOMGroup && k.MemoryOOMGroup:
		return containmentMergeErr("default_memory_oom_group")
	}
	// The flat fields carry the same envelope as the nested block.
	flat := ContainmentKnobs{
		MemorySwapMaxBytes: c.Agent.DefaultMemorySwapMaxBytes,
		MemoryHighBytes:    c.Agent.DefaultMemoryHighBytes,
		IOWriteBps:         c.Agent.DefaultIOWriteBps,
		MemoryOOMGroup:     c.Agent.DefaultMemoryOOMGroup,
		IOWeight:           c.Agent.DefaultIOWeight,
	}
	if err := flat.Validate(); err != nil {
		return err
	}
	// FLEET-INFRA-1: relate agent.max_agents to the port pool's capacity.
	// The defaults (100 agents, 100 ranges over 10000-19999@100) are only
	// coincidentally equal — nothing used to check the RELATION, so any
	// operator override of either side silently re-created the exact
	// "port range pool exhausted with 2/8 agents live" shape that FLEET-INFRA-1
	// consolidates: past min(agents, ranges) spawns, every further spawn fails
	// at StagePortAlloc no matter how idle the host is. An allocator can also
	// be DISABLED by a malformed pool (NewPortAllocator error → nil portAlloc,
	// spawn falls back to the full configured range) — that state is loud at
	// boot (Warn) and intentionally allowed, so it is not validated here.
	if c.Agent.PortRangePerAgent > 0 {
		totalPorts := uint64(c.Agent.PortRangeEnd) - uint64(c.Agent.PortRangeStart) + 1
		numRanges := totalPorts / uint64(c.Agent.PortRangePerAgent)
		if numRanges == 0 {
			return fmt.Errorf("agent.port_range: %d-%d is too small for %d ports per agent "+
				"(0 complete sub-ranges): the port allocator would be disabled and every "+
				"agent would share the full %d-%d range",
				c.Agent.PortRangeStart, c.Agent.PortRangeEnd, c.Agent.PortRangePerAgent,
				c.Agent.PortRangeStart, c.Agent.PortRangeEnd)
		}
		if c.Agent.MaxAgents > 0 && uint64(c.Agent.MaxAgents) > numRanges {
			return fmt.Errorf("agent.max_agents (%d) exceeds the port pool capacity (%d ranges: "+
				"%d-%d at %d ports per agent): past %d agents every spawn fails with 'port range "+
				"pool exhausted' — lower max_agents or widen the pool / raise port_range_per_agent",
				c.Agent.MaxAgents, numRanges,
				c.Agent.PortRangeStart, c.Agent.PortRangeEnd, c.Agent.PortRangePerAgent,
				numRanges)
		}
	}
	return nil
}

// Defaults fills in zero-valued registry settings so a config file that only
// sets a path still gets the documented caps.
func (r *RegistryConfig) Defaults() {
	if r.Path == "" {
		r.Path = DefaultRegistryPath
	}
	if r.MaxBytes <= 0 {
		r.MaxBytes = DefaultRegistryMaxBytes
	}
	if r.MaxBackups <= 0 {
		r.MaxBackups = DefaultRegistryMaxBackups
	}
	if r.KnownIDCap <= 0 {
		r.KnownIDCap = DefaultRegistryKnownIDCap
	}
}

// Validate normalises and checks the reconciliation mode. An empty mode means
// the documented default (destroy).
func (r *ReconciliationConfig) Validate() error {
	if r.Mode == "" {
		r.Mode = ReconcileModeDestroy
	}
	// REV-BUNKER-P1-PATCH: the guard's limit has no "unlimited" encoding — 0
	// is the strictest legitimate setting (refuse every unproven sweep) and
	// a negative value is a typo, not a policy, so it never silently reads
	// as "large". Turning the guard off is the explicit, greppable
	// OrphanSweepGuardDisabled.
	if r.UnprovenOrphanLimit < 0 {
		return fmt.Errorf("agent.reconciliation.unproven_orphan_limit must be >= 0, got %d "+
			"(0 refuses every unproven sweep; disable the guard with "+
			"agent.reconciliation.orphan_sweep_guard_disabled instead)", r.UnprovenOrphanLimit)
	}
	switch r.Mode {
	case ReconcileModeDestroy, ReconcileModeAdopt:
		return nil
	default:
		return fmt.Errorf("agent.reconciliation.mode must be %q or %q, got %q",
			ReconcileModeDestroy, ReconcileModeAdopt, r.Mode)
	}
}

// SweepGuardEnabled reports whether the boot-time bulk-destroy guard
// (REV-BUNKER-P1-PATCH) is armed for the orphan sweep. It is the negation of
// the disable knob, so a zero-valued ReconciliationConfig — the shape a
// hand-built config or an unconfigured deployment has — reports the guard
// as ARMED rather than absent: the guard's whole purpose is fail-closed
// behaviour on a tree that was never configured for it.
func (r *ReconciliationConfig) SweepGuardEnabled() bool {
	return !r.OrphanSweepGuardDisabled
}

// ModeOrDestroy returns the effective reconciliation mode.
func (r *ReconciliationConfig) ModeOrDestroy() string {
	if r.Mode == "" {
		return ReconcileModeDestroy
	}
	return r.Mode
}

// readSecretFile reads a secret from path, trimming surrounding whitespace
// (a trailing newline is the normal shape of an operator-written or
// `openssl rand -hex 32 > file` secret) and rejecting an empty file: an empty
// secret file is a misconfiguration, and silently resolving it to "" would
// hand the caller a credential-less daemon that looks configured.
func readSecretFile(label, path string) (string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path is operator-supplied config/env, not untrusted input
	if err != nil {
		return "", fmt.Errorf("%s: read secret file %q: %w", label, path, err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", fmt.Errorf("%s: secret file %q is empty — write the secret into it (mode 0600) or unset the path", label, path)
	}
	return s, nil
}

// resolveSecret returns the effective value of one credential under the
// documented precedence (inline < config-file path < env-file path).
//
// It reads files and no mutable state, so it is safe to call from Load as
// well as from the explicit ResolveSecrets entry point.
//
//   - inline     — value from the config file / BUNKERD_* env var.
//   - configPath — auth.token_file / auth.jwt_secret_file.
//   - envPath    — BUNKER_AUTH_TOKEN_FILE / BUNKER_AUTH_JWT_SECRET_FILE.
//
// A path that is set but unreadable is an error at every level, including the
// env level: falling back to a weaker source after the operator explicitly
// pointed at a file is how a daemon ends up authenticating with a secret the
// operator no longer intends to use.
func resolveSecret(label, inline, configPath, envPath string) (string, error) {
	if p := strings.TrimSpace(envPath); p != "" {
		return readSecretFile(label, p)
	}
	if p := strings.TrimSpace(configPath); p != "" {
		return readSecretFile(label, p)
	}
	return inline, nil
}

// ResolveSecrets resolves auth.token and auth.jwt_secret from their inline
// values, the *_file config paths, and the BUNKER_AUTH_*_FILE env vars, in
// that precedence order. It mutates the receiver so every later consumer
// (CheckAuth, server.New, the apikey manager) sees the resolved values.
//
// It is called automatically by Load, so a caller that goes through Load
// needs no extra step; it is exported (and idempotent) for callers that build
// a Config by hand — notably tests. Resolving twice is a no-op: the second
// call re-reads the same file into the same field.
func (a *AuthConfig) ResolveSecrets() error {
	token, err := resolveSecret("auth.token", a.Token, a.TokenFile, os.Getenv(AuthTokenFileEnv))
	if err != nil {
		return err
	}
	a.Token = token

	secret, err := resolveSecret("auth.jwt_secret", a.JWTSecret, a.JWTSecretFile, os.Getenv(AuthJWTSecretFileEnv))
	if err != nil {
		return err
	}
	a.JWTSecret = secret
	return nil
}

// ResolveSecrets resolves every credential-bearing field of the config.
// Errors are returned before any listener binds (fail-before-listen).
func (c *Config) ResolveSecrets() error {
	return c.Auth.ResolveSecrets()
}

// EmitInlineSecret is the generator-side guard for GAP-181 deliverable 6:
// any code that WRITES a config file, unit, template or export must never
// emit a credential inline. Writers pass the artifact text (or the value
// they are about to embed) here with the credential's name; a non-empty
// return is the refusal to print to the operator, an empty return means the
// value carried no inline-secret risk (empty value, or a path reference).
//
// The rule is value-shaped, not name-shaped: a writer that references
// /etc/bunkerd/secrets/token emits nothing secret and passes; a writer that
// would inline the token string itself is refused with the *_FILE remedy
// named. Existing configs that already carry an inline secret keep loading
// (resolveSecret + CheckAuth stay backward-compatible: warn, never crash).
func EmitInlineSecret(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return fmt.Errorf("%s: refusing to write the credential inline — write a %s=<path> reference instead (file mode 0600, e.g. under the secrets dir); inline storage in generated artifacts is not part of the backup set (GAP-181)", name, name+"_file")
}

// EnsureJWTSecret makes auth.jwt_secret available without ever rotating a
// secret that already exists:
//
//  1. a secret from any configured source (inline / *_FILE / env-file) is
//     used as-is — nothing is written;
//  2. otherwise <secrets-dir>/jwt_secret is loaded if it exists (this is what
//     keeps API keys and issued JWTs valid across restarts, and across ticks
//     that re-run the binary). The secrets dir resolves config-first
//     (REV-BUNKER-SECRET-PATH): BUNKER_SECRETS_DIR, then the configured
//     state tree (agent.base_data_dir / agent.registry.path), and only for a
//     config naming no tree the ambient $HOME default. At an AMBIENT
//     location a pre-existing secret is NOT adopted — that file belongs to
//     some other run/deployment, and adopting it silently flips the daemon
//     identity between runs — the daemon refuses instead;
//  3. only when NO secret exists anywhere is one generated (32 crypto-random
//     bytes, hex), persisted to <secrets-dir>/jwt_secret with mode 0600 (dir
//     0700), read back, and reported in the returned message.
//
// Generation is additionally gated on a credential being present: jwt_secret
// is consumed as an apikey-manager seed only when auth is enabled and a
// static token exists (server.go / service.go), so minting one for an
// auth-disabled or token-less config would persist a secret nothing reads.
// The disabled case returns a "" message and no error — CheckAuth owns the
// refusal.
//
// The returned string is a human-readable notice an operator would want to
// see at boot ("" when nothing happened); each notice names its node and
// reason so a dead record is visible rather than silent.
func (c *Config) EnsureJWTSecret() (string, error) {
	dir := c.SecretsDirOrDefault()
	path := filepath.Join(dir, JWTSecretFileName)

	if c.Auth.JWTSecret != "" {
		// Source 1: a configured secret. Never rotate it — the apikey
		// manager derives every issued agent key from it.
		if _, err := os.Stat(path); err == nil {
			// A persisted secret exists but the config supplies a
			// different one: the persisted file is inert input, and an
			// operator reading it later would be misled about which key is
			// live. Say so rather than silently ignoring the file.
			if persisted, rerr := readSecretFile("auth.jwt_secret", path); rerr == nil && persisted != c.Auth.JWTSecret {
				return fmt.Sprintf("bunkerd: auth.jwt_secret is configured (%s) and %s exists with a DIFFERENT value — using the configured secret; the persisted file is not in use", c.secretSourceLabel(), path), nil
			}
		}
		return "", nil
	}

	if !c.Auth.Enabled || c.Auth.Token == "" {
		// Nothing consumes a jwt secret here (no apikey manager is built
		// without a token), so do not create one.
		return "", nil
	}

	// REV-BUNKER-SECRET-PATH: WHERE the secret lives is decided by the
	// resolution above (env > configured state tree > ambient $HOME), and a
	// pre-existing file is only ever adopted at a location the OPERATOR
	// named (env or the configured tree). At the AMBIENT location a
	// pre-existing file is refused: the old code adopted it silently, so
	// the same config produced different secret locations and a different
	// daemon identity depending on HOME (the reviewer's Run A/Run B), and
	// on a shared host could adopt another deployment's signing key
	// outright. Generating over it would rotate a live signing key out from
	// under issued agent keys, so neither silent branch is allowed —
	// BUNKER_SECRETS_DIR is the explicit opt-in that reclaims a legacy
	// ambient location, and the refusal says so.
	//
	// Order matters: the ambient refusal only fires when the ambient file is
	// READABLE, so the actionable unreadable-file refusal at the resolved
	// location is never masked by it.
	_, _, locKind, _ := c.ResolveSecretsLocation()
	persisted, perr := readSecretFile("auth.jwt_secret", path)
	switch {
	case perr == nil && locKind == SecretsSourceHome:
		return "", fmt.Errorf("%w: refusing to start: %s exists but was resolved from the AMBIENT HOME default (no config/env location was set) — adopting it silently changes the daemon identity between runs, and generating over it would rotate a live signing key. Point BUNKER_SECRETS_DIR at %s to use it explicitly, or set agent.base_data_dir / agent.registry.path so the secret lives inside the configured state tree", errAmbientSecretOutsideStateTree{}, path, dir)
	case perr == nil:
		// Source 2: an already-persisted secret at a location the
		// operator named (env or the configured tree). Signature
		// continuity: existing API keys were derived from this value, so
		// it must be reused verbatim.
		c.Auth.JWTSecret = persisted
		// Record where it came from so CheckAuth does not misreport a
		// file-backed secret as legacy inline storage (and so an operator
		// reading the effective config sees the real location).
		c.Auth.JWTSecretFile = path
		return fmt.Sprintf("bunkerd: loaded auth.jwt_secret from %s%s", path, c.ambientHomeWarn()), nil
	case !errors.Is(perr, os.ErrNotExist):
		// Present but unreadable/empty: do NOT generate a replacement over
		// it — that would rotate a live secret out from under issued keys.
		//
		// DF-BUNKER-88: the classic advice ("fix its permissions") is
		// impossible for the case that actually produces it in the field —
		// a non-root daemon resolving the same defaults as an existing root
		// daemon, meeting a root-owned 0600 jwt_secret under
		// /var/lib/bunkerd. The refusal therefore names the working escape
		// hatches too (the same keys ResolveSecretsLocation advertises):
		// repoint the secrets dir at something this uid owns via
		// SecretsDirEnv or agent.base_data_dir / agent.registry.path. The
		// behavior is unchanged and still fail-closed — message only.
		return "", fmt.Errorf("refusing to start: %s exists but cannot be read (%w) — if this file is yours (or you are root), fix its permissions (mode 0600, owner-readable) or remove it to have a new secret generated; if it belongs to another user (typically the root daemon's state under /var/lib/bunkerd), do not touch it — run this daemon against a secrets location you own instead: set "+SecretsDirEnv+"=<dir> owned by this user, or set agent.base_data_dir (or agent.registry.path) in the config so the secret resolves inside your own state tree", path, perr)
	}

	// Source 3: first boot — generate, persist, load back.
	secret, err := generateJWTSecret()
	if err != nil {
		return "", err
	}
	if err := writeSecretFile(dir, path, secret); err != nil {
		return "", fmt.Errorf("persist generated jwt_secret: %w", err)
	}
	persisted, err = readSecretFile("auth.jwt_secret", path)
	if err != nil {
		return "", fmt.Errorf("reload generated jwt_secret: %w", err)
	}
	if persisted != secret {
		return "", fmt.Errorf("persisted jwt_secret at %s does not match the generated value — refusing to start with an unknown signing key", path)
	}
	c.Auth.JWTSecret = persisted
	c.Auth.JWTSecretFile = path
	return fmt.Sprintf("bunkerd: *** GENERATED a new auth.jwt_secret *** (no secret was configured) and persisted it to %s (mode 0600, dir %s mode 0700) — existing agent API keys remain valid until this file is replaced%s%s", path, dir, c.ambientHomeWarn(), c.outsideTreeNote(dir)), nil
}

// ambientHomeWarn returns the containment warning appended to every startup
// notice whose secrets dir resolved from the AMBIENT HOME default rather than
// the config or the env (REV-BUNKER-SECRET-PATH criterion 3): it names the
// resolved dir and the config/env keys an operator can set to pin the secret
// inside the configured state tree. Empty for env- and config-derived
// locations — those are exactly where the operator asked the secret to live.
func (c *Config) ambientHomeWarn() string {
	if _, _, kind, hints := c.ResolveSecretsLocation(); kind == SecretsSourceHome {
		return fmt.Sprintf(" — WARNING: %s resolved from the AMBIENT HOME default, not the config; set one of [%s] to pin it inside the configured state tree", c.SecretsDirOrDefault(), strings.Join(hints, ", "))
	}
	return ""
}

// outsideTreeNote returns a NOTE appended to the first-boot generation notice
// when the config names a state tree but a pre-existing jwt_secret ALSO sits
// at the legacy ambient location: the daemon did not adopt it (its identity
// comes from the tree now), and saying so keeps the Run A/Run B identity flip
// visible instead of discovered. The foreign file's existence is checked with
// a stat only — its content is never read. Empty unless the resolved dir is
// config-derived and differs from the ambient one.
func (c *Config) outsideTreeNote(dir string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	ambient := filepath.Join(home, DefaultSecretsDir)
	if filepath.Clean(ambient) == filepath.Clean(dir) {
		return ""
	}
	if _, err := os.Stat(filepath.Join(ambient, JWTSecretFileName)); err != nil {
		return ""
	}
	return fmt.Sprintf(" — NOTE: a pre-existing auth.jwt_secret was found at %s, OUTSIDE the configured state tree (%s); it is NOT in use — set BUNKER_SECRETS_DIR=%s explicitly to adopt it", filepath.Join(ambient, JWTSecretFileName), dir, ambient)
}

// secretSourceLabel names where the configured jwt_secret came from, for the
// warning paths. The value itself is never included.
func (c *Config) secretSourceLabel() string {
	switch {
	case strings.TrimSpace(os.Getenv(AuthJWTSecretFileEnv)) != "":
		return AuthJWTSecretFileEnv + " file"
	case strings.TrimSpace(c.Auth.JWTSecretFile) != "":
		return "auth.jwt_secret_file " + c.Auth.JWTSecretFile
	default:
		return "auth.jwt_secret in the config file"
	}
}

// generateJWTSecret returns GeneratedJWTSecretBytes crypto-random bytes, hex
// encoded (no dashes, no base64 padding — it round-trips through a file, an
// env var and a YAML scalar without quoting surprises).
func generateJWTSecret() (string, error) {
	buf := make([]byte, GeneratedJWTSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate jwt_secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// writeSecretFile creates dir (mode 0700) and writes value to dir/name with
// mode 0600, writing to a temporary file in the same directory and renaming
// it into place so a crash mid-write can never leave a truncated secret that
// would later be loaded as a short signing key. The temporary file is created
// 0600 before any secret byte is written, so the value is never briefly
// world-readable.
func writeSecretFile(dir, path, value string) error {
	if err := os.MkdirAll(dir, SecretsDirMode); err != nil {
		return fmt.Errorf("create secrets dir %s: %w", dir, err)
	}
	// MkdirAll does not tighten an existing directory (and a pre-existing
	// 0755 dir would otherwise keep advertising secrets as readable). Bring
	// it to 0700 and fail loudly if that is not possible.
	if err := os.Chmod(dir, SecretsDirMode); err != nil {
		return fmt.Errorf("set secrets dir %s mode %#o: %w", dir, SecretsDirMode, err)
	}

	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, SecretsFileMode)
	if err != nil {
		return fmt.Errorf("create temp secret file %s: %w", tmp, err)
	}
	if _, err := f.WriteString(value + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write temp secret file %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close temp secret file %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s -> %s: %w", tmp, path, err)
	}
	return nil
}

// CheckAuth is the startup authentication gate. It returns a non-empty
// warning when authentication is explicitly disabled, and an error when
// authentication is enabled but no credential (static token or JWT secret)
// is configured — the daemon must refuse to start rather than silently
// run unauthenticated.
//
// It also emits the GAP-129 legacy-storage warning when a credential is
// still inline in the config file: inline works, but a config copy, backup
// or `bunker status` reader carries the credential with it, which is exactly
// what the *_FILE indirection exists to avoid.
//
// Secrets must already be resolved (Load does this automatically); a caller
// that hand-builds a Config should call ResolveSecrets first so the file
// sources are counted here.
func (c *Config) CheckAuth() (string, error) {
	if !c.Auth.Enabled {
		return "bunkerd: *** WARNING: AUTH DISABLED *** — running WITHOUT authentication; any client that can reach this server can spawn/destroy agents. Set auth.enabled: true and auth.token in the config file to enable authentication.", nil
	}
	if c.Auth.Token == "" && c.Auth.JWTSecret == "" {
		return "", fmt.Errorf("auth.enabled is true but neither auth.token nor auth.jwt_secret is set — set one in the config file, or explicitly set auth.enabled: false to run without authentication")
	}
	if inline := c.inlineSecrets(); len(inline) > 0 {
		return fmt.Sprintf("bunkerd: *** WARNING: legacy secret storage *** — %s is set inline in the config file; the config file is copied, backed up and read by tooling, so the credential travels with it. Move it to a file: %s=\"<path>\" (file mode 0600, e.g. under %s) or auth.token_file/auth.jwt_secret_file. Precedence: inline < file path < env-file.",
			strings.Join(inline, ", "), AuthTokenFileEnv, c.SecretsDirOrDefault()), nil
	}
	return "", nil
}

// inlineSecrets names the credential fields that are configured inline
// (neither overridden by a config *_file path nor by an env-file). Only the
// field NAMES are returned — never a value.
//
// Configuration is read as "inline" when the field is non-empty, regardless
// of whether a *_file path also resolved it: ResolveSecrets overwrites the
// inline field with the file's value, so a file-backed config looks
// identical here. The source env/config path is re-checked to tell them
// apart.
func (c *Config) inlineSecrets() []string {
	var out []string
	if c.Auth.Token != "" && strings.TrimSpace(os.Getenv(AuthTokenFileEnv)) == "" && strings.TrimSpace(c.Auth.TokenFile) == "" {
		out = append(out, "auth.token")
	}
	if c.Auth.JWTSecret != "" && strings.TrimSpace(os.Getenv(AuthJWTSecretFileEnv)) == "" && strings.TrimSpace(c.Auth.JWTSecretFile) == "" {
		out = append(out, "auth.jwt_secret")
	}
	return out
}

// CheckTLS is the startup transport gate (GAP-126 / REQ-T1). It mirrors
// CheckAuth: it returns a non-empty warning when the daemon is about to serve
// plaintext on a NON-loopback listener under the explicit tls.insecure_dev
// opt-in, and an error — the daemon must refuse to start — when a non-loopback
// listener would carry plaintext without that opt-in.
//
// The device is the one an evaluation fails on: an admin-capable RPC plane in
// cleartext. Loopback-only binds stay allowed silently (they are not reachable
// off-host), and TLS on makes the gate a no-op.
//
// grpcAddr/restAddr are the effective listen addresses; the daemon passes the
// configured server.grpc_addr / server.rest_addr so the gate checks exactly
// what Run is about to bind. Callers must treat a nil error with a non-empty
// warning as "started, but loudly insecure".
func (c *Config) CheckTLS(grpcAddr, restAddr string) (string, error) {
	if c.TLS.Enabled {
		return "", nil
	}

	// REST is optional: an empty rest_addr (or one aliasing the gRPC address,
	// which Run skips as a duplicate listener) is not a second bind.
	addrs := []string{grpcAddr}
	if restAddr != "" && restAddr != grpcAddr {
		addrs = append(addrs, restAddr)
	}

	nonLoopback := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		if ok, _ := IsLoopbackAddr(addr); !ok {
			nonLoopback = append(nonLoopback, addr)
		}
	}
	if len(nonLoopback) == 0 {
		return "", nil
	}

	if !c.TLS.InsecureDev {
		return "", fmt.Errorf("refusing to bind non-loopback plaintext listener %s: "+
			"set tls.enabled: true to serve TLS, or explicitly set tls.insecure_dev: true "+
			"to run WITHOUT TLS on a reachable address (loudly warned and marked in the audit trail)",
			strings.Join(nonLoopback, ", "))
	}

	return fmt.Sprintf("%s *** INSECURE: serving plaintext on non-loopback listener %s "+
		"(tls.enabled is false and tls.insecure_dev is true). Any client that can reach this "+
		"address controls the RPC plane; every audit record is marked %s. Disable tls.insecure_dev "+
		"and enable TLS for anything reachable beyond this host. ***",
		"bunkerd:", strings.Join(nonLoopback, ", "), InsecurePlaintextMarker), nil
}

// CheckH2C is the startup note for the cleartext prior-knowledge HTTP/2 opt-in
// (BFS-002 §4, BFS-006). It never refuses a start — the opt-in is explicit —
// but it says what the opt-in does and does not buy, because the failure mode
// it guards against is a silent downgrade:
//
//   - net/http implements h2c as PRIOR KNOWLEDGE only. A client that sends the
//     RFC 7540 "Upgrade: h2c" request (what `curl --http2` does over cleartext)
//     is answered over HTTP/1.1 without an error.
//   - The full HTTP/2 path is TLS + ALPN `h2`, where net/http negotiates it
//     with no configuration and no dependency.
//   - h2c therefore belongs on loopback/LAN and on our own client, which can
//     be written to send the connection preface.
//
// It returns "" when the opt-in is off, and a warning naming the effective
// listeners when it is on.
func (c *Config) CheckH2C() string {
	if !c.Server.H2CEnabled {
		return ""
	}
	addrs := c.Server.GRPCAddr
	if c.Server.RESTAddr != "" && c.Server.RESTAddr != c.Server.GRPCAddr {
		addrs += ", " + c.Server.RESTAddr
	}
	return fmt.Sprintf("%s h2c (cleartext prior-knowledge HTTP/2) is ENABLED on %s. "+
		"net/http does not implement the RFC 7540 Upgrade dance: a client that sends "+
		"\"Upgrade: h2c\" (e.g. curl --http2 over cleartext) is answered over HTTP/1.1 with no error. "+
		"Use it on loopback/LAN or from a client written to send the preface; for anything reachable, "+
		"HTTP/2 over TLS via ALPN h2 is the path (tls.enabled: true).",
		"bunkerd:", addrs)
}

// IsLoopbackAddr reports whether a listener address string binds only the
// loopback interface. It is the classification CheckTLS decides on, exported so
// the daemon and its tests share one definition.
//
// Rules, in order:
//   - "" is not a bind at all: reported as NOT loopback (fail closed).
//   - the host part is taken with net.SplitHostPort; when the string does not
//     parse as host:port (e.g. a bare "8080") the whole string is used as the
//     host, so a bare numeric port is treated as an address, not a pass.
//   - an empty or wildcard host (":8080", "0.0.0.0:8080", "[::]:8080") means
//     EVERY interface, so it is NON-loopback by definition.
//   - "localhost" and any host whose IP is in 127.0.0.0/8 or is ::1 are
//     loopback.
//   - anything else (a routable IP, a hostname) is non-loopback: an unknown
//     name is refused rather than trusted.
//
// The returned string is the resolved host when one was determined, for error
// messages.
func IsLoopbackAddr(addr string) (bool, string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return false, ""
	}
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	host = strings.TrimSpace(host)
	// Empty host (":8080") or an explicit wildcard binds every interface.
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		return false, host
	}
	if strings.EqualFold(host, "localhost") {
		return true, host
	}
	// Bracketed literals like "[::1]" only survive the fallback path; strip
	// them before parsing.
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false, host // a name we cannot resolve: non-loopback (fail closed)
	}
	return ip.IsLoopback(), host
}

// InsecurePlaintextActive reports whether this configuration will serve
// plaintext on a NON-loopback listener — i.e. TLS is disabled, the explicit
// tls.insecure_dev opt-in is set, and at least one configured listener binds
// beyond loopback.
//
// It is the single predicate behind the two halves of REQ-T1: the daemon uses
// it to decide whether to mark audit records, and CheckTLS is defined so that a
// true result is exactly the case in which CheckTLS returns a warning and no
// error. A loopback-only insecure_dev config is NOT "insecure plaintext" (the
// listener is not reachable off-host), and neither is a TLS config.
func (c *Config) InsecurePlaintextActive() bool {
	if c.TLS.Enabled || !c.TLS.InsecureDev {
		return false
	}
	warn, err := c.CheckTLS(c.Server.GRPCAddr, c.Server.RESTAddr)
	return err == nil && warn != ""
}

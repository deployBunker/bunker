package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/deployBunker/bunker/internal/agent"
	"github.com/deployBunker/bunker/internal/config"
	"github.com/deployBunker/bunker/internal/imagespec"
	"github.com/deployBunker/bunker/internal/provisioning"
	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// agentIDRe matches the CLI-side agent ID rule: lowercase letters, digits,
// and hyphens, 1-64 characters. The server enforces its own (stricter, 1-63)
// rule as a backstop; the CLI validates first so typos fail fast without a
// round-trip (DOGFOOD-008).
var agentIDRe = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// NewSpawnCommand returns the `bunker spawn` cobra command.
func NewSpawnCommand() *cobra.Command {
	var (
		serverName    string
		agentID       string
		cpuQuota      float64
		memoryMax     uint64
		diskMax       uint64
		ttl           string
		persist       bool
		networkMode   string // cloudflare, tailscale, direct
		trycloudflare bool
		domain        string
		sshHost       string
		imageSpecFile string
		preset        string
		mountDriver   string
		// networkIsolationMode is the requested network-isolation mode
		// (NET-BUNKER-010): "shared" or "systemd". Empty defers to the
		// daemon's resolution chain.
		networkIsolationMode string
		// egressMode is the requested egress policy mode (GAP-134):
		// "open", "allowlist", or "none". Empty defers to the daemon's
		// resolution chain (config global, then the safe default open).
		egressMode string
		// toolchains requests SURF-009 build-toolchain provisioning right
		// after the agent is created (see the delivery block below). It
		// carries a CLASS name (minimal|go|full); empty means the spawn did
		// not ask for provisioning at all (SpawnClass = minimal, i.e. the
		// stock image as-is).
		toolchains string
		// toolsAtSpawn requests TOOLS-003's delivered tool set (toolsd, rg,
		// gopls) on the fresh agent: the registry half via the image-spec
		// carrier attached to the request, the vendored copy + runtime-stage
		// belt after creation. A failed delivery fails the spawn LOUDLY —
		// the agent is named as existing-but-not-provisioned, never silently
		// half-provisioned.
		toolsAtSpawn bool
	)

	cmd := &cobra.Command{
		Use:   "spawn [agent-id]",
		Short: "Create a new agent",
		Long: `Create a new agent on the active bunkerd server and return
a connection bundle with SSH keys, Docker host, and networking details.

The optional positional [agent-id] is an alias for --agent-id; it must
match [a-z0-9-]{1,64} (lowercase letters, digits, hyphens only).

The bundle's Expires timestamp is printed in the daemon host's local
timezone (with offset, e.g. -05:00), while TTL durations (--ttl) are
computed in UTC — a correct 6h TTL shows as a local-time timestamp
exactly 6h ahead of the daemon host's current local time, not a UTC
clock reading.

Seeding a project into the agent follows the same provenance rules: the seed
bundles from the CONTROL checkout (the machine running this CLI), never from a
stale remote mirror. The seed step runs a deliberate git fetch with prune on
the control side BEFORE bundling, validates the seed source against origin/main,
reports local-only commits instead of propagating them silently, and prints the
bundle's recorded base sha (git rev-parse HEAD at bundle time) — quote that
base sha to prove which tree the agent received. The agent's tree mirrors the
CONTROL checkout, not origin; see docs/integration.md, "Seeding an agent from
the local checkout".

**Status: these seed-freshness steps are a MANUAL OPERATOR PROCEDURE (SURF-023 arm (b)).** Bunker does
NOT automate the fetch/prune or origin/main validation — run them verbatim before seeding:
  git fetch --prune origin
  git rev-list --left-right --count origin/main...HEAD   # must be 0\\t0
  git rev-parse HEAD                                      # quoted base sha

--ttl is validated locally, before the RPC: an invalid value (e.g. 6x)
fails fast with the accepted format and no "Creating agent..." progress
line. Accepted format is <digits><unit>, unit h, m, or d: 6h, 90m, 7d.

Reattach after the driving client restarts (kept project box): an agent
is a box on the daemon host, not a child of the client that spawned it.
When the driving session ends — a restarted Hermes, a closed shell, a
new machine with the same bunker config — the box keeps running under
the SAME agent id until its TTL expires, so reattach instead of
spawning a fresh anonymous agent:

  bunker list --status all     find the box (the agent id is stable)
  bunker info <agent-id>       check the current expiry before it lapses
  bunker ssh <agent-id>        interactive reattach (bunker exec or
                               bunker mount <agent-id> work the same way)

Keep a long-lived box alive with an explicit --ttl at spawn (an omitted
--ttl gets the daemon default, 6h unless the daemon config sets
agent.default_ttl) and renew it before the expiry: "bunker heartbeat
<agent-id>" extends the expiry and never shortens it. The kept-box
lifecycle contract — renewal cadence, what a missed renewal destroys,
what survives — is docs/renewal.md.

--disk is a PER-FILE size cap, not a total-disk quota: it is applied on
the host as systemd LimitFSIZE (RLIMIT_FSIZE), which bounds the size of
any single file the agent writes. Nothing caps the agent's total disk
usage (per-user filesystem quotas are a separate, unimplemented item,
GAP-161), and a finite value makes .NET apps that ftruncate a large
sparse file at first boot crash-loop — see internal/agent/SKILL.md.

Default tool inventory (DOGFOOD-017). A plain spawn builds no image: the
agent gets the host's agent userland as-is. Measured inside a plain-spawned
agent on bunker-las-03 (2026-11-12): git, node, npm, python3, pip3, docker
present — rg, toolsd, go, make, gcc and jq ABSENT. That inventory is a
property of the host, not a promise of spawn; nothing is installed for you.

What the flags add on top of that:
  --tools-at-spawn    the delivered set (toolsd, rg, gopls): rg/gopls ride
                      an image-spec carrier that keeps the stock userland
                      layer and adds them, toolsd is copied from a local
                      artifact or pulled by its registry stage, and the
                      result is verified by re-probing the agent. A failed
                      delivery FAILS the spawn (the agent exists but is
                      reported as not provisioned).
  --toolchains[=CLS]  a build-toolchain class after creation: minimal
                      (python3), go (+ go, make), full (+ gcc, node, cargo).
  --image-spec FILE   package adds inside a built image (apt/go/npm/pip/...);
                      the image keeps git, docker.io, python3, make, jq,
                      ca-certificates and golang-go as its stock layer.
Ask an existing agent what it really has with  bunker agent-tools <id>
(add --install to repair), and read the count the daemon recorded at spawn
with  bunker info <id>  (Spawn Tools), which needs no exec.

--tools-at-spawn costs MINUTES, not seconds: it builds rg (apt) and gopls
(go install, compiled from an empty module cache) INTO the agent image, and
on a cold host that build alone exceeds five minutes — measured on
bunker-las-03 (2026-11-15), a --tools-at-spawn spawn was still inside the
image-build stage when the daemon's 300s request timeout killed it (the
pre-build stages, rootless docker install included, had finished in 48s).
A spawn therefore has its own budget: 19m by default (4m base stages, 5m
rootless docker install, 10m tools image build), reported by the daemon and
overridable with server.spawn_request_timeout; this command waits that
budget plus a 2m client margin. While it waits it prints a heartbeat naming
the stage the daemon reports, and a failure names the stage, the elapsed
wall time and the budget it hit — a slow spawn is never silent.

Examples:
  bunker spawn
  bunker spawn demo-agent --ttl 1h
  bunker spawn --cpu 2.0 --memory 4294967296
  bunker spawn --network cloudflare --trycloudflare
  bunker spawn --server staging --ttl 24h
  bunker spawn --image-spec spec.json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// 0. Bind + validate the agent ID locally, BEFORE any config
			// load or network I/O: the positional [agent-id] is an alias
			// for --agent-id (DOGFOOD-008). Validation must fire even when
			// no server is configured or reachable.
			if len(args) > 0 {
				if agentID != "" {
					return fmt.Errorf("agent id given both as positional argument %q and --agent-id %q; use one or the other", args[0], agentID)
				}
				agentID = args[0]
			}
			if agentID != "" && !agentIDRe.MatchString(agentID) {
				return fmt.Errorf("invalid agent id %q: must match ^[a-z0-9-]{1,64}$ (lowercase letters, digits, hyphens only, 1-64 characters)", agentID)
			}

			// 0.5 Load + validate the image spec LOCALLY so bad specs fail
			// fast without a round-trip (GAP-064). The file is JSON:
			// {"base": "...", "packages": [{"manager": "apt|go|npm", "packages": [...]}]}.
			var imageSpecPB *v1.ImageSpec
			if imageSpecFile != "" {
				raw, err := os.ReadFile(imageSpecFile)
				if err != nil {
					return fmt.Errorf("read image spec: %w", err)
				}
				spec, err := imagespec.Parse(raw)
				if err != nil {
					return fmt.Errorf("invalid image spec %s: %w", imageSpecFile, err)
				}
				imageSpecPB = spec.ToProto()
			}

			// 0.6 Validate --ttl LOCALLY, before the progress line and
			// before the RPC, reusing the daemon's OWN parser
			// (agent.ParseAgentTTL) so the accepted set can never drift
			// from what bunkerd accepts (DF-BUNKER-17). Empty keeps
			// today's behavior byte-for-byte: the daemon applies its
			// default TTL. Without this, a typo cost a "Creating agent..."
			// progress line and a round trip inside the 300s RPC.
			if ttl != "" {
				if _, err := agent.ParseAgentTTL(ttl); err != nil {
					return fmt.Errorf("invalid --ttl %q: %w (accepted format: <digits><unit> where unit is h, m, or d — e.g. 6h, 90m, 7d)", ttl, err)
				}
			}

			// 0.65 SURF-020 (SURF-010 AC3): --persist and --ttl are mutually
			// exclusive — a persist-marked agent never expires, so a supplied
			// TTL would be silently ignored. Fail fast locally, before the
			// progress line and the RPC (same law as the local --ttl
			// validation above); the daemon re-refuses the combination
			// server-side regardless.
			if persist && ttl != "" {
				return fmt.Errorf("--persist and --ttl conflict: a persist-marked agent never expires, so ttl %q would be silently ignored — drop one of the two", ttl)
			}

			// 0.7 Validate --preset LOCALLY, before the progress line and
			// the RPC (GAP-116): an unknown preset name fails fast with the
			// accepted vocabulary, exactly like --ttl fails fast with the
			// duration format. Empty defers to BUNKERD_SAFETY_PRESET, then
			// the daemon's config global, then the built-in default — the
			// daemon re-validates the resolved value regardless.
			if preset != "" && !config.ValidSafetyPreset(preset) {
				return fmt.Errorf("invalid --preset %q (valid: %v)", preset, config.ValidSafetyPresets())
			}

			// 0.75 Validate --network-mode LOCALLY, before the progress line
			// and the RPC (NET-BUNKER-010 §5.2 refuse-loudly): an unknown
			// mode name fails fast with the accepted vocabulary, exactly like
			// --preset. Empty defers to BUNKERD_NETWORK_MODE, then the
			// daemon's agent.network_mode config, then the declared default
			// ("shared") — the daemon re-validates the resolved value
			// regardless and never silently falls back.
			if networkIsolationMode != "" && !config.ValidNetworkMode(networkIsolationMode) {
				return fmt.Errorf("invalid --network-mode %q (valid: %v)", networkIsolationMode, config.ValidNetworkModes())
			}

			// Validate ingress flags locally before configuration loading or RPC.
			if networkMode != "" && networkMode != "cloudflare" && networkMode != "tailscale" && networkMode != "direct" {
				return fmt.Errorf("unsupported network %q (valid: cloudflare, tailscale, direct)", networkMode)
			}
			if domain != "" && networkMode != "cloudflare" {
				return fmt.Errorf("--domain requires --network cloudflare; got --network %q", networkMode)
			}
			if networkMode == "cloudflare" && !trycloudflare && domain == "" {
				return fmt.Errorf("cloudflare tunnel needs --trycloudflare or --domain")
			}
			if networkMode == "tailscale" && !trycloudflare {
				return fmt.Errorf("tailscale mode needs --trycloudflare")
			}

			// 0.8 Validate --egress-mode LOCALLY, before the RPC (GAP-134,
			// same fail-fast shape as --network-mode): an unknown mode name
			// fails fast with the accepted vocabulary. Empty defers to the
			// daemon's agent.egress.mode config, then the declared safe
			// default "open" — the daemon re-validates the resolved value
			// regardless and never silently falls back.
			if egressMode != "" && !config.ValidEgressMode(egressMode) {
				return fmt.Errorf("invalid --egress-mode %q (valid: %v)", egressMode, config.ValidEgressModes())
			}

			// SURF-009: resolve the requested toolchain CLASS locally,
			// before any RPC — a bogus class must fail the command, not
			// create an agent nothing can build on. Empty means the spawn
			// did not ask for provisioning (the minimal class the stock
			// image already is), and no probe/delivery runs at all.
			var toolchainClass provisioning.Class
			if toolchains != "" {
				c, cerr := provisioning.LookupClass(toolchains)
				if cerr != nil {
					return cerr
				}
				toolchainClass = c
			}

			// TOOLS-003 piece (a): --tools-at-spawn makes the delivered tool
			// set a property of THIS agent. The registry half rides the
			// image-spec carrier — the canonical AgentToolSpec is merged into
			// the request's spec (or attached when the operator gave none), so
			// the image itself carries rg+gopls; the toolsd copy and the
			// runtime-stage belt run after the spawn. Refuse the flag before
			// the RPC when the operator supplied their own spec whose
			// packages are NOT exactly the delivered set: an unknown merge
			// would let two package lists fight over the same image.
			if toolsAtSpawn {
				if imageSpecPB == nil {
					imageSpecPB = imagespec.AgentToolSpecPB()
				} else if got := imageSpecPB.GetPackages(); len(got) > 0 {
					want := imagespec.AgentToolSpecPB().GetPackages()
					if len(got) != len(want) {
						return fmt.Errorf("--tools-at-spawn with --image-spec: the spec's packages must be exactly the delivered set " +
							"(rg via apt ripgrep, gopls via go golang.org/x/tools/gopls@latest); pass the spec WITHOUT --tools-at-spawn, " +
							"or run 'bunker agent-tools <agent> --install' after a custom-spec spawn")
					}
					for i := range want {
						if got[i].GetManager() != want[i].GetManager() {
							return fmt.Errorf("--tools-at-spawn with --image-spec: package directive %d manager %q, want %q",
								i, got[i].GetManager(), want[i].GetManager())
						}
						if strings.Join(got[i].GetPackages(), ",") != strings.Join(want[i].GetPackages(), ",") {
							return fmt.Errorf("--tools-at-spawn with --image-spec: package directive %d names %v, want %v",
								i, got[i].GetPackages(), want[i].GetPackages())
						}
					}
				}
			}

			// 1. Load CLI config
			cfg, err := LoadCLIConfig()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			// 2. Determine server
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

			// 3. Build request
			//
			// 3.1 Spawn budget (DOGFOOD-015). The daemon kills a spawn at ITS
			// budget (server.spawn_request_timeout; derived from the cold-host
			// work when unset) and reports that figure in ServerInfo. The client
			// deadline is derived from the SAME figure plus a margin, because a
			// client that expires first turns a slow-but-healthy spawn into a
			// cancelled request the daemon keeps working past (QA-BUNKER-58
			// measured 20-42s of work after a 300s client deadline). The
			// pre-DOGFOOD-015 300s hardcode was half of this defect; the other
			// half was this client's own 300s http.Client timeout, which fired
			// while the derived ctx still had 18m to run — measured live at
			// 5m13s with "Client.Timeout exceeded while awaiting headers". So
			// the TRANSPORT timeout is derived too, not just the context.
			budgetEntry := entry
			budgetEntry.Token = resolveToken(entry)
			spawnBudget, budgetReported := daemonSpawnBudget(budgetEntry)
			clientDeadline := config.SpawnClientTimeout(spawnBudget)
			client, cerr := newBunkerdClientChecked(entry, clientDeadline)
			if cerr != nil {
				return fmt.Errorf("connect to server %q for a spawn: %w (the spawn was never sent)", serverName, cerr)
			}
			ctx, cancel := context.WithTimeout(context.Background(), clientDeadline)
			defer cancel()

			// 2.5 Egress capability probe (DF-BUNKER-82): an enforced
			// --egress-mode may only be sent to a daemon that REPORTS an
			// egress surface. A pre-egress daemon (pre-fd974b51 builds)
			// accepts the flag, exits 0, and silently drops the field — the
			// agent runs fully unfiltered while the caller believes it is
			// firewalled. ServerInfo now carries egress_modes_supported;
			// empty means the daemon predates the capability (absence is
			// never an affirmative statement — the proto field's contract),
			// so an enforced mode is refused client-side instead of being
			// silently ignored. The probe carries the spawn's own
			// credentials so an auth-enforced daemon answers it the same
			// way it would answer the spawn.
			probeEntry := entry
			probeEntry.Token = resolveToken(entry)
			if err := ensureDaemonSupportsEgressMode(egressMode, probeEntry); err != nil {
				return err
			}

			req := connect.NewRequest(&v1.SpawnAgentRequest{
				AgentId: agentID,
				Ttl:     ttl,
				// SURF-020: the persist marking — the daemon skips this
				// agent in the TTL reaper and reports it on `bunker list`.
				Persist:      persist,
				ImageSpec:    imageSpecPB,
				SafetyPreset: preset,
				// NET-BUNKER-010: the requested network-isolation mode.
				// Empty = the daemon's resolution chain (flag env > config >
				// the declared default "shared"); an unknown name is refused
				// by the server (CodeInvalidArgument) — never a silent
				// fallback to shared (spec §5.2).
				NetworkMode: networkIsolationMode,
				// GAP-134: the requested egress policy mode. Empty = the
				// daemon's resolution chain (config global, then the safe
				// default "open"); an unknown name is refused by the
				// server (CodeInvalidArgument) — never a silent fallback
				// to open.
				EgressMode: egressMode,
				// MOUNT-006: the requested mount driver. Empty = the
				// server's sshfs default; an unknown name is refused by
				// the server (CodeInvalidArgument) — never a silent
				// fallback to sshfs.
				MountDriver: mountDriver,
			})

			// Limits
			if cpuQuota > 0 || memoryMax > 0 || diskMax > 0 {
				req.Msg.Limits = &v1.ResourceLimits{
					CpuQuota:       cpuQuota,
					MemoryMaxBytes: memoryMax,
					DiskMaxBytes:   diskMax,
				}
			}

			// Network
			if networkMode != "" || trycloudflare || domain != "" {
				req.Msg.Network = &v1.NetworkConfig{}
				switch networkMode {
				case "cloudflare":
					req.Msg.Network.Mode = v1.NetworkConfig_MODE_CLOUDFLARE_TUNNEL
				case "tailscale":
					req.Msg.Network.Mode = v1.NetworkConfig_MODE_TAILSCALE
				case "direct":
					req.Msg.Network.Mode = v1.NetworkConfig_MODE_DIRECT
				default:
					return fmt.Errorf("unsupported network %q (valid: cloudflare, tailscale, direct)", networkMode)
				}
				req.Msg.Network.Trycloudflare = trycloudflare
				req.Msg.Network.Domain = domain
			}

			// Auth token
			token := resolveToken(entry)
			if token != "" {
				req.Header().Set("Authorization", "Bearer "+token)
			}

			// 4. Call RPC
			// Agent creation can take ~20s server-side (useradd, dockerd start,
			// key write); print a progress line immediately so the user doesn't
			// see a silent wait and Ctrl-C into a half-created agent.
			//
			// DOGFOOD-015: "20s" is the OPTIMISTIC case. With --tools-at-spawn
			// the image build compiles gopls from an empty module cache and a
			// cold host took longer than the daemon's old flat 300s bound
			// (measured: killed at 300.8s on bunker-las-03, 2026-11-15). So the
			// spawn also gets a heartbeat that names the stage the daemon is in,
			// and a failure that names the stage and the budget it hit.
			fmt.Println("Creating agent...")
			if budgetReported {
				fmt.Printf("  spawn budget: %s on the daemon, %s client deadline (server.spawn_request_timeout)\n",
					shortDuration(spawnBudget), shortDuration(clientDeadline))
			}
			spawnStarted := time.Now()
			run := &spawnRun{agentID: agentID, started: spawnStarted, budget: spawnBudget}
			run.watch = startSpawnProgressWatch(client, agentID, spawnStarted, func(line string) { fmt.Println(line) }, token)
			resp, err := client.SpawnAgent(ctx, req)
			run.watch.Stop()
			if err != nil {
				// QA-BUNKER-58: an ambiguous failure (deadline/unavailable/
				// transport-class) may still end in a healthy agent — the
				// daemon's spawn stages do NOT abort when the request ctx dies,
				// and measured lag was 20-42s past the client failure. Refusal-
				// class errors (invalid argument, unauthenticated, not found,
				// failed precondition, permission denied) and any server-side
				// rollback verdict fail exactly as before, without probing.
				// classifySpawnRPCError / reconcileLostSpawn own the vocabulary.
				//
				// DOGFOOD-015: whichever way this ends, the message names the
				// stage (or says the daemon reported none), the elapsed wall time
				// and the budget in force — a bare "context deadline exceeded"
				// is no longer a possible outcome.
				if classifySpawnRPCError(err) == spawnErrAmbiguous {
					rresp, rerr := reconcileLostSpawn(ctx, client, agentID, spawnStarted, err)
					if rerr != nil {
						return errors.New(run.failureReport(rerr))
					}
					resp = rresp
				} else {
					return errors.New(run.failureReport(err))
				}
			}
			if run.watch.Beats() > 0 {
				fmt.Printf("  created in %s\n", shortDuration(time.Since(spawnStarted)))
			}

			// 5. Print connection bundle
			r := resp.Msg

			// GAP-128: the spawn response carries NO private key by default
			// (key material must be explicitly requested on the wire). The CLI
			// fetches it through the master-credential-gated GetAgentKey RPC
			// instead, so operators keep a working local key copy without the
			// spawn body ever carrying the secret. Failure is non-fatal: the
			// agent exists and is usable, so we warn and continue. The
			// fetch+save is shared with renew's re-spawn leg (DF-BUNKER-65);
			// this leg only owns the printing.
			// GetAgentKey is master-credential-gated, so use the operator
			// token that created the agent, not the agent-scoped ApiKey returned
			// by SpawnAgent.
			keyPath := ""
			savedKeyPath := ""
			if r.SshPrivateKey == "" {
				if p, ferr := fetchAndSaveAgentKey(ctx, client, r.AgentId, token); ferr != nil {
					fmt.Printf("  (warn: could not fetch SSH key: %v)\n", ferr)
				} else if p != "" {
					r.SshPrivateKey = "fetched" // non-empty: the bundle prints the key line
					savedKeyPath = p
				}
			}

			// Resolve the SSH host shown in the bundle: the client reached
			// bunkerd via the server URL, so its hostname is the address a
			// remote client can actually reach; fall back to the hostname the
			// server embedded in the commands, with --ssh-host as an override.
			serverHost := sshHostFromMount(r.SshfsMount)
			if serverHost == "" {
				if _, h, ok := sshUserHostFromTunnel(r.DockerHostTunnel); ok {
					serverHost = h
				}
			}
			resolvedHost := resolveSSHHost(entry, serverHost, sshHost)

			// Client-local key path. Normal case: the one saved by the
			// GetAgentKey fetch above. Degraded case (INT-SPAWN-005): the
			// fetch failed, but the key path is still DETERMINISTIC —
			// fetchAndSaveAgentKey's success path writes keys/ next to the
			// config file, so ~/.bunker/keys/<agent-id> is where a key WOULD
			// live. Print that path instead of leaving -i empty: the QA
			// harness (bunker-qa.sh spawn_agent) extracts the agent id from
			// the printed keys/<id> line, so an empty keyPath once turned a
			// healthy spawn into "no usable id → retry/destroy"; a
			// rewritten tunnel line with a dangling "-i" plus a server-side
			// path was DF-BUNKER-47's original complaint. Matches info.go,
			// which already uses the defaultSSHKeyPath fallback unconditionally.
			//
			// DF-BUNKER-47: always resolve the default key path when keyPath
			// is still empty, regardless of whether the fetch succeeded or
			// the inline key arrived. The tunnel command and sshfs mount
			// rewriters need a non-empty clientKey to replace the server-side
			// path; an empty keyPath produces "-i " (empty) in the tunnel
			// command, which is the original DF-BUNKER-47 complaint.
			if keyPath == "" && r.AgentId != "" {
				if p, err := defaultSSHKeyPath(r.AgentId); err == nil {
					keyPath = p
				}
			}

			fmt.Println("Agent created:", r.AgentId)
			fmt.Println()
			fmt.Println("══════════ Connection Bundle ══════════")
			fmt.Println()
			if r.DockerHostSsh != "" {
				fmt.Printf("  Docker SSH:   %s\n", rewriteDockerHostSsh(r.DockerHostSsh, serverHost, resolvedHost))
			}
			if r.SshPrivateKey != "" {
				fmt.Println("  SSH Key:      (saved to ~/.bunker/keys/)")
				// The key was saved by fetchAndSaveAgentKey (GetAgentKey path)
				// or arrived inline in the spawn response; save the inline case.
				if savedKeyPath == "" {
					keyDir, _ := configFilePath()
					keyDir = filepath.Join(filepath.Dir(keyDir), "keys")
					_ = os.MkdirAll(keyDir, 0700)
					keyPath = filepath.Join(keyDir, r.AgentId)
					_ = os.WriteFile(keyPath, []byte(r.SshPrivateKey), 0600)
				} else {
					keyPath = savedKeyPath
				}
				fmt.Printf("                %s\n", keyPath)
			} else if keyPath != "" {
				// Degraded path (INT-SPAWN-005): the key fetch failed, so no
				// key file was written — but the bundle must still carry the
				// keys/<agent-id> line. Consumers (bunker-qa.sh spawn_agent)
				// extract the agent id from exactly this line; without it a
				// healthy spawn reads as "no usable id" and gets destroyed
				// and retried. The line states the expected location, and
				// `bunker renew`/fetchAndSaveAgentKey can materialize the key
				// there later.
				fmt.Println("  SSH Key:      (not fetched — expected at ~/.bunker/keys/)")
				fmt.Printf("                %s\n", keyPath)
			}
			if r.PublicUrl != "" {
				fmt.Printf("  Public URL:   %s\n", r.PublicUrl)
			}
			if r.TailnetIp != "" {
				fmt.Printf("  Tailnet IP:   %s\n", r.TailnetIp)
			}
			if r.PortRangeStart > 0 {
				fmt.Printf("  Port Range:   %d-%d\n", r.PortRangeStart, r.PortRangeEnd)
			}
			if r.ExpiresAt != "" {
				fmt.Printf("  Expires:      %s\n", r.ExpiresAt)
			}
			if r.ApiKey != "" {
				fmt.Printf("  API Key:      %s\n", r.ApiKey)
			}
			if r.Image != "" {
				fmt.Printf("  Image:        %s\n", r.Image)
			}
			if r.SshfsMount != "" {
				fmt.Printf("  SSHFS Mount:  %s\n", rewriteSSHFSMount(r.SshfsMount, serverHost, resolvedHost, keyPath))
			}
			if r.DockerHostTunnel != "" {
				fmt.Printf("  Docker Tunnel: %s\n", rewriteTunnelCommand(r.DockerHostTunnel, serverHost, resolvedHost, keyPath))
			}
			fmt.Println()
			fmt.Println("═ Use `bunker exec` to run commands in this agent ═")

			// SURF-009: --toolchains=CLASS delivers that class's declared
			// toolchains onto the fresh agent right after spawn —
			// client-side, over the same audited exec RPC, so the critical
			// server spawn path is untouched and agents spawned without the
			// flag behave byte-identically. The delivery verdict is a
			// re-probe (deliverToolchains); a failure is a WARNING, not a
			// spawn failure: the agent is up and the delivery is resumable
			// in place.
			if toolchains != "" {
				fmt.Printf("Provisioning build toolchains for class %q (%s)...\n",
					toolchainClass.Name, strings.Join(toolchainClass.Required, ", "))
				dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Minute)
				defer dcancel()
				dentry := entry
				dentry.Token = token
				if err := deliverToolchains(cmd.ErrOrStderr(), dctx, client, dentry, r.AgentId, toolchainClass); err != nil {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "bunker: WARNING toolchain delivery did not complete: %v\n", err)
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "bunker: the agent is UP — finish in place with: bunker toolchain-check %s --deliver --class %s\n", r.AgentId, toolchainClass.Name)
				}
			}

			// TOOLS-003 piece (a): the delivered tool set as a property of
			// the agent. Unlike the toolchain provisioning above, a FAILED
			// delivery here FAILS THE SPAWN: the row's rule is that a
			// delivery step that fails at spawn must not produce an agent
			// that merely looks provisioned, so the verdict is loud (the
			// agent exists but is NOT provisioned; the in-place repair is
			// named) and the exit is non-zero.
			if toolsAtSpawn {
				dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Minute)
				defer dcancel()
				dentry := entry
				dentry.Token = token
				if err := applySpawnToolsDelivery(cmd, dctx, client, dentry, r.AgentId); err != nil {
					return err
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&serverName, "server", "", "Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default)")
	cmd.Flags().StringVar(&agentID, "agent-id", "", "Agent ID (auto-generated if empty; positional [agent-id] is an alias)")
	cmd.Flags().Float64Var(&cpuQuota, "cpu", 0, "CPU quota in cores (e.g. 2.0)")
	cmd.Flags().Uint64Var(&memoryMax, "memory", 0, "Memory limit in bytes")
	cmd.Flags().Uint64Var(&diskMax, "disk", 0, "Per-file size cap in bytes (LimitFSIZE/RLIMIT_FSIZE — not a total-disk quota; 0 = no cap)")
	cmd.Flags().StringVar(&ttl, "ttl", "", "Time-to-live (6h, 24h, 7d)")
	cmd.Flags().BoolVar(&persist, "persist", false, "Spawn a PERSISTENT dev box (SURF-010 AC3): the TTL reaper never expires or destroys this agent — it survives daemon restarts and runs until you destroy it explicitly. Mutually exclusive with --ttl (refused)")
	cmd.Flags().StringVar(&networkMode, "network", "", "Network mode: cloudflare, tailscale, direct")
	cmd.Flags().BoolVar(&trycloudflare, "trycloudflare", false, "Use anonymous TryCloudflare tunnel")
	cmd.Flags().StringVar(&domain, "domain", "", "Custom domain for Cloudflare tunnel")
	cmd.Flags().StringVar(&sshHost, "ssh-host", "", "SSH host shown in the bundle (default: hostname from server config URL)")
	cmd.Flags().StringVar(&imageSpecFile, "image-spec", "", "JSON file with an image customization spec (base + apt/go/npm package adds)")
	// TOOLS-003 piece (a): the delivered tool set as a property of the agent.
	cmd.Flags().BoolVar(&toolsAtSpawn, "tools-at-spawn", false,
		"Deliver the verb tools (toolsd, rg, gopls) onto the agent as part of spawn: the registry tools ride the image-spec carrier (the canonical delivered set is attached to the request when no --image-spec is given; a custom spec must BE the delivered set), toolsd is copied from a local static artifact when one exists, and every still-missing tool is pulled through its registry stage. The result is verified by re-probing the agent; a failed delivery FAILS the spawn loudly — the agent is reported as existing but NOT provisioned. Repair in place with 'bunker agent-tools <agent-id> --install'")
	cmd.Flags().StringVar(&preset, "preset", "", "Safety preset for this agent: open, standard, hardened (default: BUNKERD_SAFETY_PRESET, then the server's config, then the built-in default standard (GAP-117))")
	cmd.Flags().StringVar(&mountDriver, "mount-driver", "", "Mount driver for this agent (default: sshfs; an unknown name is refused by the server)")
	cmd.Flags().StringVar(&networkIsolationMode, "network-mode", "", "Network isolation mode for this agent: shared, systemd, procvis (default: BUNKERD_NETWORK_MODE, then the server's config, then shared). systemd = private network namespace (loopback only; NO outbound — image pulls fail in this mode). procvis = private /proc in the unit's mount namespace (hidepid=2 semantics; unit processes see only their own user's processes; does NOT cover SSH/exec sessions)")
	cmd.Flags().StringVar(&egressMode, "egress-mode", "", "Egress policy for this agent (GAP-134): open (unrestricted outbound; the default), allowlist (default-deny chain; only loopback, established connections and the server's agent.egress.allowlist destinations are accepted), none (deny-all except the control channel). Default: the server's agent.egress.mode config, then open. A failed rule installation fails the spawn — the agent is never left unenforced")
	cmd.Flags().StringVar(&toolchains, "toolchains", "",
		"Provision a build-toolchain CLASS onto the agent right after creation (SURF-009). Classes: minimal (python3 only — what an agent without the flag is), go (go + make), full (go + gcc + make + node + cargo). Bare --toolchains means full. Downloads are checksum-pinned into the agent's HOME (no root); a failed delivery is a warning, not a spawn failure. Check anytime with 'bunker toolchain-check <agent-id> --class <class>'")
	// Bare `--toolchains` = the full declared set; `--toolchains=go` selects
	// the class. An empty value (flag absent) means no provisioning at all.
	if tf := cmd.Flags().Lookup("toolchains"); tf != nil {
		tf.NoOptDefVal = provisioning.ClassFull
	}

	return cmd
}

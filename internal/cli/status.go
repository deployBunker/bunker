package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
	bunkerv1connect "github.com/deployBunker/bunker/proto/bunker/v1/bunkerv1connect"

	"github.com/deployBunker/bunker/internal/fleet"
)

// loadFleetInventory reads the committed fleet inventory the `--all` overview
// reconciles against (GAP-083). It is a package-level seam — the same
// convention as statusDialer and the other injected dependencies in this
// package — so the overview's per-registry rendering can be tested without the
// fleet's live hosts, and the coverage tests can supply their own declaration.
var loadFleetInventory = func() (*fleet.Inventory, error) { return fleet.Load() }

// NewStatusCommand returns the `bunker status` cobra command.
// Without flags it shows the active server. With --all it iterates
// every registered server and prints an aggregated health overview.
func NewStatusCommand() *cobra.Command {
	var (
		serverName string
		allServers bool
	)

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show status of bunkerd servers",
		Long: `Display status and resource metrics for bunkerd servers.

Without flags, shows the active server. Use --all to query every registered
server and produce an aggregated cross-host overview.

--all also reconciles the committed fleet inventory (the declared fleet hosts,
their ports and the daemon version floor) against your client registry, so a
declared host that is missing from the registry, unreachable, answering on an
undeclared port, or below the version floor is reported as a loud FAILED line
and the command exits non-zero. Servers you registered that the inventory does
not declare are still reported, unchanged. See docs/ops/fleet-inventory.md.

Examples:
  bunker status
  bunker status --server staging
  bunker status --all
  bunker status --all-servers`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := LoadCLIConfig()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			// --all-servers is an alias for --all.
			if cmd.Flags().Changed("all-servers") {
				allServers = true
			}

			if allServers {
				return printAllServerStatus(cfg)
			}

			// Single-server mode.
			if serverName == "" {
				// Read-only convenience default, but the resolved target is
				// always printed (GAP-093) so a read is never mistaken for a
				// read of a different server.
				serverName = ReadOnlyTarget(serverName, cfg.ActiveServer)
				if serverName != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "bunker: reading server %q\n", serverName)
				}
			}

			// No servers configured at all — fail loudly (non-zero exit) so
			// scripts/CI don't treat failure as success (GAP-037). Matches
			// list/spawn/info, which already exit 1 in the same state.
			if len(cfg.Servers) == 0 {
				return fmt.Errorf("no servers configured; run 'bunker connect' first")
			}

			if serverName == "" {
				return fmt.Errorf("no active server; run 'bunker connect' first")
			}

			entry, ok := cfg.Servers[serverName]
			if !ok {
				return fmt.Errorf("server %q not found in config", serverName)
			}
			// GAP-181: fail closed on a missing per-host token BEFORE the
			// dial — the refusal names the exact config path searched.
			if err := RequireTokenFor(entry, serverName); err != nil {
				return err
			}

			result := queryServer(entry)
			fmt.Print(formatServerStatus(result))
			// DF-BUNKER-64: the OFFLINE rendering above is still printed —
			// the human-readable section is unchanged — but a trust refusal
			// must also FAIL the command. Before this, `bunker status`
			// exited 0 on pin-mismatch / expired / contradictory-TLS
			// refusals while `bunker list` exited 1, so a scripted
			// `bunker status || alert` gate never fired. The class maps to
			// the distinct TLSRefusalExitCode (2); any other query error
			// keeps the historical behaviour (nil result error, exit 0) —
			// an offline-but-trusted host is a report, not a failure.
			if result.err != nil {
				if class, ok := ClassifyTLSRefusal(result.err); ok {
					return &TLSRefusalExitError{Class: class, Err: result.err}
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&serverName, "server", "", "Server alias (default: active server)")
	cmd.Flags().BoolVar(&allServers, "all", false, "Query all registered servers and audit fleet-inventory coverage (non-zero exit on a coverage hole)")
	cmd.Flags().Bool("all-servers", false, "Alias for --all")

	return cmd
}

// serverStatus holds the collected data for a single server query.
type serverStatus struct {
	entry   ServerEntry
	info    *v1.ServerInfoResponse
	metrics *v1.ServerMetricsResponse
	err     error
}

// statusDialTimeout bounds the TCP CONNECT phase on the status path only.
// Offline hosts do not all refuse connections: the perf-lane measurement
// (PERF-011, 2026-09-29) showed both offline hosts SILENTLY DROP the TCP
// handshake, so connect hangs exactly until whatever deadline applies — with
// only queryServer's 30s per-server context, one silent-drop server pinned the
// `bunker status --all` wall at 30s even though connect would have taken any
// timeout offered (curl --connect-timeout T errors at exactly T for T=2,5,8,
// while the online control connects in 0.35s). A 5s dial bound is ~6x the
// observed online connect latency and cuts the offline path to ~5s.
//
// The overall 30s context.WithTimeout in queryServer is UNCHANGED: once a
// connection is established, a slow-but-alive server still gets its full 30s
// of request time. The documented trade-off: a server that takes >5s to ACCEPT
// (but is alive) now flips OFFLINE at the dial bound where it previously
// waited 30s — accepted because real daemons answer connect in well under 1s
// and the status path is a read-only health overview.
const statusDialTimeout = 5 * time.Second

// newStatusBunkerdClient is newBunkerdClient for the status path only. It
// applies the same trust decision (resolveClientTLS) but swaps in a transport
// whose DialContext bounds the TCP connect phase at statusDialTimeout, so a
// silent-drop offline host fails fast instead of burning the full 30s
// per-server context on the handshake. Other newBunkerdClient callers
// (agenttools, audit, ...) are untouched and keep the default dial behaviour.
// The trust-refusal seam is the named-class one (tlsRefusedTransport), so
// `bunker status` sees the same TLS refusal classes every other verb does.
func newStatusBunkerdClient(entry ServerEntry) bunkerv1connect.BunkerdClient {
	httpClient := &http.Client{Timeout: 300 * time.Second}

	tlsCfg, err := resolveClientTLS(entry)
	if err != nil {
		httpClient.Transport = tlsRefusedTransport{url: entry.URL, err: err}
		return bunkerv1connect.NewBunkerdClient(httpClient, entry.URL)
	}
	dialer := statusDialer
	transport := &http.Transport{DialContext: dialer.DialContext}
	if tlsCfg != nil {
		transport.TLSClientConfig = tlsCfg
	}
	httpClient.Transport = transport
	return bunkerv1connect.NewBunkerdClient(httpClient, entry.URL, clientOptions(entry)...)
}

// statusDialer is the dialer newStatusBunkerdClient builds its transport from,
// kept as a package-level var so tests can assert the bound is actually wired
// (the DialContext closure hides the dialer value at runtime).
var statusDialer = &net.Dialer{Timeout: statusDialTimeout}

// queryServer contacts a single bunkerd server and collects its info and
// metrics. If ServerInfo fails the server is considered offline. If
// ServerMetrics fails (e.g. not implemented on older servers) the metrics
// fields are left nil and shown as "N/A".
func queryServer(entry ServerEntry) serverStatus {
	st := serverStatus{entry: entry}

	client := newStatusBunkerdClient(entry)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	token := resolveToken(entry)

	// 1. ServerInfo — required for "online" status.
	infoReq := connect.NewRequest(&v1.ServerInfoRequest{})
	if token != "" {
		infoReq.Header().Set("Authorization", "Bearer "+token)
	}
	infoResp, err := client.ServerInfo(ctx, infoReq)
	if err != nil {
		st.err = fmt.Errorf("server info: %w", err)
		return st
	}
	st.info = infoResp.Msg

	// 2. ServerMetrics — best-effort; failure is non-fatal.
	metricsReq := connect.NewRequest(&v1.ServerMetricsRequest{})
	if token != "" {
		metricsReq.Header().Set("Authorization", "Bearer "+token)
	}
	metricsResp, err := client.ServerMetrics(ctx, metricsReq)
	if err == nil {
		st.metrics = metricsResp.Msg
	}
	// On error, st.metrics stays nil → formatted as "N/A".

	return st
}

// printAllServerStatus queries every server in the config and prints
// a per-server status overview.
//
// The fan-out is CONCURRENT (PERF-009). An unreachable server burns its whole
// per-server timeout inside queryServer, so a serial walk costs the SUM of
// every server's latency: 14 servers with 2 offline measured 68.3-69.1s wall,
// where the two 30s timeouts alone were ~60s of it. Querying every server in
// its own goroutine bounds the wall time by the SLOWEST single server instead,
// without touching the per-server timeout or any per-server result.
//
// Each goroutine owns its positionally indexed slot — no shared append and no
// mutex — and the caller renders the slots in sorted-name order afterwards, so
// the output is byte-identical to the previous serial implementation.
//
// GAP-083: the sections printed are the UNION of the local registry and the
// committed fleet inventory (internal/fleet), and every declared host is
// reconciled against what was observed. Before this, the overview showed only
// what the operator happened to have registered: bunker-las-01 served agents
// for 32+ days while `bunker status --all` omitted it entirely, and the one
// registry entry it did have pointed at a port its daemon never listened on.
// A declared host that is missing from the registry, unreachable, on an
// undeclared port, or below the daemon version floor now prints a loud FAILED
// line and makes the command exit non-zero, so a coverage hole is a failure a
// scheduler notices instead of an absent section nobody can see.
func printAllServerStatus(cfg *CLIConfig) error {
	if len(cfg.Servers) == 0 {
		return fmt.Errorf("no servers configured; run 'bunker connect' first")
	}

	// The fleet's own declaration. A malformed embedded inventory is a broken
	// build artifact, not a runtime condition to degrade past.
	inv, err := loadFleetInventory()
	if err != nil {
		return fmt.Errorf("load fleet inventory: %w", err)
	}
	if inv == nil {
		// A loader that returns (nil, nil) would otherwise panic on the first
		// field access; an absent declaration is an empty one, and the empty
		// declaration simply declares nothing.
		inv = &fleet.Inventory{}
	}

	// Every declared host needs a section; every registered server keeps its
	// own. Union both name sets, deduplicated and sorted (deterministic
	// output, and the order is independent of which results arrive first).
	seen := make(map[string]bool, len(cfg.Servers)+len(inv.Hosts))
	names := make([]string, 0, len(cfg.Servers)+len(inv.Hosts))
	for name := range cfg.Servers {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	for _, name := range inv.Names() {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)

	fmt.Println()
	fmt.Printf("══════════ Bunker Server Status (%d servers registered, %d declared in the fleet inventory) ══════════\n",
		len(cfg.Servers), len(inv.Hosts))
	fmt.Println()

	// One goroutine per REGISTERED server, each writing its own slot; declared
	// hosts with no registry entry have nothing to query. The wait
	// happens-before the print loop's reads of results.
	results := make([]serverStatus, len(names))
	registered := make([]bool, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		entry, ok := cfg.Servers[name]
		registered[i] = ok
		if !ok {
			continue
		}
		wg.Add(1)
		go func(i int, entry ServerEntry) {
			defer wg.Done()
			results[i] = queryServer(entry)
		}(i, entry)
	}
	wg.Wait()

	// What the registry + the live query know, per declared host.
	observed := make(map[string]fleet.Observation, len(names))
	for i, name := range names {
		if !registered[i] {
			continue
		}
		st := results[i]
		o := fleet.Observation{Registered: true, URL: st.entry.URL, Reachable: st.err == nil}
		if o.Reachable && st.info != nil {
			o.Version = st.info.GetVersion()
		}
		observed[name] = o
	}

	verdicts := inv.Reconcile(observed)
	byName := make(map[string]fleet.Verdict, len(verdicts))
	failing := make([]fleet.Verdict, 0, len(verdicts))
	for _, v := range verdicts {
		byName[v.Host.Name] = v
		if v.Failed() {
			failing = append(failing, v)
		}
	}

	// Print in sorted order — the order responses arrived in is irrelevant.
	for i, name := range names {
		if !registered[i] {
			// A declared host the registry does not know. The section exists
			// precisely because the alternative is an overview that silently
			// omits a host which serves agents.
			fmt.Print(formatFleetGapSection(byName[name]))
		} else {
			fmt.Print(formatServerStatus(results[i]))
			if v, ok := byName[name]; ok {
				fmt.Print(formatFleetVerdict(v))
			}
		}
		if i < len(names)-1 {
			fmt.Println()
		}
	}

	if len(verdicts) > 0 {
		fmt.Println()
		fmt.Print(formatFleetCoverageSummary(verdicts, failing))
	}
	// DF-BUNKER-64: a TLS/trust refusal in the overview is a failure too —
	// a security refusal must never exit 0, and it must not be MASKED by
	// another failure class either. The sweep runs BEFORE the coverage
	// verdict returns: when a declared host is unreachable AND a registered
	// host refused on trust, both are printed above, but the exit code names
	// the stronger verdict (TLSRefusalExitCode for the refusal, not the
	// generic 1 for coverage) — a monitoring gate that branches on the code
	// gets "untrustworthy", never just "something failed".
	for i, name := range names {
		if !registered[i] {
			continue
		}
		if st := results[i]; st.err != nil {
			if class, ok := ClassifyTLSRefusal(st.err); ok {
				return &TLSRefusalExitError{Class: class, Err: fmt.Errorf("server %q: %w", name, st.err)}
			}
		}
	}

	if len(failing) > 0 {
		return fmt.Errorf("fleet inventory coverage: %d of %d declared hosts failing (%s) — see the Fleet lines above",
			len(failing), len(verdicts), describeFailures(failing))
	}

	return nil
}

// describeFailures renders "name STATUS, name STATUS" for the exit message.
func describeFailures(failing []fleet.Verdict) string {
	parts := make([]string, 0, len(failing))
	for _, v := range failing {
		parts = append(parts, fmt.Sprintf("%s %s", v.Host.Name, v.Status))
	}
	return strings.Join(parts, ", ")
}

// formatFleetVerdict renders the fleet-inventory line for a host that is both
// declared and present in the registry. The OK line carries the coverage
// evidence (endpoint, port, version against the floor) so a reader of the
// overview can see that the declaration was actually CHECKED rather than
// assumed.
func formatFleetVerdict(v fleet.Verdict) string {
	switch {
	case v.Status == fleet.StatusRetired:
		return "  Fleet:    RETIRED — " + v.Detail + "\n"
	case v.OK():
		return "  Fleet:    OK — " + v.Detail + "\n"
	}
	var b strings.Builder
	b.WriteString("  Fleet:    FAILED — " + v.Detail + "\n")
	b.WriteString("            declared in the committed fleet inventory (internal/fleet/inventory.yaml); the local registry does not satisfy that declaration\n")
	return b.String()
}

// formatFleetGapSection renders a section for a DECLARED host that has no
// registry entry on this host: no client can select it by name, which is the
// exact shape the fleet inventory exists to make visible (GAP-083 —
// bunker-las-01 ran an active daemon while this overview omitted it).
func formatFleetGapSection(v fleet.Verdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "── %s ──\n", v.Host.Name)
	fmt.Fprintf(&b, "  Declared: %s (%s) at %s, ports %s\n",
		v.Host.Name, v.Host.Role, v.Host.Address, v.Host.PortList())
	if v.Status == fleet.StatusRetired {
		b.WriteString("  Fleet:    RETIRED — " + v.Detail + "\n")
		return b.String()
	}
	fmt.Fprintf(&b, "  Status:   %s\n", v.Status)
	b.WriteString("  Fleet:    FAILED — " + v.Detail + "\n")
	b.WriteString("  Impact:   a host that serves agents but is missing from the registry is invisible to `bunker list`,\n")
	b.WriteString("            `bunker status --server <name>` and every client that selects a server by name\n")
	if v.Host.Note != "" {
		b.WriteString("  Note:     " + oneLine(v.Host.Note) + "\n")
	}
	return b.String()
}

// formatFleetCoverageSummary renders the audit table: one line per declared
// host with its verdict, so the overview ends with the fleet's coverage state
// rather than with whichever server happened to sort last.
func formatFleetCoverageSummary(verdicts, failing []fleet.Verdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "══════════ Fleet inventory coverage (%d declared, %d failing) ══════════\n",
		len(verdicts), len(failing))
	for _, v := range verdicts {
		mark := "OK  "
		if v.Failed() {
			mark = "FAIL"
		}
		fmt.Fprintf(&b, "  %s %-16s %-18s %s\n", mark, v.Host.Name, v.Status, v.Detail)
	}
	return b.String()
}

// oneLine folds a multi-line note into one line for a status row.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// formatServerStatus renders a single serverStatus as a human-readable section.
func formatServerStatus(st serverStatus) string {
	var b strings.Builder
	name := st.entry.Name
	if name == "" {
		name = st.entry.URL
	}

	// OFFLINE case.
	if st.err != nil {
		b.WriteString(fmt.Sprintf("── %s ──\n", name))
		b.WriteString(fmt.Sprintf("  URL:      %s\n", st.entry.URL))
		b.WriteString(fmt.Sprintf("  Status:   OFFLINE\n"))
		b.WriteString(fmt.Sprintf("  Error:    %v\n", st.err))
		return b.String()
	}

	// ONLINE case.
	info := st.info
	hostname := info.GetHostname()
	if hostname == "" {
		hostname = name
	}

	b.WriteString(fmt.Sprintf("── %s ──\n", name))
	b.WriteString(fmt.Sprintf("  Hostname: %s\n", hostname))
	b.WriteString(fmt.Sprintf("  URL:      %s\n", st.entry.URL))
	b.WriteString(fmt.Sprintf("  Version:  %s\n", info.GetVersion()))
	b.WriteString(fmt.Sprintf("  Status:   ONLINE\n"))
	b.WriteString(fmt.Sprintf("  Uptime:   %s\n", formatUptime(info.GetUptimeSeconds())))
	b.WriteString(fmt.Sprintf("  Agents:   %d/%d\n", info.GetAgentCount(), info.GetMaxAgents()))
	b.WriteString(formatTmpIsolation(info.GetTmpIsolation(), info.GetTmpIsolationDetail()))
	// NET-BUNKER-010 §5.2: the daemon-wide default network-isolation mode —
	// same honesty contract as the /tmp line (empty = predates the surface,
	// never rendered as "shared").
	b.WriteString(formatDefaultNetworkMode(info.GetDefaultNetworkMode(), info.GetDefaultNetworkBoundary()))
	// DF-BUNKER-82: the daemon's egress vocabulary — empty means it predates
	// the egress surface, which the spawn CLI now refuses enforced modes on.
	b.WriteString(formatEgressModes(info.GetEgressModesSupported()))
	b.WriteString(formatResidue(info.GetResidue()))

	// Metrics (best-effort).
	if st.metrics != nil {
		m := st.metrics
		b.WriteString(fmt.Sprintf("  CPU:      %.1f%%\n", m.GetCpuUsagePercent()))
		b.WriteString(fmt.Sprintf("  Memory:   %s / %s\n", humanBytes(m.GetMemoryUsedBytes()), humanBytes(m.GetMemoryTotalBytes())))
		diskUsed := m.GetDiskUsedBytes()
		diskTotal := m.GetDiskTotalBytes()
		diskPct := diskUsagePercent(diskUsed, diskTotal)
		diskWarn := diskWarning(diskPct)
		b.WriteString(fmt.Sprintf("  Disk:     %s%s\n", diskWarn, formatDisk(diskUsed, diskTotal)))
		// Show a prominent WARNING banner when disk exceeds 90%.
		if diskAlert(diskPct) {
			b.WriteString(fmt.Sprintf("\n  ╔══════════════════════════════════════════════╗\n"))
			b.WriteString(fmt.Sprintf("  ║  ⚠  WARNING: Disk usage at %.1f%% — critically high.  ║\n", diskPct))
			b.WriteString(fmt.Sprintf("  ║  Agent spawns may fail due to disk space.          ║\n"))
			b.WriteString(fmt.Sprintf("  ╚══════════════════════════════════════════════╝\n\n"))
		}
		if m.GetDockerContainersTotal() > 0 {
			b.WriteString(fmt.Sprintf("  Docker:   %d containers\n", m.GetDockerContainersTotal()))
		}
		// Show agent tunnel URLs if present.
		for _, a := range m.GetAgents() {
			if a.GetPublicUrl() != "" {
				b.WriteString(fmt.Sprintf("  Tunnel:   %s → %s\n", a.GetAgentId(), a.GetPublicUrl()))
			}
		}
	} else {
		b.WriteString("  CPU:      N/A\n")
		b.WriteString("  Memory:   N/A\n")
		b.WriteString("  Disk:     N/A\n")
	}

	return b.String()
}

// formatTmpIsolation renders the /tmp isolation line of the ONLINE status
// section (DF-BUNKER-9). The daemon reports the /tmp policy it actually
// enforces; a CLI must never let the README's private-/tmp promise stand
// unverified:
//
//	private     -> "  /tmp:     private (per-session pam_namespace instance)"
//	host-shared -> the line plus a prominent WARNING banner mirroring the
//	               disk-warning banner, because the README promise does NOT
//	               hold on this host
//	unknown     -> "  /tmp:     unknown — <detail>"
//	(empty)     -> "  /tmp:     not reported by this daemon — …" (a daemon
//	               that predates capability reporting, e.g. any tagged
//	               v0.1.x build)
func formatTmpIsolation(level, detail string) string {
	switch level {
	case "private":
		return "  /tmp:     private (per-session pam_namespace instance)\n"
	case "host-shared":
		var b strings.Builder
		b.WriteString("  /tmp:     HOST-SHARED — agent sessions see the host /tmp\n")
		b.WriteString("\n")
		b.WriteString("  ╔══════════════════════════════════════════════════════════╗\n")
		b.WriteString("  ║  ⚠  WARNING: Private /tmp is NOT active on this host.           ║\n")
		b.WriteString("  ║  Agent exec sessions share the host /tmp; the README's        ║\n")
		b.WriteString("  ║  'Private /tmp per agent' promise does not hold here.         ║\n")
		b.WriteString("  ╚══════════════════════════════════════════════════════════╝\n")
		if detail != "" {
			b.WriteString(fmt.Sprintf("  Reason:   %s\n", detail))
		}
		return b.String()
	case "unknown":
		if detail != "" {
			return fmt.Sprintf("  /tmp:     unknown — %s\n", detail)
		}
		return "  /tmp:     unknown\n"
	default:
		// Empty (or any unrecognized value): the daemon predates capability
		// reporting — e.g. any tagged v0.1.x release built before the
		// isolation feature (GAP-075) landed. Nothing here proves /tmp is
		// private, so the CLI says so instead of staying silent.
		return "  /tmp:     not reported by this daemon — it predates capability reporting; build/run a daemon from the same commit as the CLI (private /tmp is not guaranteed)\n"
	}
}

// formatResidue renders the DF-BUNKER-21 residue inventory reported by
// ServerInfo. The counts are what an operator needs after a failed spawn: the
// QA host held 11 orphan bunker-* users, ~2.5GB of homes and fresh linger
// entries with 0 registered agents, and no status surface said so.
// Since DF-BUNKER-126 the census carries a fifth count — orphan
// home.<user>.bin.rootlesskit AppArmor profiles — exactly the class
// `bunker reap` would remove, so the status line can no longer read
// "0 orphans" while the reaper counts hundreds on the same host.
//
// Three states, mirroring formatTmpIsolation's honesty contract:
//
//	ok        -> the five counts, one line
//	partial / unavailable -> the counts PLUS the probe status and the exact
//	             planes that could not be read (a "0" that came from an
//	             unreadable directory must never read as "host is clean")
//	(absent)  -> the daemon predates residue reporting; say so instead of
//	             printing zeroes the daemon never probed
func formatResidue(inv *v1.ResidueInventory) string {
	if inv == nil {
		return "  Residue:  not reported by this daemon — it predates residue inventory reporting (DF-BUNKER-21); agent users/homes/keys/linger entries left behind on this host are NOT visible here\n"
	}

	var b strings.Builder
	b.WriteString("  Residue:  " + residueCount(inv.GetOrphanUsers(), "orphan user", "orphan users") +
		", " + residueCount(inv.GetOrphanHomes(), "orphan home", "orphan homes") +
		", " + residueCount(inv.GetOrphanKeys(), "orphan key", "orphan keys") +
		", " + residueCount(inv.GetStaleLingerEntries(), "stale linger entry", "stale linger entries") +
		", " + residueCount(inv.GetOrphanProfiles(), "orphan profile", "orphan profiles") +
		" (" + residueCount(inv.GetRegisteredAgents(), "registered agent", "registered agents") + ")\n")

	switch inv.GetStatus() {
	case "ok":
		// every plane probed: nothing to add
	case "", "unknown":
		// A daemon that reports the counts but no status cannot be trusted to
		// have probed every plane; say so rather than implying "ok".
		b.WriteString("  Probe:    status not reported by this daemon — the counts above may be a lower bound\n")
	default:
		b.WriteString(fmt.Sprintf("  Probe:    %s — the counts above are a LOWER BOUND (not every plane could be read)\n", inv.GetStatus()))
		if detail := inv.GetDetail(); detail != "" {
			b.WriteString(fmt.Sprintf("            %s\n", detail))
		}
	}

	if inv.GetOrphanUsers()+inv.GetOrphanHomes()+inv.GetOrphanKeys()+inv.GetStaleLingerEntries()+inv.GetOrphanProfiles() > 0 {
		b.WriteString("            residue present: this host holds agent users/homes/keys/linger entries with no registered agent behind them\n")
	}
	if inv.GetOrphanProfiles() > 0 {
		b.WriteString("            profile orphans present: `bunker reap` would remove them (dry run first; --apply is an operator decision on the host)\n")
	}
	return b.String()
}

// residueCount renders "N <noun>", pluralised when N != 1, so the status line
// never reads "1 orphan users".
func residueCount(n uint32, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, singular)
	}
	return fmt.Sprintf("%d %s", n, plural)
}

// formatUptime converts seconds into a human-readable duration string.
func formatUptime(seconds uint64) string {
	if seconds == 0 {
		return "unknown"
	}
	days := seconds / 86400
	hours := (seconds % 86400) / 3600
	mins := (seconds % 3600) / 60
	secs := seconds % 60

	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm %ds", hours, mins, secs)
	}
	if mins > 0 {
		return fmt.Sprintf("%dm %ds", mins, secs)
	}
	return fmt.Sprintf("%ds", secs)
}

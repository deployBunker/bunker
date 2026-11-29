// bunkerd — Bunker agent host daemon
// Single binary gRPC+REST server managing per-user Docker hosts.
//
// Architecture:
//   - gRPC on :9090 (TLS + token auth)
//   - REST gateway on :8080 (same handlers, same auth)
//   - systemd user units for per-agent dockerd lifecycle
//   - Cloudflare Tunnel / Tailscale for public networking
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"github.com/deployBunker/bunker/internal/agent"
	"github.com/deployBunker/bunker/internal/cli"
	"github.com/deployBunker/bunker/internal/config"
	"github.com/deployBunker/bunker/internal/server"
	"github.com/deployBunker/bunker/internal/version"
)

const defaultConfigPath = "/etc/bunkerd/config.yaml"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "bunkerd: %v\n", err)
		os.Exit(1)
	}
}

// printVersion writes the version block to w. The --version flag and the
// `version` positional verb both call it, so the two forms stay byte-identical
// and use one implementation. internal/hostsetup.ParseDaemonVersionOutput
// parses exactly this shape (a "bunkerd <version>" line, then lines prefixed
// commit: / built: / caps:), so field order and indentation are load-bearing.
//
// caps: carries the spawn-side capability tokens this build reports
// (internal/agent.SpawnCapabilities). The installer's daemon-skew probe
// REQUIRES the isolation-grant token, because a version number alone cannot
// prove a capability — a bare `go build` reports the package default version.
func printVersion(w io.Writer) {
	fmt.Fprintf(w, "bunkerd %s\n", version.Version)
	fmt.Fprintf(w, "  commit:     %s\n", version.Commit)
	fmt.Fprintf(w, "  built:      %s\n", version.BuildDate)
	fmt.Fprintf(w, "  caps:       %s\n", strings.Join(agent.SpawnCapabilities(), ","))
	fmt.Fprintf(w, "  go version: %s\n", runtime.Version())
	fmt.Fprintf(w, "  platform:   %s/%s\n", runtime.GOOS, runtime.GOARCH)
}

func run() error {
	// Flags
	var (
		showHelp    bool
		showVersion bool
		showPaths   bool
		cfgPath     string
	)

	fs := flag.NewFlagSet("bunkerd", flag.ContinueOnError)
	fs.BoolVar(&showHelp, "help", false, "Show help")
	fs.BoolVar(&showHelp, "h", false, "Show help (shorthand)")
	fs.BoolVar(&showVersion, "version", false, "Print version")
	fs.BoolVar(&showVersion, "v", false, "Print version (shorthand)")
	// GAP-181: print the resolved secret/state path surface (locations and
	// modes only, never values) and exit — the daemon-side twin of the
	// `bunker paths` diagnostic. Runs after config load so the entries show
	// what THIS daemon actually resolves; never binds a port.
	fs.BoolVar(&showPaths, "show-paths", false, "Print resolved secret/state paths (locations/modes/rules, no values) and exit")
	fs.StringVar(&cfgPath, "config", defaultConfigPath, "Config file path")
	fs.StringVar(&cfgPath, "c", defaultConfigPath, "Config file path (shorthand)")

	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `bunkerd — Bunker agent host daemon

Usage:
  bunkerd [flags]
  bunkerd --show-paths Print resolved secret/state paths (locations/modes only) and exit
  bunkerd port-pool check  Print the port-pool geometry vs agent.max_agents and exit
  bunkerd version      Print version (same as --version)
  bunkerd help         Show this help (same as --help)

Flags:
  -h, --help       Show help
  -v, --version    Print version
      --show-paths Print resolved secret/state paths (locations/modes/rules,
                   no values) and exit
  -c, --config     Config file path (default: %s)
                   Also settable via BUNKERD_CONFIG env var
                   Example: cp config.example.yaml /etc/bunkerd/config.yaml

bunkerd starts the Bunker gRPC+REST server that manages per-user
Docker agent hosts. Send SIGINT/SIGTERM for graceful shutdown.
`, defaultConfigPath)
	}

	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}

	// DF-BUNKER-122: an explicitly configured config path is a contract —
	// the operator named a file to read, so a path that cannot be read is
	// fatal, never a silent fall-through to built-in defaults. A path left
	// at its default keeps the lenient "defaults are in force" behaviour the
	// daemon has always had for "no config file configured", and programmatic
	// config.Load callers keep that contract too (internal/config tests rely
	// on it). fs.Visit is what distinguishes an explicit -config/-c from the
	// flag default; the BUNKERD_CONFIG env tier below counts as explicit.
	configExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "config" || f.Name == "c" {
			configExplicit = true
		}
	})

	// Positional arguments (GAP-078). Go's flag package stops parsing at the
	// first non-flag token, so without this block `bunkerd version` leaves
	// cfgPath at the default and falls straight through to config.Load and the
	// serve path — loading the real config and racing the running daemon for
	// ports and agent reconciliation. That is the entry path behind the
	// DF-BUNKER-13 second-bunkerd incident. Resolve positionals here, before
	// anything reads config, binds a port or installs a signal handler.
	if args := fs.Args(); len(args) > 0 {
		// FLEET-INFRA-1: `port-pool check` is the only two-token verb; every
		// other verb stays single-token (the original GAP-078 shape).
		if len(args) > 1 && (args[0] != "port-pool" || len(args) > 2) {
			return fmt.Errorf("unexpected argument %q", args[1])
		}
		switch args[0] {
		case "version":
			printVersion(os.Stdout)
			return nil
		case "help":
			fs.Usage()
			return nil
		case "port-pool":
			// FLEET-INFRA-1: config-level port-pool diagnostic. Like
			// --show-paths, it loads config and prints a verdict without
			// binding a port or touching the running daemon — the check an
			// operator can run against ANY deployment's config (live or
			// staged) before/after changing pool geometry or max_agents.
			if len(args) < 2 || args[1] != "check" {
				return fmt.Errorf("usage: bunkerd port-pool check")
			}
			if len(args) > 2 {
				return fmt.Errorf("unexpected argument %q (usage: bunkerd port-pool check)", args[2])
			}
			// DF-BUNKER-122: this diagnostic validates the config the
			// operator named. A path that cannot be read is fatal here too —
			// a green verdict computed from defaults is the exact defect this
			// row closes. (port-pool resolves the flag path only;
			// BUNKERD_CONFIG has never applied to this verb.)
			if configExplicit {
				if err := requireExplicitConfigReadable(cfgPath); err != nil {
					return err
				}
			}
			return runPortPoolCheck(cfgPath)
		default:
			return fmt.Errorf("unknown argument %q", args[0])
		}
	}

	if showHelp {
		fs.Usage()
		return nil
	}

	if showVersion {
		printVersion(os.Stdout)
		return nil
	}

	// Config: flag takes priority, then env var
	if cfgPath == defaultConfigPath {
		if envPath := os.Getenv("BUNKERD_CONFIG"); envPath != "" {
			cfgPath = envPath
			// DF-BUNKER-122: a configured env path is as explicit as a
			// flag path — the same unreadable-path gate applies.
			configExplicit = true
		}
	}

	// DF-BUNKER-122: the explicitly-configured-path gate, covering both
	// remaining entry points below (--show-paths and the daemon boot). It
	// must fire BEFORE config.Load so an unreadable named path can never
	// reach the lenient stat-fallback inside Load — and therefore never
	// reach EnsureJWTSecret (which would write a generated secret into a
	// tree chosen by defaults the operator never selected) nor the
	// "bunkerd config loaded" startup log.
	if configExplicit {
		if err := requireExplicitConfigReadable(cfgPath); err != nil {
			return fmt.Errorf("load config: %w", err)
		}
	}

	// GAP-181: config is loaded FIRST so the diagnostic shows what THIS
	// daemon actually resolves (the *_FILE secrets already resolved by
	// Load), then the path surface is printed — locations and modes only —
	// and the process exits before anything binds a listener. The cfgPath
	// env tier (BUNKERD_CONFIG) has been applied above, so --show-paths
	// follows the same precedence as a real boot.
	if showPaths {
		cfg, err := config.Load(cfgPath)
		if err != nil {
			return fmt.Errorf("load config: %w", err)
		}
		res := cli.ResolveDaemonPaths(cfg, cfgPath)
		cli.PrintPaths(os.Stdout, res,
			"bunkerd --show-paths — resolved secret/state locations (GAP-181)")
		return nil
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	// DF-BUNKER-122 provenance: mirror Load's internal read gate at
	// reporting time. A successful Load plus a readable, non-directory path
	// means the file was actually read; anything else means this boot runs
	// on built-in defaults (possible only when the path was NOT explicitly
	// configured, per the gate above). The startup log reports exactly this
	// (server.ConfigSource), so "bunkerd config loaded" is never a false
	// statement.
	configFileRead := false
	if st, serr := os.Stat(cfgPath); serr == nil && !st.IsDir() {
		configFileRead = true
	}

	// Arm the host-level rootless installer cache (GAP-091): env wins over
	// the config file (BUNKERD_* convention), the config file wins over the
	// DefaultConfig default. An empty env var is treated as unset so it
	// never clobbers an explicit config value; an empty config value keeps
	// the legacy uncached download path.
	cacheDir := cfg.Agent.RootlessInstallerCacheDir
	if envCacheDir := os.Getenv(agent.RootlessInstallerCacheDirEnv); envCacheDir != "" {
		cacheDir = envCacheDir
	}
	agent.SetRootlessInstallerCacheDir(cacheDir)

	// DF-BUNKER-95: refuse to boot when the DEFAULT agent.base_data_dir
	// already holds another daemon's state tree while this daemon's own
	// registry lives elsewhere. Without this gate a scratch daemon that
	// repointed ports/registry/ssh_dir but left agent.base_data_dir at the
	// default READS the production daemon's instance identity
	// (loadOrCreateDaemonInstanceID), so startup reconciliation classifies
	// every production agent as its own orphan and destroys live agents.
	//
	// It runs BEFORE EnsureJWTSecret below, because that step can WRITE a
	// generated secret into whatever tree it resolves — never into a foreign
	// one — and it runs long before the agent manager resolves (and would
	// adopt) the identity file. Read-only: it creates nothing.
	if err := cfg.DetectForeignInstanceCollision(); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}

	// DF-BUNKER-102: the mirror shape — the config gave this daemon its OWN
	// agent.base_data_dir, but agent.registry.path (or its unset default)
	// still resolves into the DEFAULT tree, so boot would replay ANOTHER
	// daemon's registry and reconcile its live agents as this daemon's own
	// (observed live as a restore + destroy of foreign agents within 60s).
	// Same read-only, before-EnsureJWTSecret position as the gate above.
	if err := cfg.DetectBorrowedRegistryCollision(); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}

	// Authentication gate: refuse to start when auth is enabled but no
	// credential is configured; warn loudly when auth is explicitly disabled.
	//
	// GAP-129 runs first: config.Load has already resolved the inline /
	// *_FILE / BUNKER_AUTH_*_FILE credential sources; EnsureJWTSecret then
	// loads the persisted jwt_secret or generates one on first boot, so the
	// gate below sees the secret that will actually sign tokens and the
	// apikey manager is seeded with the same value it will keep across
	// restarts. A generation/persistence failure is fatal here — before any
	// listener binds.
	if notice, err := cfg.EnsureJWTSecret(); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	} else if notice != "" {
		fmt.Fprintln(os.Stderr, notice)
	}
	if warn, err := cfg.CheckAuth(); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	} else if warn != "" {
		fmt.Fprintln(os.Stderr, warn)
	}

	// Subordinate-id gate (GAP-140 / SEC-22): the user-namespace separation
	// between agents is only real if their subuid/subgid ranges are pairwise
	// disjoint. Refuse to start when an existing overlap is detected rather
	// than run with a false isolation guarantee. Remediate with
	// `bunker subid-migrate` (preview) or `bunker subid-migrate --apply`.
	if err := agent.CheckSubIDOverlaps(); err != nil {
		return fmt.Errorf("refusing to start: %w\n  run `bunker subid-migrate` to preview a fix, or `bunker subid-migrate --apply` to rewrite managed agent ranges", err)
	}

	// Create and run server
	srv := server.New(cfg, server.ConfigSource{Path: cfgPath, FileRead: configFileRead})

	// Context that cancels on SIGINT/SIGTERM
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		cancel()
	}()

	return srv.Run(ctx)
}

// requireExplicitConfigReadable (DF-BUNKER-122) refuses an explicitly
// configured config path that cannot be stat-ed. internal/config.Load keeps
// its lenient absent-path contract for the DEFAULT path and for programmatic
// callers (internal/config/config_test.go and rootless_cache_test.go rely on
// it); the defect this closes is at the flag boundary. An operator who named
// a file asked to read THAT file, so ENOENT — and EACCES on an unsearchable
// parent — must fail the command instead of silently booting defaults (a
// green port-pool verdict, a "bunkerd config loaded" log line and a
// generated jwt_secret were all previously computed from defaults the
// operator never chose).
func requireExplicitConfigReadable(path string) error {
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("config file %s is not readable: %w — built-in defaults are NOT substituted for an explicitly configured path (omit --config to accept defaults)", path, err)
	}
	return nil
}

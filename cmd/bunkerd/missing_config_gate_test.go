//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The DF-BUNKER-122 arms: `bunkerd --config <path that does not exist>` used
// to silently boot built-in defaults — a green port-pool verdict, a
// "bunkerd config loaded" startup line, and a generated jwt_secret, all
// computed from defaults the operator never chose. These tests pin the fix:
// an explicitly configured path (flag or BUNKERD_CONFIG) that cannot be
// stat-ed is fatal at every CLI entry point, BEFORE config.Load's lenient
// default fallback can run.

func TestRun_MissingExplicitConfigIsFatal_PortPool(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "overcomit.yaml")
	setArgs(t, "--config", absent, "port-pool", "check")
	err := run()
	if err == nil {
		t.Fatal("port-pool check with an explicitly configured absent path must fail, got nil error (a verdict would be computed from defaults)")
	}
	if !strings.Contains(err.Error(), absent) {
		t.Errorf("error must name the configured path %q, got: %v", absent, err)
	}
	if !strings.Contains(err.Error(), "no such file") {
		t.Errorf("error must say the path was not found, got: %v", err)
	}
	if strings.Contains(err.Error(), "verdict:") {
		t.Errorf("no pool verdict may be computed for an unreadable config, got: %v", err)
	}
}

func TestRun_MissingExplicitConfigIsFatal_PortPoolShorthand(t *testing.T) {
	// -c is the documented shorthand for --config; the explicitness gate
	// must treat it identically.
	absent := filepath.Join(t.TempDir(), "overcomit.yaml")
	setArgs(t, "-c", absent, "port-pool", "check")
	err := run()
	if err == nil {
		t.Fatal("port-pool check via -c with an absent path must fail, got nil error")
	}
	if !strings.Contains(err.Error(), absent) {
		t.Errorf("error must name the configured path %q, got: %v", absent, err)
	}
}

func TestRun_MissingExplicitConfigIsFatal_DaemonBootBeforeSecretWrite(t *testing.T) {
	// Mirror of the probe's 05-daemon-start-typo-path arm: auth satisfiable
	// from the environment, so the ONLY thing standing between the typo'd
	// path and a running daemon is this gate. Pre-fix, this boot generated
	// a jwt_secret into the (scratch) state tree and logged "bunkerd config
	// loaded" before dying on an unrelated default path.
	scratch := t.TempDir()
	absent := filepath.Join(scratch, "absent.yaml")
	t.Setenv("BUNKERD_AUTH_TOKEN", "scratchtok-not-a-real-credential")
	t.Setenv("BUNKERD_AGENT_BASE_DATA_DIR", filepath.Join(scratch, "data"))

	setArgs(t, "--config", absent)
	err := run()
	if err == nil {
		t.Fatal("daemon boot with an explicitly configured absent path must fail, got nil error")
	}
	if !strings.Contains(err.Error(), absent) {
		t.Errorf("error must name the configured path %q, got: %v", absent, err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "jwt") {
		t.Errorf("error must come from the config gate, not from jwt secret handling, got: %v", err)
	}

	// No secret may have been generated into the state tree the defaults
	// would have chosen: EnsureJWTSecret persists <base_data_dir>/secrets/
	// jwt_secret, and the pre-fix boot wrote exactly that file.
	var found []string
	walkErr := filepath.WalkDir(scratch, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if !d.IsDir() {
			found = append(found, path)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk scratch tree: %v", walkErr)
	}
	if len(found) != 0 {
		t.Errorf("a failed config gate must not create any state-tree files, found: %v", found)
	}
}

func TestRun_MissingExplicitConfigEnvTierIsFatal_Boot(t *testing.T) {
	// BUNKERD_CONFIG is the documented env tier; a path configured through
	// it is as explicit as a flag path and gets the same gate.
	absent := filepath.Join(t.TempDir(), "env-config.yaml")
	t.Setenv("BUNKERD_CONFIG", absent)
	t.Setenv("BUNKERD_AUTH_TOKEN", "scratchtok-not-a-real-credential")
	t.Setenv("BUNKERD_AGENT_BASE_DATA_DIR", filepath.Join(t.TempDir(), "data"))

	setArgs(t)
	err := run()
	if err == nil {
		t.Fatal("daemon boot with an explicitly configured BUNKERD_CONFIG pointing at an absent path must fail, got nil error")
	}
	if !strings.Contains(err.Error(), absent) {
		t.Errorf("error must name the configured path %q, got: %v", absent, err)
	}
}

func TestRun_RequireExplicitConfigReadableMessages(t *testing.T) {
	// The helper itself: present file passes, absent file fails with a
	// message that names the path and the defaults policy.
	present := filepath.Join(t.TempDir(), "config.yaml")
	if werr := os.WriteFile(present, []byte("auth:\n  enabled: false\n"), 0o600); werr != nil {
		t.Fatalf("write config: %v", werr)
	}
	if err := requireExplicitConfigReadable(present); err != nil {
		t.Errorf("readable path must pass the gate, got: %v", err)
	}

	absent := filepath.Join(t.TempDir(), "absent.yaml")
	err := requireExplicitConfigReadable(absent)
	if err == nil {
		t.Fatal("absent path must fail the gate, got nil error")
	}
	if !strings.Contains(err.Error(), absent) || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("gate error must name the path as not found, got: %v", err)
	}
	if !strings.Contains(err.Error(), "defaults are NOT substituted") {
		t.Errorf("gate error must state the defaults policy, got: %v", err)
	}
}

// TestRun_ExplicitConfigGatePrecedesLoad is the DF-BUNKER-122 ordering
// invariant for the process entry point, as a source-level proof, mirroring
// TestRun_ForeignCollisionGatePrecedesSecretWriteAndServe: in run() the
// explicit-config-path gate must run BEFORE config.Load (whose internal stat
// gate silently falls back to defaults) and therefore before EnsureJWTSecret,
// server.New and srv.Run.
func TestRun_ExplicitConfigGatePrecedesLoad(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	const runHeader = "func run() error {"
	runStart := strings.Index(string(src), runHeader)
	if runStart < 0 {
		t.Fatal("run() not found in main.go; this guard can no longer prove ordering")
	}
	body := string(src)[runStart:]

	gate := strings.Index(body, "requireExplicitConfigReadable(cfgPath)")
	if gate < 0 {
		t.Fatal("run() no longer calls requireExplicitConfigReadable — the DF-BUNKER-122 explicit-path gate is gone")
	}
	for _, later := range []string{
		"config.Load(cfgPath)",
		"cfg.EnsureJWTSecret()",
		"server.New(cfg",
		"srv.Run(ctx)",
	} {
		idx := strings.Index(body, later)
		if idx < 0 {
			t.Fatalf("%s not found in run(); this guard can no longer prove ordering", later)
		}
		if gate > idx {
			t.Errorf("the explicit-config gate at offset %d runs AFTER %s at %d — an unreadable named path could reach the lenient default fallback first", gate, later, idx)
		}
	}

	// The startup log must carry the config provenance: main.go has to pass
	// a server.ConfigSource, and the default-path case must record whether
	// the file was actually read.
	if !strings.Contains(body, "server.ConfigSource{Path: cfgPath, FileRead: configFileRead}") {
		t.Fatal("run() no longer passes server.ConfigSource — the startup log cannot name the config file actually read (DF-BUNKER-122 AC3)")
	}
}

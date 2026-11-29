package server

import (
	"os"
	"strings"
	"testing"

	"github.com/deployBunker/bunker/internal/config"
)

// DF-BUNKER-122: the daemon's startup log used to say "bunkerd config loaded"
// with no provenance, which was a false statement whenever the configured
// path could not be read (the boot silently ran on built-in defaults). The
// startup line now names the file actually read, or states explicitly that
// no file was read and defaults are in force.

func TestConfigLogAttr_Provenance(t *testing.T) {
	cfg := config.DefaultConfig()
	s := New(cfg) // no ConfigSource: hand-built config, defaults honest

	t.Run("no provenance reports defaults in force", func(t *testing.T) {
		got := s.configLogAttr()
		if !strings.Contains(got, "defaults in force") || !strings.Contains(got, "no config file was read") {
			t.Errorf("zero ConfigSource must state defaults are in force, got %q", got)
		}
	})

	t.Run("file read names the path", func(t *testing.T) {
		s.configSrc = ConfigSource{Path: "/etc/bunkerd/config.yaml", FileRead: true}
		got := s.configLogAttr()
		if got != "/etc/bunkerd/config.yaml" {
			t.Errorf("FileRead provenance must be the bare path, got %q", got)
		}
	})

	t.Run("file not read states it explicitly", func(t *testing.T) {
		s.configSrc = ConfigSource{Path: "/etc/bunkerd/config.yaml", FileRead: false}
		got := s.configLogAttr()
		if !strings.HasPrefix(got, "/etc/bunkerd/config.yaml") {
			t.Errorf("not-read provenance must still name the configured path, got %q", got)
		}
		if !strings.Contains(got, "not read") || !strings.Contains(got, "defaults in force") {
			t.Errorf("not-read provenance must state defaults are in force, got %q", got)
		}
	})
}

// TestRun_StartupLogCarriesConfigProvenance is the wiring half of AC3, as a
// source-level proof in the house style: Run's "bunkerd config loaded" line
// must render s.configLogAttr(), and main.go must supply the ConfigSource the
// attribute is rendered from (asserted in cmd/bunkerd).
func TestRun_StartupLogCarriesConfigProvenance(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("read server.go: %v", err)
	}
	const loadedLine = `s.logger.Info("bunkerd config loaded", "config", s.configLogAttr(),`
	if !strings.Contains(string(src), loadedLine) {
		t.Fatal(`the startup log no longer carries "config" provenance — a "config loaded" line without the file actually read (or an explicit defaults statement) is the DF-BUNKER-122 defect class`)
	}
}

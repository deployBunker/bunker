package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestContainerModePersistentConfig(t *testing.T) {
	if DefaultConfig().ContainerModePersistent {
		t.Fatal("persistent mode must default off")
	}
	for _, tc := range []struct {
		name, file, env string
		want            bool
	}{
		{"absent", "", "", false},
		{"file on", "container_mode_persistent: true\n", "", true},
		{"env on beats file off", "container_mode_persistent: false\n", "true", true},
		{"env off beats file on", "container_mode_persistent: true\n", "false", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BUNKERD_CONTAINER_MODE_PERSISTENT", tc.env)
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.file), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ContainerModePersistent != tc.want {
				t.Fatalf("got %v, want %v", cfg.ContainerModePersistent, tc.want)
			}
		})
	}
}

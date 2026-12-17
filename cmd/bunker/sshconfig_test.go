package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// TestRootCommandRegistersSSHConfig pins the registration of the
// `bunker ssh-config` command group: it must be on the real root invocation,
// list its verbs in help, and be absent from the pre-registration build of
// newerCLISubcommandReleases only as an UNRELEASED command (the generated
// map carries it with an explicit "newer than <tag>" clause once
// regenerated).
func TestRootCommandRegistersSSHConfig(t *testing.T) {
	root := newRootCommand()
	found := false
	for _, c := range root.Commands() {
		if c.Name() == "ssh-config" {
			found = true
		}
	}
	if !found {
		t.Fatal("ssh-config is not registered on the root command")
	}

	var out bytes.Buffer
	root2 := newRootCommand()
	root2.SetOut(&out)
	root2.SetErr(io.Discard)
	root2.SetArgs([]string{"ssh-config", "--help"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("`bunker ssh-config --help` errored: %v", err)
	}
	help := out.String()
	for _, want := range []string{"add", "remove", "list", "verify", "agent"} {
		if !strings.Contains(help, want) {
			t.Errorf("`bunker ssh-config --help` missing %q:\n%s", want, help)
		}
	}

	// The generated newercli map must carry the new command (regenerated via
	// go run cmd/bunker/gen_newercli_map.go), so an old released client that
	// is asked for it gets the actionable upgrade hint instead of cobra's
	// bare unknown-command error.
	if _, ok := newerCLISubcommandReleases["ssh-config"]; !ok {
		t.Errorf("ssh-config missing from newerCLISubcommandReleases — regenerate with: go run cmd/bunker/gen_newercli_map.go")
	}
}

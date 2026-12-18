package cli

// Validation tests for `bunker ssh-config` entries. HostName, User,
// Port and IdentityFile are rendered into managed blocks as `keyword value`
// lines, so the CLI must refuse values that would corrupt the config file or
// smuggle extra ssh-config directives into the block:
//
//   - a whitespace/control character in a value either makes ssh reject the
//     whole file ("garbage at end of line" is a FATAL config error) or ends
//     the line early and lets the remainder become directives — e.g.
//     `StrictHostKeyChecking no` injected ahead of the block's own safe
//     default would silently win (first obtained value wins in ssh_config).
//   - a bracketed IPv6 literal (`[::1]`) resolves fine under `ssh -G` (it
//     echoes the brackets) but can never be connected to, because HostName
//     takes the bare literal; the CLI normalizes instead of writing a dead
//     entry.
//
// The store-level tests pin the invariant for every caller; the command
// tests pin the operator-facing refusals (byte-identical file on refusal)
// and the bracket normalization.

import (
	"strings"
	"testing"
)

func TestStore_AddEntry_RefusesUnsafeHostValues(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\n")
	before := e.conf()
	for _, host := range []string{
		"a b",                                // splits the line: fatal config error for ssh
		"a	b",                                // tab: same class
		"a\nb",                               // newline: a directive-smuggling line break
		"a\r\nb",                             // CRLF injection
		"a\x00b",                             // NUL
		"a\x1fb",                             // escape
		"host\n    StrictHostKeyChecking no", // the actual attack shape
		"# comment",                          // leading '#': ssh reads the rest as a comment -> "Missing argument" for the WHOLE file
		";reboot",                            // leading ';': comment starter on other ssh versions
		strings.Repeat("a", 256),             // over-length token
	} {
		_, err := e2StoreAdd(e, sshConfigEntry{Alias: "demo", HostName: host, Port: "22"})
		if err == nil {
			t.Fatalf("HostName %q must be refused", host)
		}
		if !strings.Contains(err.Error(), "single token") && !strings.Contains(err.Error(), "too long") && !strings.Contains(err.Error(), "comment starter") {
			t.Fatalf("refusal for %q must name the rule, got: %v", host, err)
		}
	}
	if e.conf() != before {
		t.Fatalf("refused adds must not touch the file; file now:\n%s", e.conf())
	}
}

func TestStore_AddEntry_RefusesUnsafeUserAndPort(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	for _, entry := range []sshConfigEntry{
		{Alias: "demo", HostName: "h", Port: "22", User: "u\n    ForwardAgent yes"},
		{Alias: "demo", HostName: "h", Port: "22", User: "u v"},
		{Alias: "demo", HostName: "h", Port: "70000"}, // uint32 flag would allow it; ssh accepts 1-65535
		{Alias: "demo", HostName: "h", Port: "0"},
		{Alias: "demo", HostName: "h", Port: "22x"},
		{Alias: "demo", HostName: "", Port: "22"}, // no HostName at all
	} {
		if _, err := e2StoreAdd(e, entry); err == nil {
			t.Fatalf("entry %+v must be refused", entry)
		}
	}
}

// TestStore_AddEntry_AcceptsIPv6Literal pins the practical IPv6 shape: the
// bare literal is a safe single token and renders into a valid block.
func TestStore_AddEntry_AcceptsIPv6Literal(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	if _, err := e2StoreAdd(e, sshConfigEntry{Alias: "v6", HostName: "::1", User: "kara", Port: "38543"}); err != nil {
		t.Fatalf("bare IPv6 literal must be accepted: %v", err)
	}
	conf := e.conf()
	if !strings.Contains(conf, "    HostName ::1\n") || !strings.Contains(conf, "    Port 38543\n") {
		t.Fatalf("IPv6 block not rendered as intended:\n%s", conf)
	}
}

func TestNormalizeSSHHostName(t *testing.T) {
	for in, want := range map[string]string{
		"[::1]":         "::1",
		"[2001:db8::1]": "2001:db8::1",
		"::1":           "::1", // already bare
		"10.1.2.3":      "10.1.2.3",
		"host.example":  "host.example",
		"[]":            "[]", // not a literal wrapper: left for validation to refuse
	} {
		if got := normalizeSSHHostName(in); got != want {
			t.Errorf("normalizeSSHHostName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSSHConfigAdd_RefusesHostDirectiveInjection(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\n")
	before := e.conf()
	_, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.1.2.3\n    StrictHostKeyChecking no", "--port", "22", "--no-verify")
	if err == nil {
		t.Fatal("an injected directive via --host must be refused")
	}
	if !strings.Contains(err.Error(), "single token") {
		t.Fatalf("refusal must name the rule: %v", err)
	}
	if e.conf() != before {
		t.Fatalf("refused add must leave the file byte-identical; file now:\n%s", e.conf())
	}
}

// TestSSHConfigAdd_NormalizesBracketedIPv6Literal: the operator-facing fix —
// `--host '[::1]'` must land as the bare literal, because HostName with
// brackets verifies under `ssh -G` yet can never be connected to.
func TestSSHConfigAdd_NormalizesBracketedIPv6Literal(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	if _, err := runSSHConfig(t, "add", "v6", "--file", e.confPath,
		"--host", "[::1]", "--user", "kara", "--port", "22", "--no-verify"); err != nil {
		t.Fatalf("bracketed literal add: %v", err)
	}
	conf := e.conf()
	if !strings.Contains(conf, "    HostName ::1\n") {
		t.Fatalf("HostName must be the bare literal:\n%s", conf)
	}
	if strings.Contains(conf, "[::1]") {
		t.Fatalf("bracketed literal leaked into the block:\n%s", conf)
	}
}

func TestSSHConfigAdd_RefusesPortOutOfRange(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\n")
	before := e.conf()
	_, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
		"--host", "10.1.2.3", "--port", "70000", "--no-verify")
	if err == nil {
		t.Fatal("--port beyond 65535 must be refused")
	}
	if e.conf() != before {
		t.Fatalf("refused add must leave the file untouched:\n%s", e.conf())
	}
}

// TestSSHConfigAdd_RefusesUnsafeKeyPath pins the IdentityFile values quoting
// cannot express: quotes, backslashes, control characters and leading
// comment starters. A path WITH spaces is legal now (rendered as a quoted
// ssh_config argument — see sshconfig_audit_test.go); these shapes are not.
func TestSSHConfigAdd_RefusesUnsafeKeyPath(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\n")
	before := e.conf()
	for _, key := range []string{
		`/tmp/a"b`,      // a double quote cannot survive quoted-argument round-trips
		`/tmp/a\b`,      // backslash: same class
		"/tmp/a\nb",     // newline corrupts the config even inside quotes
		"/tmp/a\x00b",   // NUL
		"/tmp/a\x1fb",   // escape
		"#comment-like", // leading '#': comment starter
		";comment-starter",
	} {
		if _, err := runSSHConfig(t, "add", "demo", "--file", e.confPath,
			"--host", "10.1.2.3", "--key", key, "--no-verify"); err == nil {
			t.Fatalf("unsafe --key %q must be refused", key)
		}
	}
	if e.conf() != before {
		t.Fatalf("refused adds must not touch the file; file now:\n%s", e.conf())
	}
}

// --- Provenance metadata (Server / Agent) injection — the review's P1 ------
//
// The metadata values are rendered verbatim onto the managed block's single
// `# bunker: server=<server> agent=<agent>` COMMENT line. A value containing
// a newline would end that comment early and smuggle live ssh directives
// AHEAD of the block's safe defaults (first obtained value wins in
// ssh_config(5)); the verify path inspects only the six resolution keys, so
// a smuggled `UserKnownHostsFile /dev/null` would ride through with a green
// report. The store must refuse such values before anything is written.

func TestValidateSSHConfigEntry_RefusesNewlineDirectiveInjectionViaMetadata(t *testing.T) {
	// The exact attack shape the independent review demonstrated: a newline +
	// leading-whitespace directive in the Agent provenance metadata.
	evilAgent := sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22",
		Agent: "x\n    UserKnownHostsFile /dev/null"}
	if err := validateSSHConfigEntry(evilAgent); err == nil {
		t.Fatal("a newline-carrying Agent metadata value must be refused at the entry boundary")
	} else if !strings.Contains(err.Error(), "single token") {
		t.Fatalf("refusal must name the token rule, got: %v", err)
	}
	evilServer := sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22",
		Server: "x\r\n    StrictHostKeyChecking no"}
	if err := validateSSHConfigEntry(evilServer); err == nil {
		t.Fatal("a CRLF-carrying Server metadata value must be refused")
	}
}

func TestStore_AddEntry_RefusesUnsafeProvenanceMetadata(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\n")
	before := e.conf()
	for _, entry := range []sshConfigEntry{
		{Alias: "demo", HostName: "10.1.1.1", Port: "22", Agent: "x\n    UserKnownHostsFile /dev/null"},
		{Alias: "demo", HostName: "10.1.1.1", Port: "22", Server: "s\n    ForwardAgent yes"},
		{Alias: "demo", HostName: "10.1.1.1", Port: "22", Agent: "a b"},    // space
		{Alias: "demo", HostName: "10.1.1.1", Port: "22", Server: "s\tt"},  // tab
		{Alias: "demo", HostName: "10.1.1.1", Port: "22", Agent: "a\rb"},   // CR
		{Alias: "demo", HostName: "10.1.1.1", Port: "22", Agent: "a\x00b"}, // NUL
		{Alias: "demo", HostName: "10.1.1.1", Port: "22", Agent: "a\x1fb"}, // escape
		{Alias: "demo", HostName: "10.1.1.1", Port: "22", Server: strings.Repeat("s", 256)},
	} {
		if _, err := e2StoreAdd(e, entry); err == nil {
			t.Fatalf("provenance metadata entry %+v must be refused", entry)
		}
	}
	if e.conf() != before {
		t.Fatalf("refused adds must not touch the file; file now:\n%s", e.conf())
	}
}

// Valid metadata must keep working end to end: rendered once, parsed back,
// and byte-identical on re-add (the idempotence contract depends on the
// render/parse round trip staying exact).
func TestStore_AddEntry_MetadataRoundTrip(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\n")
	entry := sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22", Server: "prod", Agent: "ag123"}
	added, err := e2StoreAdd(e, entry)
	if err != nil || !added {
		t.Fatalf("valid metadata add: added=%v err=%v", added, err)
	}
	conf := e.conf()
	if !strings.Contains(conf, "# bunker: server=prod agent=ag123\n") {
		t.Fatalf("metadata line not rendered as intended:\n%s", conf)
	}
	s, err := openSSHConfigStore(e.confPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.entries()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Server != "prod" || got[0].Agent != "ag123" {
		t.Fatalf("parsed-back metadata wrong: %+v", got)
	}
	added, err = e2StoreAdd(e, entry)
	if err != nil || added {
		t.Fatalf("byte-identical re-add must be a no-op: added=%v err=%v", added, err)
	}
}

// e2StoreAdd is the store-level helper: the same call addEntry makes, against
// the test env's config path.
func e2StoreAdd(e *sshConfigTestEnv, entry sshConfigEntry) (bool, error) {
	s, err := openSSHConfigStore(e.confPath)
	if err != nil {
		return false, err
	}
	return s.addEntry(entry)
}

// TestSSHConfigAdd_RealSSHParsesRenderedBlocks is the integration proof for
// the validation rules: a config whose managed blocks were written by
// addEntry parses clean under the REAL ssh binary (the rules exist because
// the opposite shape is a fatal config error for every alias in the file).
func TestSSHConfigAdd_RealSSHParsesRenderedBlocks(t *testing.T) {
	requireBinary(t, "ssh")
	e := newSSHConfigTestEnv(t)
	if _, err := e2StoreAdd(e, sshConfigEntry{Alias: "v6", HostName: "::1", User: "kara", Port: "38543"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e2StoreAdd(e, sshConfigEntry{Alias: "v4", HostName: "10.1.2.3", Port: "2222"}); err != nil {
		t.Fatal(err)
	}
	out, err := runSSHGBinary(e.confPath, "v6", execTimeout)
	if err != nil {
		t.Fatalf("real ssh -G must parse the rendered config: %v", err)
	}
	eff := parseSSHGOutput(out)
	if eff.HostName != "::1" || eff.Port != "38543" {
		t.Fatalf("real ssh resolved v6 to %s:%s, want ::1:38543", eff.HostName, eff.Port)
	}
}

// TestSSHConfigAdd_RealSSHFatalShape pins WHY the leading-comment-starter
// refusal exists: a `HostName #...` line in the file is not a per-alias
// quirk — ssh refuses to parse the WHOLE file ("Missing argument"), so even
// an unrelated alias breaks. If OpenSSH ever changes this behavior, this
// test fails and the validation rule can be revisited.
func TestSSHConfigAdd_RealSSHFatalShape(t *testing.T) {
	requireBinary(t, "ssh")
	e := newSSHConfigTestEnv(t)
	e.writeConf("# operator config\nHost broken\n    HostName # oops\n    Port 22\nHost mine\n    HostName 10.1.2.3\n    Port 22\n")
	if _, err := runSSHGBinary(e.confPath, "mine", execTimeout); err == nil {
		t.Fatal("expected ssh -G to fail on the whole file when any value is a bare comment starter")
	}
}

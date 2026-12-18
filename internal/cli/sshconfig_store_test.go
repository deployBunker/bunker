package cli

// Tests for the bunker-managed OpenSSH config store: parse / splice / atomic
// write / locking for `bunker ssh-config`. The store owns ONE contract:
//
//  1. Managed blocks live between `# BEGIN bunker-managed <alias>` and
//     `# END bunker-managed <alias>` marker lines; only those blocks are ever
//     mutated, and every byte outside them survives every operation unchanged.
//  2. Writes are locked (flock) and atomic (temp file + rename in the same
//     directory), so concurrent `add`/`remove` invocations cannot tear the
//     file or lose each other's blocks.
//  3. An alias that appears in an UNMANAGED `Host` line is a conflict: the
//     store refuses to touch it (first-obtained-wins in ssh_config(5) means
//     an earlier unmanaged block would silently shadow ours).
//  4. A malformed marker structure (unclosed block, mismatched aliases) is an
//     error — never a silent partial rewrite.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestSSHConfigStore_RoundTripByteExact(t *testing.T) {
	// The parser must be a byte-exact identity function on arbitrary content:
	// split on "\n" and re-join preserves every byte, including CRLF line
	// endings and a missing trailing newline.
	inputs := []string{
		"",
		"Host a\n",
		"Host a",                  // no trailing newline
		"Host a\r\n  Port 22\r\n", // CRLF
		"\n\n\n",
		"# comment\r\nHost b\n\tUser x\n",
	}
	for i, in := range inputs {
		if got := joinLines(splitLines(in)); got != in {
			t.Errorf("case %d: round-trip changed bytes: %q -> %q", i, in, got)
		}
	}
}

func TestSSHConfigStore_ParseBlocks(t *testing.T) {
	one := "# BEGIN bunker-managed demo\nHost demo\n    HostName 10.1.2.3\n# END bunker-managed demo\n"
	two := one + "Host other\n  User root\n" + managedMarker("second", false) + "Host second\n" + managedMarker("second", true)

	cases := []struct {
		name    string
		content string
		want    []string // managed aliases, in order; nil => error
		wantErr string
	}{
		{name: "empty", content: "", want: nil},
		{name: "single block", content: one, want: []string{"demo"}},
		{
			name:    "two blocks with unmanaged text around",
			content: "# top\n" + two + "# bottom\n",
			want:    []string{"demo", "second"},
		},
		{
			name:    "unclosed block",
			content: managedMarker("demo", false) + "Host demo\n",
			wantErr: "never closed",
		},
		{
			name:    "mismatched end alias",
			content: managedMarker("demo", false) + "Host demo\n" + managedMarker("other", true),
			wantErr: "mismatches its BEGIN marker",
		},
		{
			name:    "end without begin",
			content: managedMarker("demo", true),
			wantErr: "without a matching BEGIN",
		},
		{
			name:    "malformed alias in marker",
			content: managedMarker("bad alias!", false) + managedMarker("bad alias!", true),
			wantErr: "malformed managed marker",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parts, err := parseSSHConfigParts(tc.content)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got parts %+v", tc.wantErr, parts)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %q does not contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var got []string
			for _, p := range parts {
				if p.managed {
					got = append(got, p.alias)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("managed aliases = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSSHConfigStore_SpliceAddPreservesOtherBytes(t *testing.T) {
	existing := "# my own header\nHost personal\n  HostName example.org\n  User me\n\n# trailing comment\n"
	e := sshConfigEntry{Alias: "demo", HostName: "10.1.2.3", User: "ops", Port: "22"}

	out, err := spliceAddEntry(existing, e)
	if err != nil {
		t.Fatalf("spliceAddEntry: %v", err)
	}
	// Everything the operator wrote must survive byte-for-byte, in order.
	for _, frag := range []string{"# my own header\n", "Host personal\n  HostName example.org\n  User me\n", "# trailing comment\n"} {
		if !strings.Contains(out, frag) {
			t.Fatalf("unrelated content lost:\n%s", out)
		}
	}
	if !strings.HasSuffix(out, "# END bunker-managed demo\n") {
		t.Fatalf("managed block must be appended at the END, got:\n%s", out)
	}
	if !strings.Contains(out, "# trailing comment\n# BEGIN bunker-managed demo\n") {
		t.Fatalf("block not appended directly after the operator's last line:\n%s", out)
	}
}

func TestSSHConfigStore_SpliceReplaceKeepsPosition(t *testing.T) {
	first := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22"})
	second := renderManagedBlock(sshConfigEntry{Alias: "other", HostName: "10.0.0.2", Port: "22"})
	existing := "# keep me\n" + first + "unmanaged text\n" + second

	// Replace demo's hostname: the new block lands where the old one was.
	newBlock := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.9", Port: "22"})
	out, err := spliceAddEntry(existing, sshConfigEntry{Alias: "demo", HostName: "10.0.0.9", Port: "22"})
	if err != nil {
		t.Fatalf("spliceAddEntry: %v", err)
	}
	if strings.Contains(out, "HostName 10.0.0.1\n") {
		t.Fatalf("old demo block still present after replace:\n%s", out)
	}
	if !strings.Contains(out, newBlock) {
		t.Fatalf("new block missing:\n%s", out)
	}
	// Position: the replaced block must stay where the old one was — before
	// "unmanaged text" and the second block.
	if strings.Index(out, newBlock) > strings.Index(out, "unmanaged text") {
		t.Fatalf("replaced block moved position:\n%s", out)
	}
	if !strings.Contains(out, "# keep me\n") || !strings.Contains(out, "unmanaged text\n") {
		t.Fatalf("surrounding content lost:\n%s", out)
	}
	if !strings.Contains(out, second) {
		t.Fatalf("unrelated managed block damaged:\n%s", out)
	}
}

func TestSSHConfigStore_SpliceRemoveOnlyManaged(t *testing.T) {
	block := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22"})
	existing := "# head\n" + block + "Host mine\n  User me\n# tail\n"
	out, err := spliceRemoveEntry(existing, "demo")
	if err != nil {
		t.Fatalf("spliceRemoveEntry: %v", err)
	}
	if strings.Contains(out, "bunker-managed") || strings.Contains(out, "10.0.0.1") {
		t.Fatalf("managed block remnants left behind:\n%s", out)
	}
	want := "# head\nHost mine\n  User me\n# tail\n"
	if out != want {
		t.Fatalf("unrelated content changed:\n got %q\nwant %q", out, want)
	}
}

func TestSSHConfigStore_SpliceRemoveMissingAlias(t *testing.T) {
	_, err := spliceRemoveEntry("# nothing managed\n", "ghost")
	if err == nil || !strings.Contains(err.Error(), "no managed entry") {
		t.Fatalf("expected a no-managed-entry error, got %v", err)
	}
}

func TestSSHConfigStore_RoundTripWithManagedBlock(t *testing.T) {
	// Regression: a file whose LAST bytes are a managed block's newline used
	// to lose that newline on the parse/rebuild round-trip, so the NEXT
	// append merged its BEGIN marker onto the END marker line (found by
	// TestSSHConfigStore_MutateConcurrent).
	block := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22"})
	e := sshConfigEntry{Alias: "other", HostName: "10.0.0.2", Port: "22"}
	for _, content := range []string{"# head\n" + block, block, "# head\n" + block + "# tail\n"} {
		out, err := spliceAddEntry(content, e)
		if err != nil {
			t.Fatalf("spliceAddEntry(%q): %v", content, err)
		}
		if strings.Contains(out, "demo# BEGIN") {
			t.Fatalf("END marker merged with the appended block:\n%q", out)
		}
		if !strings.Contains(out, "# BEGIN bunker-managed other\n") {
			t.Fatalf("new block missing:\n%q", out)
		}
		// The re-add of the SAME entry must still be an exact no-op.
		again, err := spliceAddEntry(out, e)
		if err != nil {
			t.Fatalf("re-add: %v", err)
		}
		if again != out {
			t.Fatalf("no-op add changed bytes:\n got %q\nwant %q", again, out)
		}
	}
}

func TestSSHConfigStore_AddIdempotentBytes(t *testing.T) {
	e := sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22", User: "ops"}
	once := renderManagedBlock(e)
	twice, err := spliceAddEntry(once, e)
	if err != nil {
		t.Fatalf("re-add: %v", err)
	}
	if twice != once {
		t.Fatalf("idempotent add changed bytes:\n got %q\nwant %q", twice, once)
	}
}

func TestSSHConfigStore_UnmanagedHostConflict(t *testing.T) {
	block := renderManagedBlock(sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22"})
	cases := []struct {
		name     string
		content  string
		conflict bool
	}{
		{"no host lines", "User x\n", false},
		{"exact host", "Host demo\n  User x\n", true},
		{"case-insensitive keyword", "host demo\n", true},
		{"alias is one of several patterns", "Host alpha demo beta\n", true},
		{"different case alias does NOT match", "Host Demo\n", false},
		{"pattern does not match exact alias", "Host demo-*\n", false},
		{"wildcard is not refused (verify catches real shadowing)", "Host *\n  ForwardAgent yes\n", false},
		{"inside managed block is ours", block, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, ok := unmanagedHostConflict(tc.content, "demo")
			if ok != tc.conflict {
				t.Fatalf("conflict = %v (line %d), want %v", ok, line, tc.conflict)
			}
			if ok && line <= 0 {
				t.Fatalf("conflict reported without a line number: %d", line)
			}
		})
	}
}

func TestSSHConfigStore_ValidateAlias(t *testing.T) {
	valid := []string{"demo", "bunker-abc123", "My.Host_1", "a", strings.Repeat("x", 128)}
	invalid := []string{"", " lead", "trail ", "has space", "star*", "que?ry", "bang!", "semi;colon", "-lead", strings.Repeat("x", 129), "sla/sh", "at@sign", "eq=sign"}
	for _, a := range valid {
		if err := validateSSHAlias(a); err != nil {
			t.Errorf("alias %q should be valid: %v", a, err)
		}
	}
	for _, a := range invalid {
		if err := validateSSHAlias(a); err == nil {
			t.Errorf("alias %q should be invalid", a)
		}
	}
}

func TestSSHConfigStore_RenderBlock(t *testing.T) {
	full := renderManagedBlock(sshConfigEntry{
		Alias: "demo", HostName: "10.1.2.3", User: "ops", Port: "2222",
		IdentityFile: "/home/u/.bunker/keys/ag", ForwardAgent: true,
		Server: "srv", Agent: "ag",
	})
	for _, want := range []string{
		"# BEGIN bunker-managed demo\n",
		"Host demo\n",
		"# bunker: server=srv agent=ag\n",
		"    HostName 10.1.2.3\n",
		"    User ops\n",
		"    Port 2222\n",
		"    IdentityFile /home/u/.bunker/keys/ag\n",
		"    IdentitiesOnly yes\n",
		"    StrictHostKeyChecking accept-new\n",
		"    ForwardAgent yes\n",
		"# END bunker-managed demo\n",
	} {
		if !strings.Contains(full, want) {
			t.Fatalf("rendered block missing %q:\n%s", want, full)
		}
	}
	if strings.Contains(full, "ServerAlive") {
		t.Fatalf("block should stay minimal:\n%s", full)
	}

	// No identity => no IdentityFile and no IdentitiesOnly; user unset => no User.
	bare := renderManagedBlock(sshConfigEntry{Alias: "plain", HostName: "h.example", Port: "22"})
	if strings.Contains(bare, "IdentityFile") || strings.Contains(bare, "IdentitiesOnly") || strings.Contains(bare, "User ") {
		t.Fatalf("bare block must omit unset fields:\n%s", bare)
	}
	if !strings.Contains(bare, "    ForwardAgent no\n") {
		t.Fatalf("default must be ForwardAgent no:\n%s", bare)
	}
}

func TestSSHConfigStore_ParseEntry(t *testing.T) {
	// Keywords are case-insensitive in ssh_config(5); the parser must accept
	// any case the operator (or an older bunker) wrote inside the block.
	body := managedMarker("demo", false) +
		"HOST demo\n" +
		"    hostname 10.1.2.3\n" +
		"    USER ops\n" +
		"    port 2222\n" +
		"    identityfile ~/keys/k\n" +
		"    FORWARDAGENT yes\n" +
		"    # bunker: server=srv agent=ag\n" +
		managedMarker("demo", true)
	e, err := parseManagedBlock(body)
	if err != nil {
		t.Fatalf("parseManagedBlock: %v", err)
	}
	if e.Alias != "demo" || e.HostName != "10.1.2.3" || e.User != "ops" || e.Port != "2222" {
		t.Fatalf("parsed entry wrong: %+v", e)
	}
	if e.IdentityFile != "~/keys/k" || !e.ForwardAgent || e.Server != "srv" || e.Agent != "ag" {
		t.Fatalf("parsed entry wrong: %+v", e)
	}
}

// --- Unmanaged-conflict scan must accept every Host-line shape ssh accepts -
//
// ssh_config(5) separates a keyword from its arguments with any whitespace
// (spaces OR tabs) or an optional '=' sign. The conflict scan used to cut on
// a single space, so an unmanaged `Host<TAB>demo` line was invisible to it:
// addEntry appended a managed block that the unmanaged block shadows
// (first obtained value wins), and remove would not report the twin.

func TestSSHConfigStore_UnmanagedHostConflict_LineShapeCoverage(t *testing.T) {
	cases := []struct {
		name string
		line string
		want bool
	}{
		{"space separated (positive control)", "Host demo\n", true},
		{"tab separated", "Host\tdemo\n", true},
		{"multiple spaces", "Host   demo\n", true},
		{"leading tab", "\tHost demo\n", true},
		{"glued equals form", "Host=demo\n", true},
		{"spaced equals form", "Host = demo\n", true},
		{"tab separated equals", "Host=\tdemo\n", true},
		{"hostname keyword is not a Host line", "Hostname demo\n", false},
		{"other keyword glued with equals", "IdentityFile=demo\n", false},
		{"comment line", "# Host demo\n", false},
		{"keyword without argument", "Host\n", false},
		{"lone equals placeholder", "Host=\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, ok := unmanagedHostConflict(tc.line, "demo")
			if ok != tc.want {
				t.Fatalf("conflict = %v (line %d), want %v for %q", ok, line, tc.want, tc.line)
			}
			if ok && line != 1 {
				t.Fatalf("conflict line = %d, want 1", line)
			}
		})
	}
}

// The store-level consequence of the tab shape: add must REFUSE (the tab
// block would shadow the fresh block) and leave the file untouched — the
// probe's exact scenario, now pinned in the repo.
func TestStore_AddEntry_RefusesTabSeparatedUnmanagedHost(t *testing.T) {
	e := newSSHConfigTestEnv(t)
	pre := "Host\tvictim\n    HostName 10.9.9.9\n    User bot\n"
	e.writeConf(pre)
	before := e.conf()
	_, err := e2StoreAdd(e, sshConfigEntry{Alias: "victim", HostName: "10.1.1.1", Port: "22", User: "deploy"})
	if err == nil {
		t.Fatal("a tab-separated unmanaged 'Host' line must be treated as a shadowing conflict")
	}
	if !strings.Contains(err.Error(), "unmanaged") || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("refusal must name the conflict and the line, got: %v", err)
	}
	if e.conf() != before {
		t.Fatalf("refused add must leave the file untouched; file now:\n%s", e.conf())
	}
}

func TestSSHConfigStore_WriteAtomicAndLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	s := &sshConfigStore{path: path}

	if _, err := s.read(); err != nil {
		t.Fatalf("read on missing file must be empty-ok: %v", err)
	}
	e := sshConfigEntry{Alias: "demo", HostName: "10.0.0.1", Port: "22"}
	added, err := s.addEntry(e)
	if err != nil || !added {
		t.Fatalf("addEntry: added=%v err=%v", added, err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("new config mode = %v, want 0600", st.Mode().Perm())
	}
	lockInfo, err := os.Stat(path + lockSuffix)
	if err != nil {
		t.Fatalf("lock file missing after write: %v", err)
	}
	if lockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode = %v, want 0600", lockInfo.Mode().Perm())
	}

	// A second identical add is a no-op that does not touch the file.
	before, _ := os.Stat(path)
	added, err = s.addEntry(e)
	if err != nil || added {
		t.Fatalf("second add: added=%v err=%v", added, err)
	}
	after, _ := os.Stat(path)
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("no-op add rewrote the file (mtime moved)")
	}

	// An existing operator file keeps its mode on rewrite.
	path2 := filepath.Join(dir, "config2")
	if err := os.WriteFile(path2, []byte("Host mine\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	s2 := &sshConfigStore{path: path2}
	if _, err := s2.addEntry(e); err != nil {
		t.Fatalf("addEntry on existing: %v", err)
	}
	st2, _ := os.Stat(path2)
	if st2.Mode().Perm() != 0o640 {
		t.Fatalf("existing mode 0640 not preserved, got %v", st2.Mode().Perm())
	}
}

func TestSSHConfigStore_RefusesInsecurePerms(t *testing.T) {
	dir := t.TempDir()
	badDir := filepath.Join(dir, "loose")
	if err := os.Mkdir(badDir, 0o757); err != nil {
		t.Fatal(err)
	}
	// umask strips bits at Mkdir time; chmod sets them regardless.
	if err := os.Chmod(badDir, 0o757); err != nil {
		t.Fatal(err)
	}
	s := &sshConfigStore{path: filepath.Join(badDir, "config")}
	if _, err := s.addEntry(sshConfigEntry{Alias: "a", HostName: "h", Port: "22"}); err == nil {
		t.Fatal("world-writable parent dir must be refused")
	}

	// A group-writable directory (e.g. a Debian user-private-group setup with
	// umask 002, or t.TempDir itself on such hosts) is ALLOWED: the file's own
	// mode is what ssh polices.
	okDir := filepath.Join(dir, "tight")
	if err := os.Mkdir(okDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(okDir, "config")
	if err := os.WriteFile(path, []byte("Host mine\n"), 0o664); err != nil { // group-writable file
		t.Fatal(err)
	}
	// umask strips bits at WriteFile time too (the CI runner's umask 022 turns
	// 0664 into 0644); chmod sets them regardless so the fixture is what the
	// assertion names: a genuinely group-writable file.
	if err := os.Chmod(path, 0o664); err != nil {
		t.Fatal(err)
	}
	s2 := &sshConfigStore{path: path}
	if _, err := s2.addEntry(sshConfigEntry{Alias: "a", HostName: "h", Port: "22"}); err == nil {
		t.Fatal("group-writable config file must be refused")
	}
}

func TestSSHConfigStore_MutateConcurrent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte("# operator's own line\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := &sshConfigStore{path: path}
			_, errs[i] = s.addEntry(sshConfigEntry{
				Alias: fmt.Sprintf("agent-%02d", i), HostName: "10.0.0.1", Port: "22",
			})
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d failed: %v", i, err)
		}
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(content), "# operator's own line\n") {
		t.Fatalf("operator line lost:\n%s", content)
	}
	for i := 0; i < writers; i++ {
		alias := fmt.Sprintf("agent-%02d", i)
		if !strings.Contains(string(content), "# BEGIN bunker-managed "+alias+"\n") {
			t.Fatalf("alias %s missing after concurrent writes:\n%s", alias, content)
		}
	}
	if got := len(strings.Split(string(content), "# END bunker-managed")); got-1 != writers {
		t.Fatalf("expected %d END markers, file has %d", writers, got-1)
	}
}

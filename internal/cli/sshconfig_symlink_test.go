package cli

// Review-fix tests: a symlinked ssh config must never be replaced by a
// regular file. The atomic write path (temp file + rename) used to rename
// straight over the symlink, so dotfile-manager setups silently ended up
// with two diverging copies of their config: the link replaced by bunker's
// bytes and the link's target frozen at its old content.
//
// The contract pinned here:
//
//   - A symlink to a REGULAR FILE is the safe case: every mutation lands on
//     the resolved target via the same temp+rename atomicity, the symlink
//     itself survives untouched (still a symlink, still pointing where it
//     pointed), modes are preserved, and remove/idempotent-add behave as
//     with a plain file.
//   - Writing through a link is never SILENT: the command prints the link
//     and the resolved target.
//   - Every other shape is refused with the reason named — a dangling link,
//     a link loop, a link to a directory, and a link into a world-writable
//     target directory (following "unless safe" means fail-closed on the
//     unsafe cases, never overwriting or deleting the link).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeSymlinkConf builds <dir>/link -> target with initial content and
// returns the link path, the target path, and the initial content.
func writeSymlinkConf(t *testing.T, dir, linkName, targetPath, initial string) (string, string, string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, linkName)
	if err := os.Symlink(targetPath, link); err != nil {
		t.Fatal(err)
	}
	return link, targetPath, initial
}

func assertStillSymlink(t *testing.T, link, wantTarget string) {
	t.Helper()
	fi, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("Lstat(%s): %v", link, err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s was replaced by a regular file (%v) — the symlink did not survive", link, fi.Mode())
	}
	if got, err := os.Readlink(link); err != nil || got != wantTarget {
		t.Fatalf("link target changed: got %q (err %v), want %q", got, err, wantTarget)
	}
}

func TestSSHConfigStore_SymlinkAddTargetsTheRealFile(t *testing.T) {
	dir := t.TempDir()
	initial := "# operator config\nHost mine\n  HostName example.org\n"
	link, target, _ := writeSymlinkConf(t, dir, "config", filepath.Join(dir, "real-config"), initial)

	s, err := openSSHConfigStore(link)
	if err != nil {
		t.Fatal(err)
	}
	added, err := s.addEntry(sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22"})
	if err != nil || !added {
		t.Fatalf("add through symlink: added=%v err=%v", added, err)
	}

	assertStillSymlink(t, link, filepath.Join(dir, "real-config"))

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	content := string(got)
	if !strings.Contains(content, "# BEGIN bunker-managed demo\n") {
		t.Fatalf("managed block missing from the TARGET file:\n%s", content)
	}
	if !strings.Contains(content, initial) {
		t.Fatalf("unrelated target content damaged:\n%s", content)
	}
	// The link's view and the target's bytes are the same file's content.
	if !strings.Contains(readThrough(t, link), "BEGIN bunker-managed demo") {
		t.Fatalf("reading through the link must show the same bytes:\n%s", readThrough(t, link))
	}
	if fi, err := os.Stat(target); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("target mode = %v (err %v), want 0600 preserved", fi.Mode().Perm(), err)
	}

	// Idempotence and removal behave the same through the link.
	added, err = s.addEntry(sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22"})
	if err != nil || added {
		t.Fatalf("re-add through symlink: added=%v err=%v", added, err)
	}
	res, err := s.removeEntry("demo")
	if err != nil || !res.removed {
		t.Fatalf("remove through symlink: %+v err=%v", res, err)
	}
	assertStillSymlink(t, link, filepath.Join(dir, "real-config"))
	if strings.Contains(readThrough(t, link), "bunker-managed") {
		t.Fatalf("block not removed from the target:\n%s", readThrough(t, link))
	}
}

func readThrough(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestSSHConfigStore_SymlinkRelativeAndChained(t *testing.T) {
	dir := t.TempDir()
	// Relative link (the common dotfiles/ shape) ...
	relTarget := filepath.Join(dir, "ssh", "dot-config")
	link, target, _ := writeSymlinkConf(t, dir, "config", relTarget, "# head\n")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("ssh", "dot-config"), link); err != nil {
		t.Fatal(err)
	}
	s, err := openSSHConfigStore(link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.addEntry(sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22"}); err != nil {
		t.Fatalf("relative-symlink add: %v", err)
	}
	assertStillSymlink(t, link, filepath.Join("ssh", "dot-config"))
	if !strings.Contains(readThrough(t, target), "# BEGIN bunker-managed demo\n") {
		t.Fatalf("relative target not updated:\n%s", readThrough(t, target))
	}
	if strings.Contains(readThrough(t, target), "# head#") {
		t.Fatalf("target content mangled:\n%s", readThrough(t, target))
	}
	// ... and a link-to-a-link chain.
	chainFinal := filepath.Join(dir, "final-config")
	link2, _, _ := writeSymlinkConf(t, dir, "mid", chainFinal, "# chain\n")
	chainLink := filepath.Join(dir, "chain")
	if err := os.Symlink(link2, chainLink); err != nil {
		t.Fatal(err)
	}
	s2, err := openSSHConfigStore(chainLink)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.addEntry(sshConfigEntry{Alias: "chained", HostName: "10.1.1.2", Port: "22"}); err != nil {
		t.Fatalf("chained-symlink add: %v", err)
	}
	assertStillSymlink(t, chainLink, link2)
	assertStillSymlink(t, link2, chainFinal)
	if !strings.Contains(readThrough(t, chainFinal), "# BEGIN bunker-managed chained\n") {
		t.Fatalf("final file of the chain not updated:\n%s", readThrough(t, chainFinal))
	}
}

func TestSSHConfigStore_RefusesUnsafeSymlinkShapes(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "config")

	dangling := filepath.Join(dir, "gone-target")
	if err := os.Symlink(dangling, link); err != nil {
		t.Fatal(err)
	}
	s, err := openSSHConfigStore(link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.addEntry(sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22"}); err == nil {
		t.Fatal("a dangling symlink must be refused")
	} else if !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("dangling refusal must name the symlink, got: %v", err)
	}
	assertStillSymlink(t, link, dangling)
	if _, err := os.Lstat(dangling); !os.IsNotExist(err) {
		t.Fatalf("dangling target must not be created: %v", err)
	}

	// Link to a directory.
	dirTarget := filepath.Join(dir, "adir")
	if err := os.Mkdir(dirTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dirTarget, link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.addEntry(sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22"}); err == nil {
		t.Fatal("a symlink to a directory must be refused")
	}
	assertStillSymlink(t, link, dirTarget)

	// Link loop.
	a := filepath.Join(dir, "loop-a")
	b := filepath.Join(dir, "loop-b")
	if err := os.Symlink(b, a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.addEntry(sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22"}); err == nil {
		t.Fatal("a symlink loop must be refused")
	}
	assertStillSymlink(t, link, a)
}

// Following a symlink is only safe when the target's surroundings are: a
// world-writable target directory lets anyone replace the file the link
// resolves to (and ssh reads through that same link), so it is refused the
// same way a world-writable plain-config directory is.
func TestSSHConfigStore_RefusesSymlinkIntoWorldWritableTargetDir(t *testing.T) {
	dir := t.TempDir()
	loose := filepath.Join(dir, "loose")
	if err := os.Mkdir(loose, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(loose, "config")
	if err := os.WriteFile(target, []byte("# x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o757); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	s, err := openSSHConfigStore(link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.addEntry(sshConfigEntry{Alias: "demo", HostName: "10.1.1.1", Port: "22"}); err == nil {
		t.Fatal("a symlink into a world-writable directory must be refused")
	}
	assertStillSymlink(t, link, target)
}

// Writing through a link is never silent: the add command must say that the
// config is a symlink and which file actually receives the block.
func TestSSHConfigAdd_SymlinkConfigIsAnnounced(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real-config")
	link, _, _ := writeSymlinkConf(t, dir, "config", target, "# operator config\n")
	out, err := runSSHConfig(t, "add", "demo", "--file", link,
		"--host", "10.1.1.1", "--port", "22", "--no-verify")
	if err != nil {
		t.Fatalf("add through symlink: %v", err)
	}
	if !strings.Contains(out, "symlink") || !strings.Contains(out, target) {
		t.Fatalf("add must announce the symlink and its resolved target (got %q)", out)
	}
}

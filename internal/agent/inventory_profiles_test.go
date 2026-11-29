package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ── DF-BUNKER-126: the AppArmor-profile plane ───────────────────────────────
//
// `bunker status` reported "0 orphans" on bunker-las-03 while `bunker reap`
// counted 165 "would remove (user gone)" profiles in the same minute: the
// residue inventory probed users/homes/keys/linger but had NO profile plane.
// These tests pin the fifth plane against a temp profile directory standing in
// for /etc/apparmor.d, with the same classification the reaper applies
// (internal/cli/reap.go reapScanProfiles/reapProfileUser): a managed
// home.<user>.bin.rootlesskit file whose user is gone is the orphan; a managed
// profile whose user still exists is not; unmanaged names, sub-directories and
// dotfiles are ignored entirely. A MISSING directory is an empty plane; a
// directory that cannot be read must land in Status/Detail (never zero).

// pointProfileDirAt points the residue probe's profile directory at dir for one
// test (the same swapStringSeam pattern the other host-path seams use).
func pointProfileDirAt(t *testing.T, dir string) {
	t.Helper()
	swapStringSeam(t, &residueProfileDir, dir)
}

// addProfile materialises one profile file in the fixture's profile directory.
func addProfile(t *testing.T, dir, filename string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filename), []byte("profile\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newProfileFixture(t *testing.T) (*residueFixture, string) {
	t.Helper()
	f := newResidueFixture(t)
	dir := filepath.Join(t.TempDir(), "apparmor.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	pointProfileDirAt(t, dir)
	return f, dir
}

// The core classification: managed+user-gone counts, managed+live-user does
// not, and unmanaged shapes never inflate the count. The reap-parity
// classification has NO daemon-knowledge exemption (unlike the linger plane's)
// — see OrphanProfiles' doc comment.
func TestResidueInventory_CountsOrphanProfiles(t *testing.T) {
	f, dir := newProfileFixture(t)
	// "bunker-live" must resolve as an EXISTING user for this test; every
	// other name is unknown. The stub keeps the test off the ambient
	// /etc/passwd (the lingerStubbedUsersExist pattern).
	lingerStubbedUsersExist(t, []string{"bunker-live"})

	addProfile(t, dir, "home.bunker-gone.bin.rootlesskit")     // managed, user gone: the orphan
	addProfile(t, dir, "home.bunker-live.bin.rootlesskit")     // managed, user exists: not residue
	addProfile(t, dir, "home.bunker-live.bin.rootlesskit-old") // near-miss suffix: unmanaged
	addProfile(t, dir, "home.bunker-gone")                     // no suffix: unmanaged
	addProfile(t, dir, "sync.bin.rootlesskit")                 // no prefix: unmanaged
	addProfile(t, dir, "home..bin.rootlesskit")                // empty user: unmanaged
	addProfile(t, dir, ".home.bunker-gone.bin.rootlesskit")    // dotfile: never listed
	addProfile(t, dir, "README")                               // unrelated policy note: unmanaged
	if err := os.MkdirAll(filepath.Join(dir, "home.bunker-gone.dir.bin.rootlesskit"), 0o755); err != nil {
		t.Fatal(err) // a subdirectory is unmanaged space, exactly as reap treats it
	}

	inv := f.m.ResidueInventory()
	if inv.OrphanProfiles != 1 {
		t.Errorf("OrphanProfiles = %d, want 1 (only home.bunker-gone.bin.rootlesskit is a managed profile whose user is gone): %+v", inv.OrphanProfiles, inv)
	}
	if inv.OrphanUsers != 0 || inv.OrphanHomes != 0 || inv.OrphanKeys != 0 || inv.StaleLinger != 0 {
		t.Errorf("the profile plane must not inflate the other planes' counts: %+v", inv)
	}
	if inv.Total() != 1 {
		t.Errorf("Total() = %d, want 1 (the profile count is part of the five-count sum)", inv.Total())
	}
	if inv.Status != ResidueStatusOK {
		t.Errorf("status = %q, want %q (detail: %s)", inv.Status, ResidueStatusOK, inv.Detail)
	}
}

// A missing profile directory is an EMPTY plane, not a failure: a host that
// never spawned an agent has nothing to report and must not read as partial.
func TestResidueInventory_MissingProfileDirIsZeroAndOK(t *testing.T) {
	f := newResidueFixture(t)
	pointProfileDirAt(t, filepath.Join(t.TempDir(), "does-not-exist"))

	inv := f.m.ResidueInventory()
	if inv.OrphanProfiles != 0 {
		t.Errorf("OrphanProfiles = %d, want 0 for an absent profile directory: %+v", inv.OrphanProfiles, inv)
	}
	if inv.Status != ResidueStatusOK {
		t.Errorf("status = %q, want %q: a missing directory was reported as unreadable (detail: %s)",
			inv.Status, ResidueStatusOK, inv.Detail)
	}
}

// The honesty contract: a profile directory that EXISTS but cannot be read must
// make the status partial and name the apparmor plane in Detail — an unreadable
// plane must never silently read as "no profile orphans".
func TestResidueInventory_UnreadableProfileDirIsPartial(t *testing.T) {
	f := newResidueFixture(t)
	bogus := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(bogus, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	pointProfileDirAt(t, bogus)

	inv := f.m.ResidueInventory()
	if inv.Status != ResidueStatusPartial {
		t.Fatalf("status = %q, want %q (the profile plane could not be read)", inv.Status, ResidueStatusPartial)
	}
	if !strings.Contains(inv.Detail, "apparmor:") {
		t.Errorf("detail does not name the apparmor plane: %q", inv.Detail)
	}
	if inv.OrphanProfiles != 0 && inv.Status == ResidueStatusOK {
		t.Errorf("an unreadable plane reported a count with an ok status: %+v", inv)
	}
}

// PERF contract: the profile plane reuses the manager's short-TTL
// user-existence cache (the linger plane's), so a host carrying hundreds of
// profiles pays at most ONE lookupUser per distinct user per TTL window, and a
// repeat ServerInfo probe inside the window pays none at all.
func TestResidueInventory_ProfileUsersShareTheLingerCache(t *testing.T) {
	f, dir := newProfileFixture(t)
	addProfile(t, dir, "home.bunker-gone.bin.rootlesskit")
	addProfile(t, dir, "home.bunker-gone2.bin.rootlesskit")
	addProfile(t, dir, "home.bunker-gone3.bin.rootlesskit")
	calls := countingUserProbe(t, nil)

	// First probe: three DISTINCT users, so the cache cannot dedupe them —
	// exactly three lookups on probe 1 (one per distinct profile user).
	if got := f.m.ResidueInventory().OrphanProfiles; got != 3 {
		t.Fatalf("OrphanProfiles = %d, want 3 (all three profiles have users gone)", got)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("first probe made %d lookupUser calls, want 3 (one per distinct profile user)", got)
	}

	// Second probe inside the TTL window: the cache serves every verdict, so
	// the seam is NOT re-invoked.
	if got := f.m.ResidueInventory().OrphanProfiles; got != 3 {
		t.Fatalf("OrphanProfiles = %d, want 3 on the immediate second probe", got)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("second probe made %d lookupUser calls, want 3 (cached verdicts are reused, not re-looked-up)", got)
	}
}

// The SAME user behind a linger entry AND a profile costs ONE lookup total:
// the two planes share one cache keyed by the full user name.
func TestResidueInventory_ProfileAndLingerShareOneVerdict(t *testing.T) {
	f, dir := newProfileFixture(t)
	f.addLingerEntry(t, "bunker-both")
	addProfile(t, dir, "home.bunker-both.bin.rootlesskit")
	calls := countingUserProbe(t, nil)

	inv := f.m.ResidueInventory()
	if inv.StaleLinger != 1 || inv.OrphanProfiles != 1 {
		t.Fatalf("StaleLinger = %d, OrphanProfiles = %d; want 1 and 1 (the user is gone on both planes)", inv.StaleLinger, inv.OrphanProfiles)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("made %d lookupUser calls, want 1 (one shared verdict for the same user across both planes)", got)
	}
}

// residueProfileUser is the byte-for-byte mirror of reap.go's reapProfileUser;
// pin its boundary behaviour so the two mirrors cannot silently drift.
func TestResidueProfileUser(t *testing.T) {
	tests := []struct {
		filename string
		wantUser string
		wantOK   bool
	}{
		{"home.bunker-abc.bin.rootlesskit", "bunker-abc", true},
		{"home.u.bin.rootlesskit", "u", true},
		{"home.bunker-abc", "", false},                     // missing suffix
		{"home..bin.rootlesskit", "", false},               // empty user
		{"sync.bin.rootlesskit", "", false},                // missing prefix
		{"bin.rootlesskit", "", false},                     // neither
		{"home.bunker-abc.bin.rootlesskit-old", "", false}, // trailing junk after the suffix
		{"xhome.bunker-abc.bin.rootlesskit", "", false},    // leading junk before the prefix
		{"", "", false}, // empty name
		{"home.bunker-abc.bin.Rootlesskit", "", false}, // case differs: not managed
	}
	for _, tt := range tests {
		gotUser, ok := residueProfileUser(tt.filename)
		if ok != tt.wantOK || gotUser != tt.wantUser {
			t.Errorf("residueProfileUser(%q) = (%q, %v), want (%q, %v)", tt.filename, gotUser, ok, tt.wantUser, tt.wantOK)
		}
	}
}

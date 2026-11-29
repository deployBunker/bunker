package webdav

// PERF-025 in-tree instruments: the equivalence gates and the paired
// whole-tree snapshot benchmark for the exact encoded-length budget
// accounting (entry_len.go + the accountEntryLen seam in ops.go).
//
// Three gates pin the change:
//   - TestProtoEncodedLenIsExact: wherever the arithmetic fast path claims an
//     answer it equals len(json.Marshal(e)) byte for byte; wherever a field
//     carries bytes the default encoder would rewrite (control chars, quote,
//     backslash, HTML, anything >= 0x80) it declines.
//   - TestProtoBudgetAccountingIdentical: both accounting shapes book the SAME
//     number of budget bytes for the same tree, clean and hostile alike.
//   - TestProtoEndToEndSnapshotIdentical: at the HTTP boundary — real POST
//     /dav/ op=snapshot depth=infinity with X-Bunker-Max-Bytes set — count,
//     truncated flag and the entries array are identical between the old and
//     new accounting, the hostile-named fixture entries take the fallback arm,
//     and a tight budget truncates at the SAME entry index on both arms.
//
// TestSnapshotSingleEntryOverCapStill413 pins the unchanged 413 refusal for a
// single entry larger than the cap. The two BenchmarkSnapshotHTTP100k16MiB*
// functions are the position-balanced arms (shipped-first and
// prototype-first) with the harness's JSON decode outside the timer.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// perfHostileNames are filenames whose encoded form the arithmetic fast path
// must decline (one per escaping class: quote, backslash, newline, tab,
// other control, HTML <&>, non-ASCII, invalid UTF-8). They live under a
// subdirectory whose name sorts BEFORE the generated dNN dirs so a budget
// that truncates mid-fixture has still walked and declined every one of them.
var perfHostileNames = []string{
	`q"uote`,
	`back\slash`,
	"new\nline",
	"tab\there",
	"ctl\x01",
	`html<&>`,
	`ünïcode`,
	"bad\xffutf8",
}

func perfBuildTree(tb testing.TB, n int) string {
	tb.Helper()
	root := tb.TempDir()
	for i := 0; i < n; i++ {
		dir := filepath.Join(root, fmt.Sprintf("d%02d", i%100))
		if i < 100 {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				tb.Fatalf("mkdir: %v", err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%05d.go", i)), []byte("package main\n"), 0o644); err != nil {
			tb.Fatalf("write: %v", err)
		}
	}
	return root
}

// perfBuildTreeWithHostile is perfBuildTree plus one file per escaping class
// under <root>/0_hostile/. It returns the number of hostile entries the walk
// must decline the fast path for.
func perfBuildTreeWithHostile(tb testing.TB, n int) (string, int) {
	tb.Helper()
	root := perfBuildTree(tb, n)
	hostileDir := filepath.Join(root, "0_hostile")
	if err := os.MkdirAll(hostileDir, 0o755); err != nil {
		tb.Fatalf("mkdir hostile: %v", err)
	}
	for _, name := range perfHostileNames {
		if err := os.WriteFile(filepath.Join(hostileDir, name), []byte("package main\n"), 0o644); err != nil {
			tb.Fatalf("write hostile %q: %v", name, err)
		}
	}
	return root, len(perfHostileNames)
}

// legacyMarshalAccounting is the pre-PERF-025 per-entry accounting exactly as
// ops.go shipped it: one json.Marshal per entry, length booked, bytes thrown
// away. Tests bind it to accountEntryLen to run the old arm.
func legacyMarshalAccounting(e snapshotEntry) (int, bool) {
	encoded, err := json.Marshal(e)
	if err != nil {
		return 0, false
	}
	return len(encoded), true
}

type perfSnapResp struct {
	code    int
	count   int
	trunc   bool
	entries []snapshotEntry
	raw     string
}

func perfTakeSnapshot(tb testing.TB, h *Handler) perfSnapResp {
	return perfTakeSnapshotBudget(tb, h, 0)
}

// perfTakeSnapshotBudget drives one production-shape snapshot through the
// real Handler. budget > 0 sets X-Bunker-Max-Bytes; 0 leaves the header off
// (server default).
func perfTakeSnapshotBudget(tb testing.TB, h *Handler, budget int) perfSnapResp {
	tb.Helper()
	req := httptest.NewRequest("POST", "/dav/", strings.NewReader(`{"path":".","depth":"infinity"}`))
	req.Header.Set("X-Bunker-Op", "snapshot")
	if budget > 0 {
		req.Header.Set("X-Bunker-Max-Bytes", strconv.Itoa(budget))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		tb.Fatalf("snapshot -> %d %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Truncated bool            `json:"truncated"`
		Result    json.RawMessage `json:"result"`
	}
	body := rec.Body.Bytes()
	if err := json.Unmarshal(body, &env); err != nil {
		tb.Fatalf("envelope: %v", err)
	}
	var res struct {
		Count   int             `json:"count"`
		Entries []snapshotEntry `json:"entries"`
	}
	if err := json.Unmarshal(env.Result, &res); err != nil {
		tb.Fatalf("result: %v", err)
	}
	return perfSnapResp{code: rec.Code, count: res.Count, trunc: env.Truncated, entries: res.Entries, raw: string(body)}
}

// TestProtoEncodedLenIsExact is the arithmetic gate: wherever the fast path
// claims an answer, it must equal len(json.Marshal(e)) byte for byte; wherever
// a field is hostile, it must decline.
func TestProtoEncodedLenIsExact(t *testing.T) {
	cases := []snapshotEntry{
		{Path: "d00/f00000.go", Type: "file", Size: 13, MtimeUnixMS: 1764555555123, Mode: "0644"},
		{Path: "", Type: "dir", Size: 0, MtimeUnixMS: 0, Mode: "0755"},
		{Path: "a/b", Type: "file", Size: -1, MtimeUnixMS: -5, Mode: "0600", Hash: "sha256:abc"},
		{Path: "link", Type: "symlink", Size: 3, MtimeUnixMS: 1, Mode: "0777", LinkTarget: "../x"},
		{Path: "big", Type: "file", Size: 1 << 62, MtimeUnixMS: 1<<62 - 1, Mode: "0644"},
	}
	for i, e := range cases {
		want, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("case %d marshal: %v", i, err)
		}
		got, ok := protoEncodedLen(e)
		if !ok {
			t.Fatalf("case %d (%+v): fast path declined a plain entry", i, e)
		}
		if got != len(want) {
			t.Fatalf("case %d: encodedLen=%d want %d (%s)", i, got, len(want), want)
		}
	}

	hostile := []snapshotEntry{
		{Path: `q"uote`, Type: "file", Mode: "0644"},
		{Path: `back\slash`, Type: "file", Mode: "0644"},
		{Path: "new\nline", Type: "file", Mode: "0644"},
		{Path: "tab\there", Type: "file", Mode: "0644"},
		{Path: "ctl\x01", Type: "file", Mode: "0644"},
		{Path: "html<&>", Type: "file", Mode: "0644"},
		{Path: "ünïcode", Type: "file", Mode: "0644"},
		{Path: "bad\xffutf8", Type: "file", Mode: "0644"},
		{Path: "ok", Type: "file", Mode: "0644", LinkTarget: "a&b"},
	}
	for i, e := range hostile {
		if _, ok := protoEncodedLen(e); ok {
			t.Fatalf("hostile case %d (%q): fast path must decline", i, e.Path)
		}
	}
}

// protoWalkAccount books the budget with the shipped (new) accounting shape.
func protoWalkAccount(root string) int {
	used := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		r, err2 := filepath.Rel(root, p)
		if err2 != nil {
			return nil
		}
		e := snapshotEntry{
			Path:        filepath.ToSlash(r),
			Type:        entryTypeOf(fi),
			Size:        fi.Size(),
			MtimeUnixMS: fi.ModTime().UnixNano() / 1e6,
			Mode:        fmt.Sprintf("%04o", fi.Mode().Perm()),
		}
		if n, ok := protoEncodedLen(e); ok {
			used += n + 2
			return nil
		}
		buf, err3 := json.Marshal(e)
		if err3 != nil {
			return nil
		}
		used += len(buf) + 2
		return nil
	})
	return used
}

// ctlWalkAccount books the budget exactly as ops.go shipped it before PERF-025.
func ctlWalkAccount(root string) int {
	used := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		r, err2 := filepath.Rel(root, p)
		if err2 != nil {
			return nil
		}
		e := snapshotEntry{
			Path:        filepath.ToSlash(r),
			Type:        entryTypeOf(fi),
			Size:        fi.Size(),
			MtimeUnixMS: fi.ModTime().UnixNano() / 1e6,
			Mode:        fmt.Sprintf("%04o", fi.Mode().Perm()),
		}
		buf, err3 := json.Marshal(e)
		if err3 != nil {
			return nil
		}
		used += len(buf) + 2
		return nil
	})
	return used
}

// TestProtoBudgetAccountingIdentical is the wire-shape gate: both accounting
// shapes must book the SAME number of bytes for the same tree, on a clean
// fixture and on one carrying every escaping class.
func TestProtoBudgetAccountingIdentical(t *testing.T) {
	root := perfBuildTree(t, 2000)
	if ctl, proto := ctlWalkAccount(root), protoWalkAccount(root); ctl != proto {
		t.Fatalf("budget bytes differ: shipped=%d prototype=%d", ctl, proto)
	}
	hroot, hostile := perfBuildTreeWithHostile(t, 200)
	if ctl, proto := ctlWalkAccount(hroot), protoWalkAccount(hroot); ctl != proto {
		t.Fatalf("hostile tree budget bytes differ (%d hostile entries): shipped=%d prototype=%d", hostile, ctl, proto)
	}
}

// TestProtoEndToEndSnapshotIdentical is the HTTP-boundary gate: both
// accounting shapes must produce the SAME count, the same truncation flag and
// the same entry list for the same tree, with X-Bunker-Max-Bytes set — once at
// the fsclient's 16 MiB default (no truncation) and once at a tight budget
// that forces truncation mid-fixture, proving the SAME entry index truncates.
// The hostile-named fixture entries must take the fallback arm.
func TestProtoEndToEndSnapshotIdentical(t *testing.T) {
	const n = 10000
	root, hostile := perfBuildTreeWithHostile(t, n)
	h, err := New(Config{Root: root, Build: "bench"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	shipped := accountEntryLen
	defer func() { accountEntryLen = shipped }()

	// 16 MiB = the fsclient default budget (client.go), untruncated shape.
	// 400 KiB books roughly half the fixture, so truncation lands mid-walk.
	for _, budget := range []int{16 << 20, 400 * 1024} {
		accountEntryLen = legacyMarshalAccounting
		ctl := perfTakeSnapshotBudget(t, h, budget)

		fallbacks := 0
		accountEntryLen = func(e snapshotEntry) (int, bool) {
			if nn, ok := protoEncodedLen(e); ok {
				return nn, true
			}
			fallbacks++
			return shipped(e)
		}
		proto := perfTakeSnapshotBudget(t, h, budget)
		accountEntryLen = shipped

		if ctl.count != proto.count {
			t.Fatalf("budget %d: count differs: shipped=%d prototype=%d", budget, ctl.count, proto.count)
		}
		if ctl.trunc != proto.trunc {
			t.Fatalf("budget %d: truncated flag differs: shipped=%v prototype=%v", budget, ctl.trunc, proto.trunc)
		}
		if ctl.count == 0 {
			t.Fatalf("budget %d: empty snapshot — fixture did not exercise the path", budget)
		}
		if len(ctl.raw) == 0 || len(proto.raw) == 0 {
			t.Fatalf("budget %d: empty envelope body", budget)
		}
		bctl, _ := json.Marshal(ctl.entries)
		bproto, _ := json.Marshal(proto.entries)
		if string(bctl) != string(bproto) {
			t.Fatalf("budget %d: entry lists differ (shipped %d bytes, prototype %d bytes)", budget, len(bctl), len(bproto))
		}
		// The hostile entries walked before any truncation point (0_hostile
		// sorts first), so BOTH budgets must have declined exactly once per
		// hostile name — the fallback arm is real, not dead code.
		if fallbacks != hostile {
			t.Fatalf("budget %d: fallback arm taken %d times, want %d", budget, fallbacks, hostile)
		}
		t.Logf("PERF-E2E gate: budget=%d entries=%d truncated=%v envelope_bytes=%d fallbacks=%d identical on both arms",
			budget, ctl.count, ctl.trunc, len(ctl.raw), fallbacks)
	}
}

// TestSnapshotSingleEntryOverCapStill413 pins the unchanged refusal: a cap
// below one entry's encoded length still answers 413 result_too_large with an
// empty entry list, on BOTH accounting arms.
func TestSnapshotSingleEntryOverCapStill413(t *testing.T) {
	root := perfBuildTree(t, 50)
	h, err := New(Config{Root: root, Build: "bench"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	shipped := accountEntryLen
	defer func() { accountEntryLen = shipped }()

	arms := map[string]func(snapshotEntry) (int, bool){
		"legacy_marshal_accounting": legacyMarshalAccounting,
		"encoded_len_accounting":    shipped,
	}
	for name, arm := range arms {
		accountEntryLen = arm
		req := httptest.NewRequest("POST", "/dav/", strings.NewReader(`{"path":".","depth":"infinity"}`))
		req.Header.Set("X-Bunker-Op", "snapshot")
		req.Header.Set("X-Bunker-Max-Bytes", "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 413 {
			t.Fatalf("%s: snapshot -> %d, want 413 (body %s)", name, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-Bunker-Verdict"); got != string(VerdictResultTooLarge) {
			t.Fatalf("%s: verdict header %q, want %q", name, got, VerdictResultTooLarge)
		}
		var env struct {
			OK      bool `json:"ok"`
			Trunc   bool `json:"truncated"`
			Result  any  `json:"result"`
			Error   *struct {
				Detail string `json:"detail"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: envelope: %v", name, err)
		}
		if env.OK || env.Trunc || env.Result != nil {
			t.Fatalf("%s: 413 envelope shape wrong: ok=%v truncated=%v result=%v", name, env.OK, env.Trunc, env.Result)
		}
		if env.Error == nil || env.Error.Detail != "a single snapshot entry exceeds the result cap; raise X-Bunker-Max-Bytes" {
			t.Fatalf("%s: 413 detail wrong: %+v", name, env.Error)
		}
	}
}

func perfRawSnapshot(tb testing.TB, h *Handler, budget int) int {
	tb.Helper()
	req := httptest.NewRequest("POST", "/dav/", strings.NewReader(`{"path":".","depth":"infinity"}`))
	req.Header.Set("X-Bunker-Op", "snapshot")
	req.Header.Set("X-Bunker-Max-Bytes", strconv.Itoa(budget))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.Len() == 0 {
		tb.Fatalf("snapshot -> %d len=%d", rec.Code, rec.Body.Len())
	}
	return rec.Body.Len()
}

// BenchmarkSnapshotHTTP100k16MiB measures the whole-tree snapshot at the
// fsclient's own default budget (16 MiB), where the throwaway per-entry
// marshal was booked once per entry of the WHOLE tree.
// BenchmarkSnapshotHTTP100k16MiBRaw is the two arms with the harness's own
// JSON decode REMOVED from the timer (the decode costs ~1 s at this scale and
// would mask a per-entry delta). It measures the handler + envelope marshal +
// response write only, which is what the server contributes.
func BenchmarkSnapshotHTTP100k16MiBRaw(b *testing.B) {
	const budget = 16 << 20
	root := perfBuildTree(b, 100000)
	h, err := New(Config{Root: root, Build: "bench"})
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	shipped := accountEntryLen
	defer func() { accountEntryLen = shipped }()

	// Warm the page cache and prove the scale OUTSIDE the timer: the decoded
	// warm call pins the >=100,000-entry contract this benchmark measures.
	accountEntryLen = shipped
	warm := perfTakeSnapshotBudget(b, h, budget)
	if warm.count < 100000 {
		b.Fatalf("warm snapshot booked %d entries — fixture/budget mismatch", warm.count)
	}
	b.Logf("PERF-RAW: body_bytes=%d entries=%d budget=%d", len(warm.raw), warm.count, budget)

	b.Run("shipped_marshal_accounting", func(b *testing.B) {
		accountEntryLen = legacyMarshalAccounting
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if perfRawSnapshot(b, h, budget) == 0 {
				b.Fatalf("empty body")
			}
		}
	})
	b.Run("prototype_encoded_len_accounting", func(b *testing.B) {
		accountEntryLen = shipped
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if perfRawSnapshot(b, h, budget) == 0 {
				b.Fatalf("empty body")
			}
		}
	})
}

// BenchmarkSnapshotHTTP100k16MiBRawRev is the same measurement with the arms
// position-reversed (prototype first), so arm order cannot own the delta.
func BenchmarkSnapshotHTTP100k16MiBRawRev(b *testing.B) {
	const budget = 16 << 20
	root := perfBuildTree(b, 100000)
	h, err := New(Config{Root: root, Build: "bench"})
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	shipped := accountEntryLen
	defer func() { accountEntryLen = shipped }()

	accountEntryLen = shipped
	warm := perfTakeSnapshotBudget(b, h, budget)
	if warm.count < 100000 {
		b.Fatalf("warm snapshot booked %d entries — fixture/budget mismatch", warm.count)
	}
	b.Logf("PERF-RAWREV: body_bytes=%d entries=%d budget=%d", len(warm.raw), warm.count, budget)

	b.Run("prototype_encoded_len_accounting", func(b *testing.B) {
		accountEntryLen = shipped
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if perfRawSnapshot(b, h, budget) == 0 {
				b.Fatalf("empty body")
			}
		}
	})
	b.Run("shipped_marshal_accounting", func(b *testing.B) {
		accountEntryLen = legacyMarshalAccounting
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if perfRawSnapshot(b, h, budget) == 0 {
				b.Fatalf("empty body")
			}
		}
	})
}

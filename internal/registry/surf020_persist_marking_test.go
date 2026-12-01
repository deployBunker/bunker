package registry

import (
	"path/filepath"
	"testing"
)

// TestPersistMarkingSurvivesReplayAndCompact is the SURF-020 durability arm:
// the no-expiry marking must ride the durable record so a persist-marked box
// stays out of the TTL reaper after a daemon restart (replay) and after the
// registry log is compacted. It also pins the control direction: an unmarked
// record must never come back marked.
func TestPersistMarkingSurvivesReplayAndCompact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.jsonl")
	s := testStore(t, Options{Path: path})

	marked := spawnRecord("persist-marked")
	marked.Persistent = true
	if err := s.AppendSpawn(marked); err != nil {
		t.Fatalf("AppendSpawn(marked): %v", err)
	}
	if err := s.AppendSpawn(spawnRecord("plain")); err != nil {
		t.Fatalf("AppendSpawn(plain): %v", err)
	}

	if got := s.Get("persist-marked"); got == nil || !got.Persistent {
		t.Fatalf("live record dropped the persist marking: %+v", got)
	}
	if got := s.Get("plain"); got == nil || got.Persistent {
		t.Fatalf("unmarked record came back marked: %+v", got)
	}

	// Compaction rewrites the log; the marking must survive it.
	if _, err := s.Compact(); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if got := s.Get("persist-marked"); got == nil || !got.Persistent {
		t.Fatalf("compact dropped the persist marking: %+v", got)
	}

	// A fresh Store replaying the same file (a daemon restart) must restore
	// the marking — that is what keeps the box out of the reaper.
	replay := testStore(t, Options{Path: path})
	if got := replay.Get("persist-marked"); got == nil || !got.Persistent {
		t.Fatalf("replay dropped the persist marking: %+v", got)
	}
	if got := replay.Get("plain"); got == nil || got.Persistent {
		t.Fatalf("replay fabricated a persist marking on an unmarked record: %+v", got)
	}
}

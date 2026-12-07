package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// DF-BUNKER-125: the single-file transfer budget must scale with the bytes
// the transfer moves, keep the historic floor for unknown sizes, and stay
// capped. Table-driven, hermetic.
func TestSingleFileCopyBudget(t *testing.T) {
	tests := []struct {
		name string
		size int64
		want time.Duration
	}{
		{"zero keeps the floor", 0, copyChildBudget},
		{"negative keeps the floor", -1, copyChildBudget},
		{"one byte rounds up to one MB", 1, copyChildBudget + singleFilePerMBBudget},
		{"exactly one MB", 1 << 20, copyChildBudget + singleFilePerMBBudget},
		{"one MB over the boundary rounds up", 1<<20 + 1, copyChildBudget + 2*singleFilePerMBBudget},
		{"30MB — the row's measured truncation size", 30_000_000, copyChildBudget + 29*singleFilePerMBBudget},
		{"512MB scales uncapped", 512 << 20, copyChildBudget + 512*singleFilePerMBBudget},
		{"1GB hits the 30m cap", 1 << 30, maxSingleFileCopyBudget},
		{"pathological size hits the cap", 1 << 40, maxSingleFileCopyBudget},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := singleFileCopyBudget(tt.size)
			if got != tt.want {
				t.Errorf("singleFileCopyBudget(%d) = %s, want %s", tt.size, got, tt.want)
			}
			if got < copyChildBudget {
				t.Errorf("singleFileCopyBudget(%d) = %s is below the copyChildBudget floor %s", tt.size, got, copyChildBudget)
			}
		})
	}
}

// The budget must never shrink as the file grows, and must never exceed the
// cap (a wedged transfer still terminates).
func TestSingleFileCopyBudgetMonotonicAndCapped(t *testing.T) {
	prev := time.Duration(0)
	for size := int64(0); size <= 10<<30; size += 64 << 20 {
		got := singleFileCopyBudget(size)
		if got < prev {
			t.Fatalf("singleFileCopyBudget(%d) = %s shrank below the previous step %s", size, got, prev)
		}
		prev = got
	}
	if prev > maxSingleFileCopyBudget {
		t.Fatalf("budget %s exceeds the cap %s", prev, maxSingleFileCopyBudget)
	}
}

// The row's measured failure: a 30MB cp (30,000,000 bytes) died at 33s under
// the flat 30s budget. The budget for that exact size must exceed the floor.
func TestSingleFileCopyBudgetCoversMeasuredCase(t *testing.T) {
	got := singleFileCopyBudget(30_000_000)
	if got <= copyChildBudget {
		t.Fatalf("budget for the measured 30MB case = %s, want strictly above the flat %s floor", got, copyChildBudget)
	}
}

func TestParseRemoteSize(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want int64
	}{
		{"plain integer", "4096\n", 4096},
		{"integer with spaces", "  8192  \n", 8192},
		{"empty output", "", 0},
		{"banner garbage", "Linux bunker 6.1.0\n", 0},
		{"negative", "-5\n", 0},
		{"two numbers", "123 456\n", 0},
		{"non-numeric", "abc\n", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseRemoteSize(tt.out); got != tt.want {
				t.Errorf("parseRemoteSize(%q) = %d, want %d", tt.out, got, tt.want)
			}
		})
	}
}

func TestReportPullFailureStateReportsLandedBytes(t *testing.T) {
	var buf bytes.Buffer
	reportPullFailureState(&buf, "/tmp/pulled.bin", 30_000_000, 27_156_480, nil)
	out := buf.String()
	if !strings.Contains(out, "27156480 of 30000000 bytes landed") {
		t.Errorf("report missing landed-vs-total figures: %q", out)
	}
	if !strings.Contains(out, "scp failed") {
		t.Errorf("report must carry the scp failed prefix: %q", out)
	}
}

func TestReportPullFailureStateUnmeasurableDestination(t *testing.T) {
	var buf bytes.Buffer
	reportPullFailureState(&buf, "/nonexistent/pulled.bin", 30_000_000, 0, errors.New("stat failed"))
	out := buf.String()
	if !strings.Contains(out, "landed size could not be measured") || !strings.Contains(out, "30000000") {
		t.Errorf("report must name the expected size and the measurement failure: %q", out)
	}
}

// With expected=0 (probe could not answer) and no measurement, the report
// must NOT fabricate a landed-vs-total claim.
func TestReportPullFailureStateUnknownSourceSize(t *testing.T) {
	var buf bytes.Buffer
	reportPullFailureState(&buf, "/nonexistent/pulled.bin", 0, 0, errors.New("stat failed"))
	out := buf.String()
	if !strings.Contains(out, "could not be measured") {
		t.Errorf("unmeasurable destination must be reported honestly: %q", out)
	}
	if strings.Contains(out, "bytes landed, destination may be incomplete") {
		t.Errorf("report fabricated a landed figure with no measurement: %q", out)
	}
}

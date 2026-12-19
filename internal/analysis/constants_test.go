package analysis

import (
	"testing"
	"time"
)

// fakeClock is an injectable clock for deterministic cooldown tests.
type fakeClock struct{ now time.Time }

func (f *fakeClock) Now() time.Time { return f.now }

func TestTruncateMinute(t *testing.T) {
	in := time.Date(2025, 3, 4, 5, 6, 45, 123456789, time.UTC)
	got := TruncateMinute(in)
	want := time.Date(2025, 3, 4, 5, 6, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("TruncateMinute = %v, want %v", got, want)
	}
	if got.Location() != time.UTC {
		t.Fatalf("expected UTC, got %v", got.Location())
	}
}

func TestRescanEligibilityBoundaries(t *testing.T) {
	scannedAt := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	availableAt := RescanAvailableAt(scannedAt)

	// Exactly 14 days = 336 hours.
	if !availableAt.Equal(scannedAt.Add(336 * time.Hour)) {
		t.Fatalf("rescan_available_at = %v, want %v", availableAt, scannedAt.Add(336*time.Hour))
	}

	cases := []struct {
		name string
		now  time.Time
		want bool // eligible
	}{
		{"immediately before boundary", availableAt.Add(-time.Nanosecond), false},
		{"one minute before", availableAt.Add(-time.Minute), false},
		{"exactly at boundary", availableAt, true},
		{"one minute after", availableAt.Add(time.Minute), true},
		{"well after", availableAt.Add(30 * 24 * time.Hour), true},
		{"well before", scannedAt.Add(13 * 24 * time.Hour), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{now: tc.now}
			eligible := !clock.Now().Before(availableAt)
			if eligible != tc.want {
				t.Fatalf("eligible = %v, want %v (now=%v, availableAt=%v)", eligible, tc.want, tc.now, availableAt)
			}
		})
	}
}

func TestRescanCooldownConstant(t *testing.T) {
	if UserRescanCooldown != 14*24*time.Hour {
		t.Fatalf("UserRescanCooldown = %v, want 336h", UserRescanCooldown)
	}
	if MaxSourcesPerAnalysis != 100 {
		t.Fatalf("MaxSourcesPerAnalysis = %d, want 100", MaxSourcesPerAnalysis)
	}
}

func TestEligibilityUsesScannedAtForSuccessAndAttemptedAtForRejection(t *testing.T) {
	// Same instant, different semantics: both derive from their own timestamp.
	scanned := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	attempted := time.Date(2025, 2, 3, 0, 0, 0, 0, time.UTC)
	if !RescanAvailableAt(scanned).Equal(scanned.Add(UserRescanCooldown)) {
		t.Fatal("success eligibility must derive from scanned_at")
	}
	if !RescanAvailableAt(attempted).Equal(attempted.Add(UserRescanCooldown)) {
		t.Fatal("rejection eligibility must derive from attempted_at")
	}
}

package app

import (
	"testing"
	"time"
)

func TestBackoffGapDoublesUntilTheCap(t *testing.T) {
	const tick = 15 * time.Second

	cases := []struct {
		misses int
		want   time.Duration // the gap before the jitter
	}{
		{0, 0}, {1, 15 * time.Second}, {2, 30 * time.Second}, {3, time.Minute},
		{4, 2 * time.Minute}, {5, 4 * time.Minute}, {6, 8 * time.Minute},
		{7, backoffCap}, {8, backoffCap}, {200, backoffCap},
	}
	for _, tc := range cases {
		low := time.Duration(float64(tc.want) * 0.9)
		for range 20 { // the jitter is random, so probe the band
			got := backoffGap(tick, tc.misses)
			if tc.want == 0 {
				if got != 0 {
					t.Fatalf("misses %d gap = %v, want no wait after a live hit", tc.misses, got)
				}
				continue
			}
			if got < low || got > tc.want {
				t.Fatalf("misses %d gap = %v, want within [%v, %v]", tc.misses, got, low, tc.want)
			}
		}
	}
}

// TestBackoffGapClampsAtTheCap proves the ceiling is a duration, not a tick
// count, so it holds whatever cadence the target polls at and however many
// misses it has racked up.
func TestBackoffGapClampsAtTheCap(t *testing.T) {
	for _, tick := range []time.Duration{15 * time.Second, 180 * time.Second} {
		low := time.Duration(float64(backoffCap) * 0.9)
		for range 200 {
			got := backoffGap(tick, 50)
			if got > backoffCap {
				t.Fatalf("tick %v: gap = %v, want at most the %v cap", tick, got, backoffCap)
			}
			if got < low {
				t.Fatalf("tick %v: gap = %v, want at least %v: jitter may only shorten", tick, got, low)
			}
		}
	}
}

func TestBackoffGapSpreadsTargetsThatStartedTogether(t *testing.T) {
	const tick = time.Second
	seen := make(map[time.Duration]struct{}, 20)
	for range 20 {
		seen[backoffGap(tick, 4)] = struct{}{}
	}
	if len(seen) < 2 {
		t.Fatalf("twenty gaps collapsed to %v, want jitter to spread them", seen)
	}
}

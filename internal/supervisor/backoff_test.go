package supervisor

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	const s = time.Second
	tests := []struct {
		name             string
		prev, ran        time.Duration
		base, limit      time.Duration
		jitter           float64
		wantStep, wantWt time.Duration
	}{
		{"first uses default delay", 0, 0, 0, 0, 0.5, s, s},
		{"first uses base", 0, 0, 3 * s, 0, 0.5, 3 * s, 3 * s},
		{"doubles", s, 0, 0, 0, 0.5, 2 * s, 2 * s},
		{"doubles again", 16 * s, 29 * s, 0, 0, 0.5, 32 * s, 32 * s},
		{"capped by default", 32 * s, 0, 0, 0, 0.5, time.Minute, time.Minute},
		{"stays capped", time.Minute, 0, 0, 0, 0.5, time.Minute, time.Minute},
		{"custom cap", 4 * s, 0, s, 5 * s, 0.5, 5 * s, 5 * s},
		{"cap below base", 0, 0, 10 * s, 5 * s, 0.5, 10 * s, 10 * s},
		{"stable run resets", 32 * s, stableRun, 0, 0, 0.5, s, s},
		{"stable run resets to base", time.Minute, time.Hour, 2 * s, 0, 0.5, 2 * s, 2 * s},
		{"jitter low bound", 0, 0, 10 * s, 0, 0, 10 * s, 8 * s},
		{"jitter below range is clamped", 0, 0, 10 * s, 0, -1, 10 * s, 8 * s},
		{"jitter above range is clamped", 0, 0, 10 * s, 0, 7, 10 * s, 12 * s},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			step, wait := backoff(tt.prev, tt.ran, tt.base, tt.limit, tt.jitter)
			if step != tt.wantStep || wait != tt.wantWt {
				t.Errorf("backoff = %v, %v; want %v, %v", step, wait, tt.wantStep, tt.wantWt)
			}
		})
	}
}

func TestBackoffJitterBounds(t *testing.T) {
	for _, step := range []time.Duration{time.Millisecond, time.Second, 7 * time.Second, time.Minute} {
		for i := range 1000 {
			j := float64(i) / 1000
			_, wait := backoff(step/2, 0, time.Millisecond, time.Hour, j)
			lo, hi := step*8/10, step*12/10
			if wait < lo || wait >= hi {
				t.Fatalf("step %v jitter %v: wait %v outside [%v, %v)", step, j, wait, lo, hi)
			}
		}
	}
}

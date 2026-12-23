package supervisor

import "time"

const (
	defaultDelay    = time.Second
	defaultMaxDelay = time.Minute
	// stableRun is how long a run must last for the next restart to wait only
	// the first backoff step again.
	stableRun = 30 * time.Second
)

// backoff returns the backoff step for the next restart and the jittered wait
// derived from it. prev is the previous step, 0 if there was none since the
// last reset; ran is how long the run that just ended lasted; jitter is in
// [0,1) and scales the wait by a factor in [0.8, 1.2).
func backoff(prev, ran, base, limit time.Duration, jitter float64) (step, wait time.Duration) {
	if base <= 0 {
		base = defaultDelay
	}
	if limit <= 0 {
		limit = defaultMaxDelay
	}
	limit = max(limit, base)
	switch {
	case prev <= 0 || ran >= stableRun:
		step = base
	case prev >= limit/2:
		step = limit
	default:
		step = prev * 2
	}
	jitter = min(max(jitter, 0), 1)
	return step, time.Duration(float64(step) * (0.8 + 0.4*jitter))
}

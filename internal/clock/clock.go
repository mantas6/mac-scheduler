// Package clock separates wall-clock time, which jumps on sleep and clock
// changes, from monotonic time, which does not advance while the system
// sleeps, and offers a fake for tests.
package clock

import "time"

// Clock is the source of time for the scheduler.
type Clock interface {
	// Now returns the wall-clock time without a monotonic reading.
	Now() time.Time
	// Mono returns monotonic time since process start. It does not advance
	// while the system sleeps.
	Mono() time.Duration
	// After returns a channel that receives the wall-clock time once d of
	// monotonic time has passed.
	After(d time.Duration) <-chan time.Time
}

var processStart = time.Now()

type system struct{}

// Real returns the system clock.
func Real() Clock { return system{} }

func (system) Now() time.Time { return time.Now().Round(0) }

func (system) Mono() time.Duration { return time.Since(processStart) }

func (system) After(d time.Duration) <-chan time.Time {
	// time.After would deliver a value carrying a monotonic reading.
	ch := make(chan time.Time, 1)
	time.AfterFunc(d, func() { ch <- time.Now().Round(0) })
	return ch
}

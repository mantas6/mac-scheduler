package clock

import (
	"sync"
	"time"
)

// Fake is a manually driven Clock for tests. It is safe for concurrent use.
type Fake struct {
	mu      sync.Mutex
	wall    time.Time
	mono    time.Duration
	waiters []waiter
}

type waiter struct {
	due time.Duration
	ch  chan time.Time
}

var _ Clock = (*Fake)(nil)

// NewFake returns a Fake whose wall clock reads start and whose monotonic
// clock reads zero.
func NewFake(start time.Time) *Fake {
	return &Fake{wall: start.Round(0)}
}

// Now returns the fake wall-clock time.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wall
}

// Mono returns the fake monotonic time.
func (f *Fake) Mono() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mono
}

// After returns a channel that receives the wall-clock time once Advance has
// moved monotonic time forward by d. If d <= 0 the channel is ready at once.
func (f *Fake) After(d time.Duration) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- f.wall
		return ch
	}
	f.waiters = append(f.waiters, waiter{due: f.mono + d, ch: ch})
	return ch
}

// Advance moves wall and monotonic time forward by d and fires every After
// channel that has come due. It panics if d is negative.
func (f *Fake) Advance(d time.Duration) {
	if d < 0 {
		panic("clock: Fake.Advance with negative duration")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wall = f.wall.Add(d)
	f.mono += d
	pending := f.waiters[:0]
	for _, w := range f.waiters {
		if w.due > f.mono {
			pending = append(pending, w)
			continue
		}
		// Report the wall time at the moment the timer came due, as a real
		// timer would, rather than the end of the advance.
		w.ch <- f.wall.Add(w.due - f.mono)
	}
	clear(f.waiters[len(pending):])
	f.waiters = pending
}

// Suspend moves the wall clock forward by d without moving monotonic time,
// as system sleep does; no After channel fires. It panics if d is negative.
func (f *Fake) Suspend(d time.Duration) {
	if d < 0 {
		panic("clock: Fake.Suspend with negative duration")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wall = f.wall.Add(d)
}

// Step moves the wall clock by d, which may be negative, without moving
// monotonic time, as a manual or NTP clock change does.
func (f *Fake) Step(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wall = f.wall.Add(d)
}

// Waiters returns the number of After channels that have not fired yet.
func (f *Fake) Waiters() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.waiters)
}

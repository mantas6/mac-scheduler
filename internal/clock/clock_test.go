package clock

import (
	"strings"
	"sync"
	"testing"
	"time"
)

var start = time.Date(2026, 3, 29, 2, 0, 0, 0, time.UTC)

func hasMonotonic(t time.Time) bool {
	return strings.Contains(t.String(), "m=")
}

func ready(ch <-chan time.Time) (time.Time, bool) {
	select {
	case v := <-ch:
		return v, true
	default:
		return time.Time{}, false
	}
}

func TestRealNowHasNoMonotonic(t *testing.T) {
	if now := Real().Now(); hasMonotonic(now) {
		t.Fatalf("Now() = %s carries a monotonic reading", now)
	}
}

func TestRealMonoAdvances(t *testing.T) {
	c := Real()
	a := c.Mono()
	time.Sleep(10 * time.Millisecond)
	if b := c.Mono(); b-a < 10*time.Millisecond {
		t.Fatalf("Mono advanced %s over a 10ms sleep", b-a)
	}
}

func TestRealAfter(t *testing.T) {
	c := Real()
	begin := c.Mono()
	select {
	case v := <-c.After(20 * time.Millisecond):
		if elapsed := c.Mono() - begin; elapsed < 20*time.Millisecond {
			t.Errorf("fired after %s, want at least 20ms", elapsed)
		}
		if hasMonotonic(v) {
			t.Errorf("delivered %s with a monotonic reading", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("After(20ms) did not fire")
	}
	select {
	case <-c.After(0):
	case <-time.After(5 * time.Second):
		t.Fatal("After(0) did not fire")
	}
}

func TestFakeNew(t *testing.T) {
	f := NewFake(time.Now())
	if hasMonotonic(f.Now()) {
		t.Errorf("Now() = %s carries a monotonic reading", f.Now())
	}
	if f.Mono() != 0 {
		t.Errorf("Mono() = %s, want 0", f.Mono())
	}
	if f.Waiters() != 0 {
		t.Errorf("Waiters() = %d, want 0", f.Waiters())
	}
}

func TestFakeAdvance(t *testing.T) {
	f := NewFake(start)
	ch := f.After(time.Minute)
	if f.Waiters() != 1 {
		t.Fatalf("Waiters() = %d, want 1", f.Waiters())
	}

	f.Advance(59 * time.Second)
	if _, ok := ready(ch); ok {
		t.Fatal("fired before it was due")
	}
	if got, want := f.Now(), start.Add(59*time.Second); !got.Equal(want) {
		t.Errorf("Now() = %s, want %s", got, want)
	}
	if got := f.Mono(); got != 59*time.Second {
		t.Errorf("Mono() = %s, want 59s", got)
	}

	f.Advance(time.Hour)
	v, ok := ready(ch)
	if !ok {
		t.Fatal("did not fire once due")
	}
	if want := start.Add(time.Minute); !v.Equal(want) {
		t.Errorf("delivered %s, want the wall time when it came due, %s", v, want)
	}
	if f.Waiters() != 0 {
		t.Errorf("Waiters() = %d after firing, want 0", f.Waiters())
	}
}

func TestFakeAdvanceFiresOnlyDueChannels(t *testing.T) {
	f := NewFake(start)
	short := f.After(time.Second)
	long := f.After(time.Hour)
	exact := f.After(10 * time.Second)

	f.Advance(10 * time.Second)
	if _, ok := ready(short); !ok {
		t.Error("1s channel did not fire")
	}
	if _, ok := ready(exact); !ok {
		t.Error("channel due exactly now did not fire")
	}
	if _, ok := ready(long); ok {
		t.Error("1h channel fired early")
	}
	if f.Waiters() != 1 {
		t.Errorf("Waiters() = %d, want 1", f.Waiters())
	}
}

func TestFakeAfterNonPositive(t *testing.T) {
	f := NewFake(start)
	for _, d := range []time.Duration{0, -time.Second} {
		v, ok := ready(f.After(d))
		if !ok {
			t.Errorf("After(%s) not ready at once", d)
		} else if !v.Equal(start) {
			t.Errorf("After(%s) delivered %s, want %s", d, v, start)
		}
	}
	if f.Waiters() != 0 {
		t.Errorf("Waiters() = %d, want 0", f.Waiters())
	}
}

func TestFakeSuspend(t *testing.T) {
	f := NewFake(start)
	ch := f.After(10 * time.Minute)

	f.Suspend(8 * time.Hour)
	if _, ok := ready(ch); ok {
		t.Fatal("fired during suspend")
	}
	if got, want := f.Now(), start.Add(8*time.Hour); !got.Equal(want) {
		t.Errorf("Now() = %s, want %s", got, want)
	}
	if f.Mono() != 0 {
		t.Errorf("Mono() = %s, want 0", f.Mono())
	}
	if f.Waiters() != 1 {
		t.Errorf("Waiters() = %d, want 1", f.Waiters())
	}

	f.Advance(9 * time.Minute)
	if _, ok := ready(ch); ok {
		t.Fatal("fired before 10m of monotonic time")
	}
	f.Advance(time.Minute)
	v, ok := ready(ch)
	if !ok {
		t.Fatal("did not fire after 10m of monotonic time")
	}
	if want := start.Add(8*time.Hour + 10*time.Minute); !v.Equal(want) {
		t.Errorf("delivered %s, want %s", v, want)
	}
}

func TestFakeStep(t *testing.T) {
	f := NewFake(start)
	ch := f.After(time.Minute)

	f.Step(-time.Hour)
	if got, want := f.Now(), start.Add(-time.Hour); !got.Equal(want) {
		t.Errorf("Now() = %s, want %s", got, want)
	}
	f.Step(2 * time.Hour)
	if got, want := f.Now(), start.Add(time.Hour); !got.Equal(want) {
		t.Errorf("Now() = %s, want %s", got, want)
	}
	if f.Mono() != 0 {
		t.Errorf("Mono() = %s, want 0", f.Mono())
	}
	if _, ok := ready(ch); ok {
		t.Fatal("fired on a wall-clock step")
	}
	f.Advance(time.Minute)
	if _, ok := ready(ch); !ok {
		t.Fatal("did not fire after 1m of monotonic time")
	}
}

func TestFakeNegativePanics(t *testing.T) {
	for name, fn := range map[string]func(*Fake){
		"Advance": func(f *Fake) { f.Advance(-time.Second) },
		"Suspend": func(f *Fake) { f.Suspend(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("did not panic")
				}
			}()
			fn(NewFake(start))
		})
	}
}

func TestFakeAdvanceNeverBlocks(t *testing.T) {
	f := NewFake(start)
	for range 100 {
		f.After(time.Second)
	}
	done := make(chan struct{})
	go func() {
		f.Advance(time.Second)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Advance blocked on unread channels")
	}
}

// TestFakeConcurrent drives a loop like the scheduler's from another
// goroutine, using Waiters to know when the loop is blocked.
func TestFakeConcurrent(t *testing.T) {
	f := NewFake(start)
	const ticks = 50
	var wg sync.WaitGroup
	got := make(chan time.Time, ticks)
	wg.Go(func() {
		for range ticks {
			got <- <-f.After(time.Second)
		}
	})
	for range ticks {
		for f.Waiters() == 0 {
			time.Sleep(time.Millisecond)
		}
		_ = f.Now()
		_ = f.Mono()
		f.Advance(time.Second)
	}
	wg.Wait()
	close(got)
	i := 1
	for v := range got {
		if want := start.Add(time.Duration(i) * time.Second); !v.Equal(want) {
			t.Errorf("tick %d delivered %s, want %s", i, v, want)
		}
		i++
	}
}

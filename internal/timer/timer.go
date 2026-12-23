// Package timer runs commands on cron or interval schedules. It decides from
// the wall clock on every pass, so that runs due while the machine slept or
// was off are noticed on wake, and caught up once for persistent timers.
package timer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mantas6/mac-scheduler/internal/clock"
	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/schedule"
	"github.com/mantas6/mac-scheduler/internal/state"
)

// Spec describes one timer.
type Spec struct {
	Name        string
	Schedule    schedule.Schedule
	Persistent  bool
	RandomDelay time.Duration // uniform in [0, RandomDelay), drawn fresh for each occurrence
	Run         runner.Spec   // Run.Unit is the timer name; Run.Timeout is the job timeout
}

// Status is a snapshot of one timer.
type Status struct {
	Name           string
	Running        bool
	Pid            int
	NextRun        time.Time // the instant the next run is planned for (jitter and catch-up delay included); zero if never
	PendingCatchup bool
	State          state.TimerState
}

// Options configures New.
type Options struct {
	Clock          clock.Clock           // required
	Store          state.Store           // required
	Runner         runner.Runner         // required
	Log            *slog.Logger          // nil means discard
	CatchupDelay   time.Duration         // wait after start or wake before a catch-up run; 0 means none
	CatchupStagger time.Duration         // gap between catch-up runs planned in the same pass
	Rand           func() float64        // [0,1); nil means math/rand/v2
	Zone           func() *time.Location // optional; when its result changes between passes, planned slots are recomputed
	OnChange       func(Status)          // called after a timer's status changes; must not block
}

// Timers schedules and runs a set of timers.
type Timers struct {
	clock    clock.Clock
	runner   runner.Runner
	log      *slog.Logger
	zone     func() *time.Location
	onChange func(Status)
	core     *core // owned by the Run goroutine

	running atomic.Bool
	applied chan struct{}

	mu       sync.Mutex
	specs    []Spec
	newSpecs bool
	status   []Status
}

type finish struct {
	name  string
	runID uint64
	res   runner.Result
}

// New returns Timers with the state loaded from opts.Store. It has no timers
// until Apply is called.
func New(opts Options) (*Timers, error) {
	switch {
	case opts.Clock == nil:
		return nil, errors.New("timer: Options.Clock is required")
	case opts.Store == nil:
		return nil, errors.New("timer: Options.Store is required")
	case opts.Runner == nil:
		return nil, errors.New("timer: Options.Runner is required")
	}
	loaded, err := opts.Store.Load()
	if err != nil {
		return nil, fmt.Errorf("loading timer state: %w", err)
	}
	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	rnd := opts.Rand
	if rnd == nil {
		rnd = rand.Float64
	}
	return &Timers{
		clock:    opts.Clock,
		runner:   opts.Runner,
		log:      log,
		zone:     opts.Zone,
		onChange: opts.OnChange,
		core:     newCore(opts.Store, loaded, log, rnd, opts.CatchupDelay, opts.CatchupStagger),
		applied:  make(chan struct{}, 1),
	}, nil
}

// Apply sets the full list of timers. Stored state of timers not in the list
// is deleted and their runs are stopped. It is safe to call before and during
// Run, and takes effect on the next pass of Run.
func (t *Timers) Apply(specs []Spec) {
	t.mu.Lock()
	t.specs = slices.Clone(specs)
	t.newSpecs = true
	t.mu.Unlock()
	select {
	case t.applied <- struct{}{}:
	default:
	}
}

// Status returns the status of every timer as of the last pass of Run,
// sorted by name.
func (t *Timers) Status() []Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.status)
}

// Run schedules and starts timers until ctx is cancelled. It then stops
// running jobs, waits for them to exit and returns nil.
func (t *Timers) Run(ctx context.Context) error {
	if !t.running.CompareAndSwap(false, true) {
		return errors.New("timer: Run is already active")
	}
	defer t.running.Store(false)

	finished := make(chan finish)
	var zone *time.Location
	if t.zone != nil {
		zone = t.zone()
	}
	lastWall, lastMono := t.clock.Now().Round(0), t.clock.Mono()
	for {
		// Round(0) keeps Sub on the wall clock even for a Clock that leaks
		// a monotonic reading.
		wall, mono := t.clock.Now().Round(0), t.clock.Mono()
		skew := wall.Sub(lastWall) - (mono - lastMono)
		lastWall, lastMono = wall, mono
		switch {
		case skew > skewThreshold:
			t.log.Info("woke from sleep or clock stepped forward", "gap", skew)
		case skew < -skewThreshold:
			t.log.Warn("clock stepped back", "by", -skew)
			t.core.clampAnchors(wall)
		}
		if t.zone != nil {
			if z := t.zone(); z != nil && z != zone {
				t.log.Info("time zone changed", "zone", z.String())
				zone = z
				t.core.recompute()
			}
		}
		if specs, ok := t.takeSpecs(); ok {
			t.core.apply(specs, wall)
		}

		acts, next := t.core.tick(wall)
		for _, a := range acts {
			p, err := t.runner.Start(a.spec)
			t.core.started(a, p, err, wall)
			if err == nil {
				go func() {
					<-p.Done()
					finished <- finish{name: a.name, runID: a.runID, res: p.Result()}
				}()
			}
		}
		t.publish()

		wait := maxWait
		if !next.IsZero() {
			wait = min(max(next.Sub(wall), 0), maxWait)
		}
		select {
		case <-t.clock.After(wait):
		case f := <-finished:
			t.core.finished(f.name, f.runID, f.res, t.clock.Now())
		case <-t.applied:
		case <-ctx.Done():
			t.core.stopAll()
			for t.core.inflight() > 0 {
				f := <-finished
				t.core.finished(f.name, f.runID, f.res, t.clock.Now())
			}
			t.publish()
			return nil
		}
	}
}

func (t *Timers) takeSpecs() ([]Spec, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.newSpecs {
		return nil, false
	}
	specs := t.specs
	t.specs, t.newSpecs = nil, false
	return specs, true
}

func (t *Timers) publish() {
	cur := t.core.status()
	t.mu.Lock()
	prev := t.status
	t.status = cur
	t.mu.Unlock()
	if t.onChange == nil {
		return
	}
	old := make(map[string]Status, len(prev))
	for _, s := range prev {
		old[s.Name] = s
	}
	for _, s := range cur {
		if o, ok := old[s.Name]; !ok || o != s {
			t.onChange(s)
		}
	}
}

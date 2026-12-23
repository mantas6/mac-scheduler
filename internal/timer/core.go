package timer

import (
	"log/slog"
	"slices"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/state"
)

const (
	// grace is how late a run may start and still count as on time; beyond
	// it the occurrence was missed (asleep, powered off or clock stepped).
	grace = 2 * time.Minute
	// maxWait bounds every sleep of the loop: Go timers run on the monotonic
	// clock, which stops during system sleep, so a long timer fires late.
	maxWait = 30 * time.Second
	// skewThreshold is how far wall and monotonic time may drift apart in one
	// pass before the loop treats it as sleep or a clock step.
	skewThreshold = 5 * time.Second
)

const (
	resultSuccess = "success"
	resultFailed  = "failed"
	resultOverlap = "skipped-overlap"
	resultMissed  = "missed"
)

type entry struct {
	spec    Spec
	st      state.TimerState
	slot    time.Time // next nominal occurrence; zero if the schedule has none
	fireAt  time.Time // when the next run is planned; zero if never
	pending bool      // fireAt is a catch-up for a missed occurrence
	runID   uint64    // run in flight, 0 if none
	pid     int
}

// action asks the loop to start a run.
type action struct {
	name  string
	runID uint64
	spec  runner.Spec
}

// core is the timer state machine. It is driven with explicit times, has no
// goroutines, and its only I/O is Store.Save.
type core struct {
	store          state.Store
	log            *slog.Logger
	rand           func() float64
	catchupDelay   time.Duration
	catchupStagger time.Duration

	loaded  map[string]state.TimerState // stored state, consumed by the first apply
	timers  map[string]*entry
	names   []string // sorted keys of timers
	procs   map[uint64]runner.Process
	lastRun uint64
	dirty   bool
}

func newCore(store state.Store, loaded map[string]state.TimerState, log *slog.Logger, rnd func() float64, delay, stagger time.Duration) *core {
	return &core{
		store:          store,
		log:            log,
		rand:           rnd,
		catchupDelay:   delay,
		catchupStagger: stagger,
		loaded:         loaded,
		timers:         map[string]*entry{},
		procs:          map[uint64]runner.Process{},
	}
}

func (c *core) apply(specs []Spec, now time.Time) {
	now = now.Round(0)
	want := make(map[string]Spec, len(specs))
	for _, s := range specs {
		want[s.Name] = s
	}

	for name, e := range c.timers {
		if _, ok := want[name]; ok {
			continue
		}
		if p := c.procs[e.runID]; p != nil {
			p.Stop()
		}
		delete(c.timers, name)
		c.dirty = true
		c.log.Info("timer removed", "timer", name)
	}
	for name := range c.loaded {
		if _, ok := want[name]; !ok {
			c.dirty = true
		}
	}

	for name, s := range want {
		sig := s.Schedule.Signature()
		if e, ok := c.timers[name]; ok {
			e.spec = s
			if e.st.Sig != sig {
				c.log.Info("timer schedule changed", "timer", name, "schedule", sig)
				e.st.Sig = sig
				e.st.Anchor = now
				c.plan(e)
				c.dirty = true
			} else if !e.pending {
				// A changed time zone leaves the signature alone but moves
				// the slot.
				c.refresh(e)
			}
			continue
		}

		e := &entry{spec: s}
		st, ok := c.loaded[name]
		switch {
		case !ok || st.Anchor.IsZero():
			st = state.TimerState{Sig: sig, Anchor: now, FirstSeen: now}
			c.dirty = true
		case st.Sig != sig:
			c.log.Info("timer schedule changed", "timer", name, "schedule", sig)
			st.Sig = sig
			st.Anchor = now
			c.dirty = true
		case st.Anchor.After(now.Add(grace)):
			c.log.Warn("stored timer anchor is in the future; clock was moved back", "timer", name, "anchor", st.Anchor)
			st.Anchor = now
			c.dirty = true
		}
		e.st = st
		c.timers[name] = e
		c.plan(e)
	}
	c.loaded = nil

	c.names = c.names[:0]
	for name := range c.timers {
		c.names = append(c.names, name)
	}
	slices.Sort(c.names)
	c.flush()
}

// tick applies every planned run that has come due at now, and returns the
// runs to start and the earliest planned time (zero if none).
func (c *core) tick(now time.Time) ([]action, time.Time) {
	now = now.Round(0)
	var acts []action
	catchups := 0
	for _, name := range c.names {
		e := c.timers[name]
		if e.fireAt.IsZero() || e.fireAt.After(now) {
			continue
		}
		switch {
		case e.pending:
			acts = c.dispatch(e, now, now, acts)
		case now.Sub(e.fireAt) <= grace:
			acts = c.dispatch(e, c.latestSlot(e, now), now, acts)
		case e.spec.Persistent:
			e.pending = true
			e.fireAt = now.Add(c.catchupDelay + time.Duration(catchups)*c.catchupStagger + c.jitter(e))
			catchups++
			c.log.Info("timer missed a run; catching up", "timer", name, "missed", e.slot, "at", e.fireAt)
			if !e.fireAt.After(now) {
				acts = c.dispatch(e, now, now, acts)
			}
		default:
			c.log.Info("timer missed a run; skipping", "timer", name, "missed", e.slot)
			e.st.LastMissed = e.slot
			e.st.LastResult = resultMissed
			e.st.Anchor = now
			c.plan(e)
			c.dirty = true
		}
	}
	// One save covers every dispatch above, and it lands before the loop
	// starts any of them: a crash mid-run cannot repeat an occurrence.
	c.flush()
	return acts, c.next()
}

// latestSlot returns the newest occurrence at or before now, counting from
// e.slot. After a short sleep several occurrences of a frequent timer can lie
// inside the grace period; they collapse into one run instead of a burst.
func (c *core) latestSlot(e *entry, now time.Time) time.Time {
	slot := e.slot
	for {
		next := e.spec.Schedule.Next(slot)
		if next.IsZero() || next.After(now) {
			return slot
		}
		slot = next
	}
}

func (c *core) dispatch(e *entry, anchor, now time.Time, acts []action) []action {
	e.st.Anchor = anchor
	c.dirty = true
	if e.runID != 0 {
		c.log.Warn("timer is still running; skipping this run", "timer", e.spec.Name)
		e.st.LastResult = resultOverlap
		c.plan(e)
		return acts
	}
	e.st.LastStart = now
	c.lastRun++
	e.runID = c.lastRun
	c.plan(e)
	spec := e.spec.Run
	if spec.Unit == "" {
		spec.Unit = e.spec.Name
	}
	return append(acts, action{name: e.spec.Name, runID: e.runID, spec: spec})
}

// started records the outcome of Runner.Start for an action from tick.
func (c *core) started(a action, p runner.Process, err error, now time.Time) {
	now = now.Round(0)
	e := c.timers[a.name]
	if e == nil || e.runID != a.runID {
		if p != nil {
			c.procs[a.runID] = p
			p.Stop()
		}
		return
	}
	if err != nil {
		c.log.Error("timer failed to start", "timer", a.name, "err", err)
		e.runID = 0
		e.st.LastFinish = now
		e.st.LastExit = -1
		e.st.LastResult = resultFailed
		c.dirty = true
		c.flush()
		return
	}
	c.procs[a.runID] = p
	e.pid = p.Pid()
	c.log.Info("timer started", "timer", a.name, "pid", e.pid)
}

func (c *core) finished(name string, runID uint64, res runner.Result, now time.Time) {
	now = now.Round(0)
	delete(c.procs, runID)
	e := c.timers[name]
	if e == nil || e.runID != runID {
		return
	}
	e.runID = 0
	e.pid = 0
	e.st.LastFinish = now
	e.st.LastExit = res.ExitCode
	e.st.LastResult = resultFailed
	if res.Success() {
		e.st.LastResult = resultSuccess
	}
	c.log.Info("timer finished", "timer", name, "result", res.String())
	c.dirty = true
	c.flush()
}

// clampAnchors handles a backward clock step: an anchor left in the future
// would hold its timer back until the clock caught up again.
func (c *core) clampAnchors(now time.Time) {
	now = now.Round(0)
	catchups := 0
	for _, name := range c.names {
		e := c.timers[name]
		if e.st.Anchor.After(now) {
			e.st.Anchor = now
			c.dirty = true
		}
		if e.pending {
			e.fireAt = now.Add(c.catchupDelay + time.Duration(catchups)*c.catchupStagger + c.jitter(e))
			catchups++
			continue
		}
		c.refresh(e)
	}
	c.flush()
}

// recompute replans every slot from its anchor, for when the zone that cron
// schedules are evaluated in has changed.
func (c *core) recompute() {
	for _, name := range c.names {
		if e := c.timers[name]; !e.pending {
			c.refresh(e)
		}
	}
}

// refresh replans e only if its slot moved, so the drawn jitter is kept.
func (c *core) refresh(e *entry) {
	if !e.spec.Schedule.Next(e.st.Anchor).Equal(e.slot) {
		c.plan(e)
	}
}

func (c *core) plan(e *entry) {
	e.pending = false
	e.slot = e.spec.Schedule.Next(e.st.Anchor)
	e.fireAt = time.Time{}
	if !e.slot.IsZero() {
		e.fireAt = e.slot.Add(c.jitter(e))
	}
}

func (c *core) jitter(e *entry) time.Duration {
	d := e.spec.RandomDelay
	if d <= 0 {
		return 0
	}
	return min(time.Duration(c.rand()*float64(d)), d-1)
}

func (c *core) next() time.Time {
	var next time.Time
	for _, e := range c.timers {
		if !e.fireAt.IsZero() && (next.IsZero() || e.fireAt.Before(next)) {
			next = e.fireAt
		}
	}
	return next
}

func (c *core) stopAll() {
	for _, p := range c.procs {
		p.Stop()
	}
}

func (c *core) inflight() int { return len(c.procs) }

func (c *core) status() []Status {
	out := make([]Status, 0, len(c.names))
	for _, name := range c.names {
		e := c.timers[name]
		out = append(out, Status{
			Name:           name,
			Running:        e.runID != 0,
			Pid:            e.pid,
			NextRun:        e.fireAt,
			PendingCatchup: e.pending,
			State:          e.st,
		})
	}
	return out
}

func (c *core) flush() {
	if !c.dirty {
		return
	}
	c.dirty = false
	m := make(map[string]state.TimerState, len(c.timers))
	for name, e := range c.timers {
		m[name] = e.st
	}
	if err := c.store.Save(m); err != nil {
		c.log.Error("saving timer state failed", "err", err)
	}
}

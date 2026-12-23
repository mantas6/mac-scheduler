package timer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mantas6/mac-scheduler/internal/clock"
	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/runner/runnertest"
	"github.com/mantas6/mac-scheduler/internal/schedule"
	"github.com/mantas6/mac-scheduler/internal/state"
)

// loopEnv runs Timers.Run against a fake clock and runner inside a synctest
// bubble, so that synctest.Wait tells when the loop is parked.
type loopEnv struct {
	t     *testing.T
	clk   *clock.Fake
	fr    *runnertest.Fake
	store state.Store
	tm    *Timers
	procs []*runnertest.FakeProc

	cancel context.CancelFunc
	errc   chan error
}

func startLoop(t *testing.T, opts Options, specs []Spec) *loopEnv {
	t.Helper()
	e := &loopEnv{t: t, clk: clock.NewFake(t0), fr: runnertest.NewFake()}
	opts.Clock = e.clk
	if opts.Store == nil {
		opts.Store = state.NewMemStore()
	}
	if opts.Runner == nil {
		opts.Runner = e.fr
	}
	if opts.CatchupDelay == 0 {
		opts.CatchupDelay = time.Minute
	}
	if opts.CatchupStagger == 0 {
		opts.CatchupStagger = testStagger
	}
	if opts.Rand == nil {
		opts.Rand = func() float64 { return 0 }
	}
	e.store = opts.Store
	tm, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	e.tm = tm
	tm.Apply(specs)

	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.errc = make(chan error, 1)
	go func() { e.errc <- tm.Run(ctx) }()
	t.Cleanup(e.shutdown)
	e.settle()
	return e
}

// settle waits until the loop is blocked, and checks that it is waiting on
// the clock as well.
func (e *loopEnv) settle() {
	e.t.Helper()
	synctest.Wait()
	if e.clk.Waiters() == 0 {
		e.t.Fatal("loop is not waiting on the clock")
	}
}

// advance moves time forward in small steps, letting the loop run a pass
// whenever its timer comes due, as it would in real time.
func (e *loopEnv) advance(d time.Duration) {
	e.t.Helper()
	for d > 0 {
		step := min(d, 5*time.Second)
		e.clk.Advance(step)
		e.settle()
		d -= step
	}
}

func (e *loopEnv) advanceTo(tm time.Time) {
	e.t.Helper()
	e.advance(tm.Sub(e.clk.Now()))
}

// started returns the processes started since the last call.
func (e *loopEnv) started() []*runnertest.FakeProc {
	var out []*runnertest.FakeProc
	for {
		select {
		case p := <-e.fr.Starts:
			out = append(out, p)
			e.procs = append(e.procs, p)
		default:
			return out
		}
	}
}

func (e *loopEnv) wantStarted(units ...string) []*runnertest.FakeProc {
	e.t.Helper()
	procs := e.started()
	var got []string
	for _, p := range procs {
		got = append(got, p.Spec.Unit)
	}
	slices.Sort(got)
	slices.Sort(units)
	if !slices.Equal(got, units) {
		e.t.Fatalf("at %v started %v, want %v", e.clk.Now().Format(time.TimeOnly), got, units)
	}
	return procs
}

func (e *loopEnv) status(name string) Status {
	e.t.Helper()
	for _, s := range e.tm.Status() {
		if s.Name == name {
			return s
		}
	}
	e.t.Fatalf("no status for %q", name)
	return Status{}
}

func (e *loopEnv) shutdown() {
	e.cancel()
	synctest.Wait()
	e.started()
	for _, p := range e.procs {
		p.Exit(0)
	}
	if err := <-e.errc; err != nil {
		e.t.Errorf("Run returned %v", err)
	}
}

func mustCron(t *testing.T, expr string, zone schedule.ZoneFunc) schedule.Schedule {
	t.Helper()
	s, err := schedule.ParseCron(expr, zone)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func pairSpecs(t *testing.T) []Spec {
	hourly := cronSched(t, "0 * * * *")
	return []Spec{
		{Name: "p", Schedule: hourly, Persistent: true},
		{Name: "n", Schedule: hourly},
	}
}

func TestLoopSuspendAcrossSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := startLoop(t, Options{}, pairSpecs(t))
		e.advanceTo(at("08:30:00"))
		e.wantStarted()

		e.clk.Suspend(3 * time.Hour)
		e.advance(30 * time.Second)
		e.wantStarted()
		wake := e.clk.Now()

		p := e.status("p")
		if !p.PendingCatchup {
			t.Fatal("persistent timer has no pending catch-up after wake")
		}
		if p.NextRun.Before(at("11:30:00").Add(time.Minute)) || p.NextRun.After(wake.Add(time.Minute)) {
			t.Fatalf("catch-up planned at %v, want one minute after the wake pass", p.NextRun)
		}
		n := e.status("n")
		wantTime(t, "n last_missed", n.State.LastMissed, at("09:00:00"))
		if n.State.LastResult != resultMissed {
			t.Errorf("n last_result = %q", n.State.LastResult)
		}
		wantTime(t, "n NextRun", n.NextRun, at("12:00:00"))

		e.advanceTo(p.NextRun)
		procs := e.wantStarted("p")
		e.advance(10 * time.Minute)
		e.wantStarted()
		procs[0].Exit(0)
		e.settle()
		ps := e.status("p")
		if ps.State.LastResult != resultSuccess || ps.PendingCatchup || ps.Running {
			t.Fatalf("after the catch-up: %+v", ps)
		}
		wantTime(t, "p anchor", ps.State.Anchor, p.NextRun)
		wantTime(t, "p NextRun", ps.NextRun, at("12:00:00"))

		e.advanceTo(at("12:00:30"))
		e.wantStarted("p", "n")
	})
}

func TestLoopShortSuspendIsOnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := startLoop(t, Options{}, pairSpecs(t))
		e.advanceTo(at("08:59:40"))
		e.clk.Suspend(time.Minute)
		e.advance(30 * time.Second)
		e.wantStarted("p", "n")
		for _, name := range []string{"p", "n"} {
			s := e.status(name)
			wantTime(t, name+" anchor", s.State.Anchor, at("09:00:00"))
			if !s.State.LastMissed.IsZero() || s.PendingCatchup {
				t.Errorf("%s treated as missed: %+v", name, s)
			}
		}
	})
}

func TestLoopSuspendWhileCatchupPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := startLoop(t, Options{}, pairSpecs(t))
		e.advanceTo(at("08:30:00"))
		e.clk.Suspend(3 * time.Hour)
		e.advance(30 * time.Second)
		if !e.status("p").PendingCatchup {
			t.Fatal("no catch-up pending")
		}

		e.clk.Suspend(3 * time.Hour)
		e.advance(30 * time.Second)
		procs := e.wantStarted("p")
		wake := e.clk.Now()
		e.advance(10 * time.Minute)
		e.wantStarted()
		procs[0].Exit(0)
		e.settle()

		s := e.status("p")
		if s.PendingCatchup {
			t.Error("still pending")
		}
		if s.State.Anchor.Before(at("14:30:00")) || s.State.Anchor.After(wake) {
			t.Errorf("anchor = %v, want the second wake", s.State.Anchor)
		}
		wantTime(t, "p NextRun", s.NextRun, at("15:00:00"))
		e.advanceTo(at("15:00:30"))
		e.wantStarted("p", "n")
	})
}

func TestLoopClockSteps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := startLoop(t, Options{}, pairSpecs(t))
		e.advanceTo(at("09:00:30"))
		for _, p := range e.wantStarted("p", "n") {
			p.Exit(0)
		}
		e.advanceTo(at("09:10:00"))

		e.clk.Step(-24 * time.Hour)
		e.advance(30 * time.Second)
		yesterday := func(s string) time.Time { return at(s).AddDate(0, 0, -1) }
		for _, name := range []string{"p", "n"} {
			s := e.status(name)
			if s.State.Anchor.After(e.clk.Now()) {
				t.Errorf("%s anchor %v left in the future", name, s.State.Anchor)
			}
			wantTime(t, name+" NextRun", s.NextRun, yesterday("10:00:00"))
		}
		e.advanceTo(yesterday("10:00:30"))
		for _, p := range e.wantStarted("p", "n") {
			p.Exit(0)
		}
		e.advanceTo(yesterday("10:05:00"))

		// A forward step is indistinguishable from sleep.
		e.clk.Step(2 * time.Hour)
		e.advance(30 * time.Second)
		e.wantStarted()
		if !e.status("p").PendingCatchup {
			t.Error("p has no catch-up pending after a forward step")
		}
		wantTime(t, "n last_missed", e.status("n").State.LastMissed, yesterday("11:00:00"))
		e.advance(2 * time.Minute)
		e.wantStarted("p")
	})
}

func TestLoopZoneChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var zone atomic.Pointer[time.Location]
		zone.Store(time.UTC)
		zf := func() *time.Location { return zone.Load() }
		daily := mustCron(t, "0 9 * * *", zf)
		e := startLoop(t, Options{Zone: zf}, []Spec{{Name: "daily", Schedule: daily}})
		wantTime(t, "NextRun", e.status("daily").NextRun, at("09:00:00"))

		zone.Store(time.FixedZone("UTC-5", -5*3600))
		e.advance(30 * time.Second)
		wantTime(t, "NextRun after zone change", e.status("daily").NextRun, at("14:00:00"))
	})
}

func TestLoopApplyAndOnChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var changes []string
		onChange := func(s Status) {
			mu.Lock()
			defer mu.Unlock()
			changes = append(changes, fmt.Sprintf("%s running=%v", s.Name, s.Running))
		}
		hourly := cronSched(t, "0 * * * *")
		e := startLoop(t, Options{OnChange: onChange}, []Spec{{Name: "a", Schedule: hourly}})
		take := func() []string {
			mu.Lock()
			defer mu.Unlock()
			out := changes
			changes = nil
			return out
		}
		if got := take(); !slices.Equal(got, []string{"a running=false"}) {
			t.Fatalf("initial changes = %v", got)
		}
		e.advance(time.Minute)
		if got := take(); len(got) != 0 {
			t.Fatalf("changes without a status change: %v", got)
		}

		e.tm.Apply([]Spec{{Name: "b", Schedule: hourly}, {Name: "a", Schedule: hourly}})
		e.settle()
		var got []string
		for _, s := range e.tm.Status() {
			got = append(got, s.Name)
		}
		if !slices.Equal(got, []string{"a", "b"}) {
			t.Fatalf("Status names = %v, want sorted [a b]", got)
		}
		if got := take(); !slices.Equal(got, []string{"b running=false"}) {
			t.Fatalf("changes after Apply = %v", got)
		}

		e.advanceTo(at("09:00:00"))
		procs := e.wantStarted("a", "b")
		if got := take(); !slices.Equal(got, []string{"a running=true", "b running=true"}) {
			t.Fatalf("changes at start = %v", got)
		}
		if s := e.status("a"); s.Pid == 0 || !s.Running {
			t.Errorf("status while running = %+v", s)
		}
		for _, p := range procs {
			p.Exit(0)
		}
		e.settle()
		if got := take(); len(got) != 2 {
			t.Fatalf("changes after exit = %v", got)
		}
	})
}

// orderLog records saves and starts in the order they happen.
type orderLog struct {
	mu     sync.Mutex
	events []string
}

func (l *orderLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, s)
}

type orderStore struct {
	*state.MemStore
	log *orderLog
}

func (s orderStore) Save(m map[string]state.TimerState) error {
	st := m["job"]
	s.log.add(fmt.Sprintf("save anchor=%s start=%s", st.Anchor.Format(time.TimeOnly), st.LastStart.Format(time.TimeOnly)))
	return s.MemStore.Save(m)
}

type orderRunner struct {
	runner.Runner
	log *orderLog
}

func (r orderRunner) Start(spec runner.Spec) (runner.Process, error) {
	r.log.add("start " + spec.Unit)
	return r.Runner.Start(spec)
}

func TestLoopSavesBeforeStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ol := &orderLog{}
		fr := runnertest.NewFake()
		e := startLoop(t, Options{
			Store:  orderStore{state.NewMemStore(), ol},
			Runner: orderRunner{fr, ol},
		}, []Spec{{Name: "job", Schedule: cronSched(t, "0 * * * *")}})
		e.fr = fr
		e.advanceTo(at("09:00:20"))
		e.wantStarted("job")

		ol.mu.Lock()
		defer ol.mu.Unlock()
		i := slices.Index(ol.events, "start job")
		if i < 1 {
			t.Fatalf("events = %v", ol.events)
		}
		if !strings.HasPrefix(ol.events[i-1], "save anchor=09:00:00 start=09:00:") {
			t.Fatalf("event before start = %q, want a save of the advanced anchor; events %v", ol.events[i-1], ol.events)
		}
	})
}

func TestLoopShutdownStopsAndWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := startLoop(t, Options{}, []Spec{{Name: "job", Schedule: cronSched(t, "0 * * * *")}})
		e.advanceTo(at("09:00:00"))
		p := e.wantStarted("job")[0]

		e.cancel()
		synctest.Wait()
		select {
		case <-p.Stopped:
		default:
			t.Fatal("cancel did not stop the running job")
		}
		select {
		case err := <-e.errc:
			t.Fatalf("Run returned %v before the job exited", err)
		default:
		}
		p.ExitSignal(syscall.SIGTERM)
		if err := <-e.errc; err != nil {
			t.Fatalf("Run returned %v", err)
		}
		e.errc <- nil // for shutdown in Cleanup

		s := e.status("job")
		if s.Running || s.State.LastResult != resultFailed || s.State.LastExit != -1 {
			t.Fatalf("status after shutdown = %+v", s)
		}
	})
}

func TestLoopStartErrorCarriesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fail atomic.Bool
		fail.Store(true)
		fr := runnertest.NewFake()
		fr.StartErr = func(runner.Spec) error {
			if fail.Load() {
				return errors.New("cannot start")
			}
			return nil
		}
		e := startLoop(t, Options{Runner: fr}, []Spec{{Name: "job", Schedule: cronSched(t, "0 * * * *")}})
		e.fr = fr
		e.advanceTo(at("09:00:30"))
		s := e.status("job")
		if s.State.LastResult != resultFailed || s.State.LastExit != -1 || s.Running {
			t.Fatalf("status = %+v", s)
		}
		wantTime(t, "NextRun", s.NextRun, at("10:00:00"))
		fail.Store(false)
		e.advanceTo(at("10:00:30"))
		e.wantStarted("job")
	})
}

func TestRunTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := startLoop(t, Options{}, nil)
		if err := e.tm.Run(context.Background()); err == nil {
			t.Fatal("second concurrent Run did not fail")
		}
	})
}

type failingStore struct{}

var errLoad = errors.New("load failed")

func (failingStore) Load() (map[string]state.TimerState, error) { return nil, errLoad }
func (failingStore) Save(map[string]state.TimerState) error     { return nil }

func TestNewErrors(t *testing.T) {
	clk := clock.NewFake(t0)
	fr := runnertest.NewFake()
	if _, err := New(Options{Clock: clk, Store: failingStore{}, Runner: fr}); !errors.Is(err, errLoad) {
		t.Errorf("load error: got %v", err)
	}
	for _, opts := range []Options{
		{Store: state.NewMemStore(), Runner: fr},
		{Clock: clk, Runner: fr},
		{Clock: clk, Store: state.NewMemStore()},
	} {
		if _, err := New(opts); err == nil {
			t.Errorf("New(%+v) did not fail", opts)
		}
	}
}

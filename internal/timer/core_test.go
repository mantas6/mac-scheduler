package timer

import (
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/runner/runnertest"
	"github.com/mantas6/mac-scheduler/internal/schedule"
	"github.com/mantas6/mac-scheduler/internal/state"
)

// t0 is a Monday morning; all schedules in tests are evaluated in UTC.
var t0 = time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)

func utc() *time.Location { return time.UTC }

func at(hhmmss string) time.Time {
	d, err := time.Parse("15:04:05", hhmmss)
	if err != nil {
		panic(err)
	}
	return time.Date(t0.Year(), t0.Month(), t0.Day(), d.Hour(), d.Minute(), d.Second(), 0, time.UTC)
}

func cronSched(t *testing.T, expr string) schedule.Schedule {
	t.Helper()
	s, err := schedule.ParseCron(expr, utc)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func everySched(t *testing.T, d time.Duration) schedule.Schedule {
	t.Helper()
	s, err := schedule.Every(d)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const (
	testDelay   = 2 * time.Minute
	testStagger = 10 * time.Second
)

func newTestCore(t *testing.T, store state.Store) *core {
	t.Helper()
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	return newCore(store, loaded, slog.New(slog.DiscardHandler), func() float64 { return 0 }, testDelay, testStagger)
}

func storeWith(t *testing.T, timers map[string]state.TimerState) *state.MemStore {
	t.Helper()
	s := state.NewMemStore()
	if err := s.Save(timers); err != nil {
		t.Fatal(err)
	}
	return s
}

func loadState(t *testing.T, s state.Store, name string) state.TimerState {
	t.Helper()
	m, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	st, ok := m[name]
	if !ok {
		t.Fatalf("no stored state for %q", name)
	}
	return st
}

func statusOf(t *testing.T, c *core, name string) Status {
	t.Helper()
	for _, s := range c.status() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no timer %q", name)
	return Status{}
}

// startAll starts the actions of a tick through fr, as the loop would.
func startAll(t *testing.T, c *core, fr *runnertest.Fake, acts []action, now time.Time) []*runnertest.FakeProc {
	t.Helper()
	var procs []*runnertest.FakeProc
	for _, a := range acts {
		p, err := fr.Start(a.spec)
		c.started(a, p, err, now)
		if err == nil {
			procs = append(procs, p.(*runnertest.FakeProc))
		}
	}
	return procs
}

func names(acts []action) []string {
	var out []string
	for _, a := range acts {
		out = append(out, a.name)
	}
	return out
}

func wantTime(t *testing.T, what string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestFirstSightDoesNotRun(t *testing.T) {
	store := state.NewMemStore()
	c := newTestCore(t, store)
	sched := cronSched(t, "0 * * * *")
	c.apply([]Spec{{Name: "job", Schedule: sched, Persistent: true}}, t0)

	acts, next := c.tick(t0)
	if len(acts) != 0 {
		t.Fatalf("first sight started %v", names(acts))
	}
	st := loadState(t, store, "job")
	wantTime(t, "anchor", st.Anchor, t0)
	wantTime(t, "first_seen", st.FirstSeen, t0)
	if st.Sig != sched.Signature() {
		t.Errorf("sig = %q, want %q", st.Sig, sched.Signature())
	}
	wantTime(t, "next", next, at("09:00:00"))

	if acts, _ := c.tick(at("08:59:59")); len(acts) != 0 {
		t.Fatalf("ran early: %v", names(acts))
	}
	acts, _ = c.tick(at("09:00:00"))
	if len(acts) != 1 || acts[0].spec.Unit != "job" {
		t.Fatalf("at the first slot got %+v", acts)
	}
	wantTime(t, "anchor after run", loadState(t, store, "job").Anchor, at("09:00:00"))
}

func TestPersistentCatchesUpOnce(t *testing.T) {
	daily := cronSched(t, "0 9 * * *")
	ranYesterday := at("09:00:00").AddDate(0, 0, -1)
	store := storeWith(t, map[string]state.TimerState{
		"daily": {Sig: daily.Signature(), Anchor: ranYesterday, FirstSeen: ranYesterday},
	})
	c := newTestCore(t, store)
	now := at("12:00:00")
	c.apply([]Spec{{Name: "daily", Schedule: daily, Persistent: true}}, now)

	acts, next := c.tick(now)
	if len(acts) != 0 {
		t.Fatalf("catch-up ran without the delay: %v", names(acts))
	}
	s := statusOf(t, c, "daily")
	if !s.PendingCatchup {
		t.Fatal("no catch-up pending")
	}
	wantTime(t, "catch-up at", next, now.Add(testDelay))
	wantTime(t, "NextRun", s.NextRun, now.Add(testDelay))

	total := 0
	for tm := now; tm.Before(now.Add(10 * time.Minute)); tm = tm.Add(10 * time.Second) {
		acts, _ := c.tick(tm)
		if len(acts) > 0 {
			wantTime(t, "catch-up ran at", tm, now.Add(testDelay))
		}
		total += len(acts)
	}
	if total != 1 {
		t.Fatalf("got %d runs, want exactly 1", total)
	}
	st := loadState(t, store, "daily")
	wantTime(t, "anchor", st.Anchor, now.Add(testDelay))
	if !st.LastMissed.IsZero() {
		t.Errorf("last_missed = %v for a caught-up run", st.LastMissed)
	}
	s = statusOf(t, c, "daily")
	if s.PendingCatchup {
		t.Error("still pending after the catch-up")
	}
	wantTime(t, "NextRun", s.NextRun, at("09:00:00").AddDate(0, 0, 1))
}

func TestIntervalCatchupAfterAWeek(t *testing.T) {
	minute := everySched(t, time.Minute)
	weekAgo := t0.AddDate(0, 0, -7)
	store := storeWith(t, map[string]state.TimerState{
		"tick": {Sig: minute.Signature(), Anchor: weekAgo, FirstSeen: weekAgo},
	})
	c := newTestCore(t, store)
	fr := runnertest.NewFake()
	c.apply([]Spec{{Name: "tick", Schedule: minute, Persistent: true}}, t0)

	var runs []time.Time
	for tm := t0; !tm.After(t0.Add(5 * time.Minute)); tm = tm.Add(5 * time.Second) {
		acts, _ := c.tick(tm)
		for _, p := range startAll(t, c, fr, acts, tm) {
			runs = append(runs, tm)
			p.Exit(0)
			c.finished("tick", acts[0].runID, p.Result(), tm)
		}
	}
	want := []time.Time{t0.Add(2 * time.Minute), t0.Add(3 * time.Minute), t0.Add(4 * time.Minute), t0.Add(5 * time.Minute)}
	if fmt.Sprint(runs) != fmt.Sprint(want) {
		t.Fatalf("runs at %v, want %v", runs, want)
	}
}

func TestNonPersistentSkipsMissed(t *testing.T) {
	daily := cronSched(t, "0 9 * * *")
	ranYesterday := at("09:00:00").AddDate(0, 0, -1)
	store := storeWith(t, map[string]state.TimerState{
		"daily": {Sig: daily.Signature(), Anchor: ranYesterday, FirstSeen: ranYesterday},
	})
	c := newTestCore(t, store)
	now := at("12:00:00")
	c.apply([]Spec{{Name: "daily", Schedule: daily}}, now)

	for tm := now; tm.Before(now.Add(10 * time.Minute)); tm = tm.Add(10 * time.Second) {
		if acts, _ := c.tick(tm); len(acts) != 0 {
			t.Fatalf("missed run started at %v", tm)
		}
	}
	st := loadState(t, store, "daily")
	wantTime(t, "last_missed", st.LastMissed, at("09:00:00"))
	if st.LastResult != resultMissed {
		t.Errorf("last_result = %q, want %q", st.LastResult, resultMissed)
	}
	wantTime(t, "anchor", st.Anchor, now)
	s := statusOf(t, c, "daily")
	if s.PendingCatchup {
		t.Error("non-persistent timer has a pending catch-up")
	}
	wantTime(t, "NextRun", s.NextRun, at("09:00:00").AddDate(0, 0, 1))
}

func TestCatchupsAreStaggered(t *testing.T) {
	hourly := cronSched(t, "0 * * * *")
	stored := map[string]state.TimerState{}
	var specs []Spec
	// Applied in reverse so the order cannot come from the input.
	for i := 9; i >= 0; i-- {
		name := fmt.Sprintf("job%d", i)
		stored[name] = state.TimerState{Sig: hourly.Signature(), Anchor: t0.Add(-2 * time.Hour), FirstSeen: t0.Add(-48 * time.Hour)}
		specs = append(specs, Spec{Name: name, Schedule: hourly, Persistent: true})
	}
	c := newTestCore(t, storeWith(t, stored))
	c.apply(specs, t0)
	if acts, _ := c.tick(t0); len(acts) != 0 {
		t.Fatalf("started %v without the delay", names(acts))
	}
	for i := range 10 {
		wantTime(t, fmt.Sprintf("job%d NextRun", i), statusOf(t, c, fmt.Sprintf("job%d", i)).NextRun,
			t0.Add(testDelay+time.Duration(i)*testStagger))
	}
	for i := range 10 {
		acts, _ := c.tick(t0.Add(testDelay + time.Duration(i)*testStagger))
		if want := fmt.Sprintf("job%d", i); len(acts) != 1 || acts[0].name != want {
			t.Fatalf("at step %d started %v, want [%s]", i, names(acts), want)
		}
	}
}

func TestRestartInsideGraceRunsOnTime(t *testing.T) {
	hourly := cronSched(t, "0 * * * *")
	store := storeWith(t, map[string]state.TimerState{
		"job": {Sig: hourly.Signature(), Anchor: at("08:00:00"), FirstSeen: t0.AddDate(0, 0, -1)},
	})
	c := newTestCore(t, store)
	now := at("09:00:30")
	c.apply([]Spec{{Name: "job", Schedule: hourly, Persistent: true}}, now)
	acts, _ := c.tick(now)
	if len(acts) != 1 {
		t.Fatalf("got %v, want an on-time run", names(acts))
	}
	wantTime(t, "anchor", loadState(t, store, "job").Anchor, at("09:00:00"))
	if s := statusOf(t, c, "job"); s.PendingCatchup {
		t.Error("treated as a catch-up")
	}
}

func TestFutureAnchorClampedAtLoad(t *testing.T) {
	hourly := cronSched(t, "0 * * * *")
	store := storeWith(t, map[string]state.TimerState{
		"far":  {Sig: hourly.Signature(), Anchor: t0.Add(30 * 24 * time.Hour), FirstSeen: t0.AddDate(0, 0, -1)},
		"near": {Sig: hourly.Signature(), Anchor: t0.Add(time.Minute), FirstSeen: t0.AddDate(0, 0, -1)},
	})
	c := newTestCore(t, store)
	c.apply([]Spec{{Name: "far", Schedule: hourly}, {Name: "near", Schedule: hourly}}, t0)
	wantTime(t, "far anchor", loadState(t, store, "far").Anchor, t0)
	wantTime(t, "far NextRun", statusOf(t, c, "far").NextRun, at("09:00:00"))
	wantTime(t, "near anchor (inside grace)", loadState(t, store, "near").Anchor, t0.Add(time.Minute))
}

func TestClampAnchorsAfterBackwardStep(t *testing.T) {
	hourly := cronSched(t, "0 * * * *")
	store := state.NewMemStore()
	c := newTestCore(t, store)
	c.apply([]Spec{{Name: "job", Schedule: hourly}}, t0)
	if acts, _ := c.tick(at("09:00:00")); len(acts) != 1 {
		t.Fatal("no run at 09:00")
	}
	c.finished("job", 1, runner.Result{}, at("09:00:05"))

	back := at("09:10:00").Add(-24 * time.Hour)
	c.clampAnchors(back)
	wantTime(t, "anchor", loadState(t, store, "job").Anchor, back)
	wantTime(t, "NextRun", statusOf(t, c, "job").NextRun, at("10:00:00").Add(-24*time.Hour))
}

func TestZoneChangeRecomputesSlot(t *testing.T) {
	zone := time.UTC
	daily, err := schedule.ParseCron("0 9 * * *", func() *time.Location { return zone })
	if err != nil {
		t.Fatal(err)
	}
	store := state.NewMemStore()
	c := newTestCore(t, store)
	c.apply([]Spec{{Name: "daily", Schedule: daily}}, t0)
	wantTime(t, "NextRun in UTC", statusOf(t, c, "daily").NextRun, at("09:00:00"))

	zone = time.FixedZone("UTC+3", 3*3600)
	c.recompute()
	// 08:00 UTC is already 11:00 at UTC+3, so the next 09:00 is tomorrow.
	wantTime(t, "NextRun in UTC+3", statusOf(t, c, "daily").NextRun, at("06:00:00").AddDate(0, 0, 1))

	zone = time.FixedZone("UTC-5", -5*3600)
	c.recompute()
	wantTime(t, "NextRun in UTC-5", statusOf(t, c, "daily").NextRun, at("14:00:00"))

	// Flying back to UTC at 11:00 puts the slot two hours in the past: missed.
	zone = time.UTC
	c.recompute()
	if acts, _ := c.tick(at("11:00:00")); len(acts) != 0 {
		t.Fatalf("started %v", names(acts))
	}
	st := loadState(t, store, "daily")
	wantTime(t, "last_missed", st.LastMissed, at("09:00:00"))
	wantTime(t, "NextRun", statusOf(t, c, "daily").NextRun, at("09:00:00").AddDate(0, 0, 1))
}

func TestOverlapIsSkipped(t *testing.T) {
	minutely := cronSched(t, "* * * * *")
	store := state.NewMemStore()
	c := newTestCore(t, store)
	fr := runnertest.NewFake()
	c.apply([]Spec{{Name: "slow", Schedule: minutely}}, t0)

	acts, _ := c.tick(at("08:01:00"))
	procs := startAll(t, c, fr, acts, at("08:01:00"))
	if len(procs) != 1 {
		t.Fatal("no first run")
	}
	firstRun := acts[0].runID
	acts, _ = c.tick(at("08:02:00"))
	if len(acts) != 0 {
		t.Fatalf("started a second run while the first is in flight: %v", names(acts))
	}
	if len(fr.Starts) != 1 {
		t.Fatalf("runner saw %d starts, want 1", len(fr.Starts))
	}
	st := loadState(t, store, "slow")
	if st.LastResult != resultOverlap {
		t.Errorf("last_result = %q, want %q", st.LastResult, resultOverlap)
	}
	wantTime(t, "anchor", st.Anchor, at("08:02:00"))
	wantTime(t, "last_start", st.LastStart, at("08:01:00"))
	if s := statusOf(t, c, "slow"); !s.Running || s.Pid != procs[0].Pid() {
		t.Errorf("status = %+v, want running with pid %d", s, procs[0].Pid())
	}

	procs[0].Exit(0)
	c.finished("slow", firstRun, procs[0].Result(), at("08:02:30"))
	if acts, _ := c.tick(at("08:03:00")); len(acts) != 1 {
		t.Fatal("no run after the overlap ended")
	}
}

func TestJitter(t *testing.T) {
	const delay = 10 * time.Minute
	hourly := cronSched(t, "0 * * * *")
	store := state.NewMemStore()
	c := newTestCore(t, store)
	c.rand = rand.New(rand.NewPCG(1, 2)).Float64
	c.apply([]Spec{{Name: "j", Schedule: hourly, RandomDelay: delay}}, t0)

	slot := at("09:00:00")
	var offsets []time.Duration
	for range 50 {
		fire := statusOf(t, c, "j").NextRun
		off := fire.Sub(slot)
		if off < 0 || off >= delay {
			t.Fatalf("fireAt %v is outside [%v, %v)", fire, slot, slot.Add(delay))
		}
		offsets = append(offsets, off)
		// Late by more than the grace measured from the slot, but not from
		// fireAt: still an on-time run.
		late := fire.Add(grace - time.Second)
		if acts, _ := c.tick(fire.Add(-time.Second)); len(acts) != 0 {
			t.Fatal("ran before fireAt")
		}
		acts, _ := c.tick(late)
		if len(acts) != 1 {
			t.Fatalf("slot %v: got %v, want an on-time run", slot, names(acts))
		}
		c.finished("j", acts[0].runID, runner.Result{}, late)
		wantTime(t, "anchor", loadState(t, store, "j").Anchor, slot)
		slot = slot.Add(time.Hour)
	}
	distinct := map[time.Duration]bool{}
	for _, o := range offsets {
		distinct[o] = true
	}
	if len(distinct) < 40 {
		t.Errorf("only %d distinct offsets in 50 runs; jitter is not drawn per occurrence", len(distinct))
	}

	fire := statusOf(t, c, "j").NextRun
	if acts, _ := c.tick(fire.Add(grace + time.Second)); len(acts) != 0 {
		t.Fatal("a run later than the grace past fireAt was not treated as missed")
	}
	if st := loadState(t, store, "j"); st.LastResult != resultMissed {
		t.Errorf("last_result = %q, want %q", st.LastResult, resultMissed)
	}
}

func TestEditingSchedule(t *testing.T) {
	store := state.NewMemStore()
	c := newTestCore(t, store)
	fr := runnertest.NewFake()
	hourly := cronSched(t, "0 * * * *")
	c.apply([]Spec{{Name: "job", Schedule: hourly, Persistent: true}}, t0)

	// The 09:00 and 10:00 slots pass unseen, then the schedule is edited.
	halfPast := cronSched(t, "30 * * * *")
	c.apply([]Spec{{Name: "job", Schedule: halfPast, Persistent: true}}, at("11:00:00"))
	if acts, _ := c.tick(at("11:00:00")); len(acts) != 0 {
		t.Fatalf("editing the schedule started %v", names(acts))
	}
	st := loadState(t, store, "job")
	wantTime(t, "anchor", st.Anchor, at("11:00:00"))
	wantTime(t, "first_seen kept", st.FirstSeen, t0)
	if st.Sig != halfPast.Signature() {
		t.Errorf("sig = %q", st.Sig)
	}
	s := statusOf(t, c, "job")
	if s.PendingCatchup {
		t.Error("editing the schedule planned a catch-up")
	}
	wantTime(t, "NextRun", s.NextRun, at("11:30:00"))

	acts, _ := c.tick(at("11:30:00"))
	procs := startAll(t, c, fr, acts, at("11:30:00"))
	if len(procs) != 1 {
		t.Fatal("no run at 11:30")
	}

	before := statusOf(t, c, "job")
	saves := store.Saves()
	c.apply([]Spec{{Name: "job", Schedule: cronSched(t, "30 * * * *"), Persistent: false,
		Run: runner.Spec{Command: "changed"}}}, at("11:31:00"))
	if after := statusOf(t, c, "job"); after != before {
		t.Errorf("changing Persistent and Run altered status:\n got %+v\nwant %+v", after, before)
	}
	if store.Saves() != saves {
		t.Error("changing Persistent and Run saved state")
	}
	select {
	case <-procs[0].Stopped:
		t.Fatal("changing Run stopped the run in flight")
	default:
	}
	procs[0].Exit(0)
	c.finished("job", acts[0].runID, procs[0].Result(), at("11:32:00"))

	acts, _ = c.tick(at("12:30:00"))
	if len(acts) != 1 || acts[0].spec.Command != "changed" {
		t.Fatalf("next run got %+v, want the new command", acts)
	}
}

func TestRemoveAndReadd(t *testing.T) {
	hourly := cronSched(t, "0 * * * *")
	store := storeWith(t, map[string]state.TimerState{
		"stale": {Sig: "every:1h0m0s", Anchor: t0.Add(-time.Hour), FirstSeen: t0.Add(-time.Hour)},
	})
	c := newTestCore(t, store)
	fr := runnertest.NewFake()
	c.apply([]Spec{{Name: "job", Schedule: hourly}, {Name: "other", Schedule: hourly}}, t0)
	if m, _ := store.Load(); len(m) != 2 {
		t.Fatalf("stored timers = %v, want job and other only", m)
	}

	acts, _ := c.tick(at("09:00:00"))
	procs := startAll(t, c, fr, acts, at("09:00:00"))
	var jobProc *runnertest.FakeProc
	var jobRun uint64
	for i, p := range procs {
		if p.Spec.Unit == "job" {
			jobProc, jobRun = p, acts[i].runID
		}
	}
	if jobProc == nil {
		t.Fatal("job did not start")
	}

	c.apply([]Spec{{Name: "other", Schedule: hourly}}, at("09:10:00"))
	select {
	case <-jobProc.Stopped:
	default:
		t.Fatal("removing the timer did not stop its run")
	}
	if m, _ := store.Load(); len(m) != 1 || m["other"].Sig == "" {
		t.Fatalf("stored timers = %v, want only other", m)
	}
	if c.inflight() != 2 {
		t.Fatalf("inflight = %d; the stopping run must still be waited for", c.inflight())
	}
	jobProc.Exit(143)
	c.finished("job", jobRun, jobProc.Result(), at("09:10:05"))
	if c.inflight() != 1 {
		t.Fatalf("inflight = %d after the removed run finished", c.inflight())
	}

	c.apply([]Spec{{Name: "other", Schedule: hourly}, {Name: "job", Schedule: hourly, Persistent: true}}, at("12:00:00"))
	st := loadState(t, store, "job")
	wantTime(t, "first_seen", st.FirstSeen, at("12:00:00"))
	wantTime(t, "anchor", st.Anchor, at("12:00:00"))
	if st.LastExit != 0 || st.LastResult != "" {
		t.Errorf("re-added timer kept history: %+v", st)
	}
	if acts, _ := c.tick(at("12:00:00")); len(acts) != 0 {
		t.Fatalf("re-added timer ran at once: %v", names(acts))
	}
}

func TestStartErrorRecordedAsFailure(t *testing.T) {
	hourly := cronSched(t, "0 * * * *")
	store := state.NewMemStore()
	c := newTestCore(t, store)
	fr := runnertest.NewFake()
	fail := true
	fr.StartErr = func(runner.Spec) error {
		if fail {
			return errors.New("no such shell")
		}
		return nil
	}
	c.apply([]Spec{{Name: "job", Schedule: hourly}}, t0)
	acts, _ := c.tick(at("09:00:00"))
	if procs := startAll(t, c, fr, acts, at("09:00:00")); len(procs) != 0 {
		t.Fatal("start should have failed")
	}
	st := loadState(t, store, "job")
	if st.LastResult != resultFailed || st.LastExit != -1 {
		t.Errorf("state = %+v, want failed with exit -1", st)
	}
	wantTime(t, "last_finish", st.LastFinish, at("09:00:00"))
	s := statusOf(t, c, "job")
	if s.Running {
		t.Error("running after a failed start")
	}
	wantTime(t, "NextRun", s.NextRun, at("10:00:00"))
	if c.inflight() != 0 {
		t.Errorf("inflight = %d", c.inflight())
	}

	fail = false
	acts, _ = c.tick(at("10:00:00"))
	if procs := startAll(t, c, fr, acts, at("10:00:00")); len(procs) != 1 {
		t.Fatal("did not carry on at the next slot")
	}
}

func TestFinishRecordsResult(t *testing.T) {
	hourly := cronSched(t, "0 * * * *")
	store := state.NewMemStore()
	c := newTestCore(t, store)
	fr := runnertest.NewFake()
	c.apply([]Spec{{Name: "job", Schedule: hourly}}, t0)

	acts, _ := c.tick(at("09:00:00"))
	p := startAll(t, c, fr, acts, at("09:00:00"))[0]
	p.Exit(3)
	c.finished("job", acts[0].runID, p.Result(), at("09:05:00"))
	st := loadState(t, store, "job")
	if st.LastResult != resultFailed || st.LastExit != 3 {
		t.Errorf("state = %+v, want failed with exit 3", st)
	}
	wantTime(t, "last_finish", st.LastFinish, at("09:05:00"))

	acts, _ = c.tick(at("10:00:00"))
	p = startAll(t, c, fr, acts, at("10:00:00"))[0]
	p.Exit(0)
	c.finished("job", acts[0].runID, p.Result(), at("10:01:00"))
	if st := loadState(t, store, "job"); st.LastResult != resultSuccess || st.LastExit != 0 {
		t.Errorf("state = %+v, want success with exit 0", st)
	}
}

// rawStore records the maps handed to Save before any normalisation.
type rawStore struct {
	mu    sync.Mutex
	saved []map[string]state.TimerState
}

func (s *rawStore) Load() (map[string]state.TimerState, error) {
	return map[string]state.TimerState{}, nil
}

func (s *rawStore) Save(m map[string]state.TimerState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make(map[string]state.TimerState, len(m))
	for k, v := range m {
		cp[k] = v
	}
	s.saved = append(s.saved, cp)
	return nil
}

func hasMono(t time.Time) bool { return t != t.Round(0) }

func checkNoMono(t *testing.T, where string, st state.TimerState) {
	t.Helper()
	for name, v := range map[string]time.Time{
		"anchor": st.Anchor, "first_seen": st.FirstSeen, "last_start": st.LastStart,
		"last_finish": st.LastFinish, "last_missed": st.LastMissed,
	} {
		if hasMono(v) {
			t.Errorf("%s: %s carries a monotonic reading", where, name)
		}
	}
}

func TestNoMonotonicReadingsStored(t *testing.T) {
	store := &rawStore{}
	c := newTestCore(t, store)
	fr := runnertest.NewFake()
	// time.Now carries a monotonic reading; the core must strip it.
	base := time.Now()
	if !hasMono(base) {
		t.Skip("platform clock has no monotonic reading")
	}
	minute := everySched(t, time.Minute)
	c.apply([]Spec{
		{Name: "run", Schedule: minute},
		{Name: "miss", Schedule: minute},
		{Name: "catch", Schedule: minute, Persistent: true},
	}, base)
	acts, _ := c.tick(base.Add(time.Minute))
	for _, p := range startAll(t, c, fr, acts, base.Add(time.Minute)) {
		p.Exit(0)
	}
	for _, a := range acts {
		c.finished(a.name, a.runID, runner.Result{}, base.Add(70*time.Second))
	}
	c.tick(base.Add(time.Hour))
	c.tick(base.Add(time.Hour + testDelay))
	c.clampAnchors(base)
	c.apply([]Spec{{Name: "run", Schedule: everySched(t, 2*time.Minute)}}, base.Add(2*time.Hour))

	if len(store.saved) == 0 {
		t.Fatal("nothing saved")
	}
	for i, m := range store.saved {
		for name, st := range m {
			checkNoMono(t, fmt.Sprintf("save %d, %s", i, name), st)
		}
	}
	for _, s := range c.status() {
		checkNoMono(t, "status "+s.Name, s.State)
		if hasMono(s.NextRun) {
			t.Errorf("status %s: NextRun carries a monotonic reading", s.Name)
		}
	}
}

func TestSlotsInsideGraceCollapse(t *testing.T) {
	store := state.NewMemStore()
	c := newTestCore(t, store)
	fr := runnertest.NewFake()
	c.apply([]Spec{{Name: "a", Schedule: everySched(t, 10*time.Second)}}, t0)

	// Ten occurrences have passed, all of them still inside the grace.
	now := t0.Add(100 * time.Second)
	runs := 0
	for range 20 {
		acts, _ := c.tick(now)
		for _, p := range startAll(t, c, fr, acts, now) {
			runs++
			p.Exit(0)
			c.finished("a", c.timers["a"].runID, p.Result(), now)
		}
	}
	if runs != 1 {
		t.Errorf("%d runs after a 100s gap, want 1", runs)
	}
	if got, want := loadState(t, store, "a").Anchor, now; !got.Equal(want) {
		t.Errorf("anchor = %v, want the newest occurrence %v", got, want)
	}
	if got, want := statusOf(t, c, "a").NextRun, now.Add(10*time.Second); !got.Equal(want) {
		t.Errorf("next run = %v, want %v", got, want)
	}
}

func TestTimezoneChangeOnApplyMovesSlot(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	in := func(loc *time.Location) schedule.Schedule {
		s, err := schedule.ParseCron("0 9 * * *", func() *time.Location { return loc })
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	c := newTestCore(t, state.NewMemStore())
	// 05:00 UTC: before 09:00 in both zones.
	now := at("05:00:00")
	c.apply([]Spec{{Name: "a", Schedule: in(berlin)}}, now)
	if got, want := statusOf(t, c, "a").NextRun, time.Date(2026, 3, 2, 9, 0, 0, 0, berlin); !got.Equal(want) {
		t.Fatalf("next run = %v, want %v", got, want)
	}
	c.apply([]Spec{{Name: "a", Schedule: in(newYork)}}, now)
	if got, want := statusOf(t, c, "a").NextRun, time.Date(2026, 3, 2, 9, 0, 0, 0, newYork); !got.Equal(want) {
		t.Errorf("next run after the zone change = %v, want %v", got, want)
	}
}

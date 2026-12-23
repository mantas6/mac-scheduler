package supervisor_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/runner/runnertest"
	"github.com/mantas6/mac-scheduler/internal/supervisor"
)

// neutral makes the jitter factor exactly 1.
func neutral() float64 { return 0.5 }

func newSup(t *testing.T, opts supervisor.Options) (*supervisor.Supervisor, *runnertest.Fake) {
	t.Helper()
	if opts.Jitter == nil {
		opts.Jitter = neutral
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	f := runnertest.NewFake()
	return supervisor.New(f, opts), f
}

func svc(command string) supervisor.Spec {
	return supervisor.Spec{Run: runner.Spec{Command: command}}
}

// nextStart blocks, letting virtual time pass, until the supervisor starts a
// process.
func nextStart(t *testing.T, f *runnertest.Fake) *runnertest.FakeProc {
	t.Helper()
	select {
	case p := <-f.Starts:
		return p
	case <-time.After(24 * time.Hour):
		t.Fatal("no process started within a day")
		return nil
	}
}

// startedNow returns a process started without any time passing.
func startedNow(t *testing.T, f *runnertest.Fake) *runnertest.FakeProc {
	t.Helper()
	synctest.Wait()
	select {
	case p := <-f.Starts:
		return p
	default:
		t.Fatal("no process started")
		return nil
	}
}

// noStartFor fails if a process is started within d.
func noStartFor(t *testing.T, f *runnertest.Fake, d time.Duration) {
	t.Helper()
	select {
	case p := <-f.Starts:
		t.Fatalf("unexpected start of %q (%q)", p.Spec.Unit, p.Spec.Command)
	case <-time.After(d):
	}
}

func isStopped(p *runnertest.FakeProc) bool {
	select {
	case <-p.Stopped:
		return true
	default:
		return false
	}
}

func status(t *testing.T, s *supervisor.Supervisor, unit string) supervisor.Status {
	t.Helper()
	synctest.Wait()
	for _, st := range s.Status() {
		if st.Unit == unit {
			return st
		}
	}
	t.Fatalf("no status for %q in %+v", unit, s.Status())
	return supervisor.Status{}
}

// shutdown stops the supervisor at the end of a test, exiting any process
// still running so the bubble can end.
func shutdown(t *testing.T, s *supervisor.Supervisor, f *runnertest.Fake, procs ...*runnertest.FakeProc) {
	t.Helper()
	errc := make(chan error, 1)
	go func() { errc <- s.Shutdown(context.Background()) }()
	synctest.Wait()
	for _, p := range procs {
		p.Exit(0)
	}
	if err := <-errc; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if len(f.Starts) != 0 {
		t.Fatal("process started during shutdown")
	}
}

func TestStartsOnApply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		spec := svc("web-server")
		spec.Run.Unit = "ignored"
		spec.Run.Env = map[string]string{"PORT": "8080"}
		s.Apply(map[string]supervisor.Spec{"web": spec})

		p := startedNow(t, f)
		if p.Spec.Unit != "web" || p.Spec.Command != "web-server" || p.Spec.Env["PORT"] != "8080" {
			t.Fatalf("started %+v", p.Spec)
		}
		st := status(t, s, "web")
		if st.Unit != "web" || st.State != supervisor.Running || st.Pid != p.Pid() || !st.Since.Equal(time.Now()) ||
			st.Restarts != 0 || !st.NextAttempt.IsZero() || st.Last != nil || st.LastError != "" {
			t.Fatalf("status = %+v", st)
		}
		shutdown(t, s, f, p)
	})
}

func TestAlwaysRestartsAfterSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		p := startedNow(t, f)
		p.Exit(0)
		exited := time.Now()
		if st := status(t, s, "web"); st.State != supervisor.BackingOff || !st.Last.Success() {
			t.Fatalf("status = %+v", st)
		}
		p = nextStart(t, f)
		if got := time.Since(exited); got != time.Second {
			t.Fatalf("waited %v, want 1s", got)
		}
		shutdown(t, s, f, p)
	})
}

func TestRestartBackoffSequence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		p := startedNow(t, f)

		want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60}
		for i, w := range want {
			w *= time.Second
			p.Exit(1)
			exited := time.Now()
			st := status(t, s, "web")
			if st.State != supervisor.BackingOff || st.Pid != 0 || st.Restarts != i ||
				!st.NextAttempt.Equal(exited.Add(w)) || st.Last == nil || st.Last.ExitCode != 1 {
				t.Fatalf("restart %d: status = %+v", i, st)
			}
			p = nextStart(t, f)
			if got := time.Since(exited); got != w {
				t.Fatalf("restart %d waited %v, want %v", i, got, w)
			}
			if st := status(t, s, "web"); st.State != supervisor.Running || st.Restarts != i+1 || st.Pid != p.Pid() ||
				!st.NextAttempt.IsZero() || !st.Since.Equal(time.Now()) {
				t.Fatalf("after restart %d: status = %+v", i, st)
			}
		}
		shutdown(t, s, f, p)
	})
}

func TestCustomDelays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		spec := svc("x")
		spec.Delay = 100 * time.Millisecond
		spec.MaxDelay = 300 * time.Millisecond
		s.Apply(map[string]supervisor.Spec{"web": spec})
		p := startedNow(t, f)
		for i, w := range []time.Duration{100, 200, 300, 300} {
			w *= time.Millisecond
			p.Exit(1)
			exited := time.Now()
			p = nextStart(t, f)
			if got := time.Since(exited); got != w {
				t.Fatalf("restart %d waited %v, want %v", i, got, w)
			}
		}
		shutdown(t, s, f, p)
	})
}

func TestStableRunResetsBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		p := startedNow(t, f)

		steps := []struct {
			run, wait time.Duration
		}{
			{0, time.Second},
			{0, 2 * time.Second},
			{29 * time.Second, 4 * time.Second},
			{30 * time.Second, time.Second},
			{0, 2 * time.Second},
			{time.Hour, time.Second},
		}
		for i, step := range steps {
			time.Sleep(step.run)
			p.Exit(1)
			exited := time.Now()
			p = nextStart(t, f)
			if got := time.Since(exited); got != step.wait {
				t.Fatalf("step %d: waited %v after a %v run, want %v", i, got, step.run, step.wait)
			}
		}
		shutdown(t, s, f, p)
	})
}

func TestJitter(t *testing.T) {
	for _, tt := range []struct {
		jitter float64
		want   time.Duration
	}{
		{0, 800 * time.Millisecond},
		{0.25, 900 * time.Millisecond},
		{0.75, 1100 * time.Millisecond},
	} {
		synctest.Test(t, func(t *testing.T) {
			s, f := newSup(t, supervisor.Options{Jitter: func() float64 { return tt.jitter }})
			s.Apply(map[string]supervisor.Spec{"web": svc("x")})
			p := startedNow(t, f)
			p.Exit(1)
			exited := time.Now()
			p = nextStart(t, f)
			if got := time.Since(exited); got != tt.want {
				t.Fatalf("jitter %v: waited %v, want %v", tt.jitter, got, tt.want)
			}
			shutdown(t, s, f, p)
		})
	}

	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{Jitter: nil})
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		p := startedNow(t, f)
		for range 20 {
			p.Exit(1)
			exited := time.Now()
			p = nextStart(t, f)
			if got := time.Since(exited); got < 800*time.Millisecond || got >= 1200*time.Millisecond {
				t.Fatalf("default jitter: waited %v, want within [0.8s, 1.2s)", got)
			}
			time.Sleep(time.Minute) // stable, so the next wait is 1s again
		}
		shutdown(t, s, f, p)
	})
}

func TestOnFailure(t *testing.T) {
	spec := svc("x")
	spec.Restart = supervisor.OnFailure

	t.Run("exit 0 is not restarted", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, f := newSup(t, supervisor.Options{})
			s.Apply(map[string]supervisor.Spec{"job": spec})
			p := startedNow(t, f)
			time.Sleep(time.Minute)
			p.Exit(0)
			st := status(t, s, "job")
			if st.State != supervisor.Exited || st.Pid != 0 || !st.Since.Equal(time.Now()) ||
				st.Last == nil || !st.Last.Success() || st.Last.Pid != p.Pid() ||
				st.Last.EndedAt.Sub(st.Last.StartedAt) != time.Minute || !st.NextAttempt.IsZero() {
				t.Fatalf("status = %+v", st)
			}
			noStartFor(t, f, time.Hour)

			// An unchanged spec leaves it exited; a changed one starts it.
			s.Apply(map[string]supervisor.Spec{"job": spec})
			noStartFor(t, f, time.Hour)
			changed := spec
			changed.Run.Command = "y"
			s.Apply(map[string]supervisor.Spec{"job": changed})
			p = startedNow(t, f)
			shutdown(t, s, f, p)
		})
	})

	failures := map[string]func(p *runnertest.FakeProc){
		"exit 1":       func(p *runnertest.FakeProc) { p.Exit(1) },
		"signal death": func(p *runnertest.FakeProc) { p.ExitSignal(syscall.SIGKILL) },
	}
	for name, fail := range failures {
		t.Run(name+" is restarted", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := newSup(t, supervisor.Options{})
				s.Apply(map[string]supervisor.Spec{"job": spec})
				p := startedNow(t, f)
				fail(p)
				exited := time.Now()
				p = nextStart(t, f)
				if got := time.Since(exited); got != time.Second {
					t.Fatalf("waited %v, want 1s", got)
				}
				shutdown(t, s, f, p)
			})
		})
	}

	t.Run("start error is retried", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, f := newSup(t, supervisor.Options{})
			var fail atomic.Bool
			fail.Store(true)
			f.StartErr = func(runner.Spec) error {
				if fail.Load() {
					return errors.New("no such directory")
				}
				return nil
			}
			s.Apply(map[string]supervisor.Spec{"job": spec})
			st := status(t, s, "job")
			if st.State != supervisor.BackingOff || st.LastError != "no such directory" {
				t.Fatalf("status = %+v", st)
			}
			fail.Store(false)
			p := nextStart(t, f)
			shutdown(t, s, f, p)
		})
	})
}

func TestStartErrorsBackOffAndRecover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		var attempts []time.Time
		var mu sync.Mutex
		f.StartErr = func(runner.Spec) error {
			mu.Lock()
			defer mu.Unlock()
			attempts = append(attempts, time.Now())
			if len(attempts) <= 4 {
				return errors.New("working directory: no such file or directory")
			}
			return nil
		}
		t0 := time.Now()
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		st := status(t, s, "web")
		if st.State != supervisor.BackingOff || st.Restarts != 0 || st.Pid != 0 || st.Last != nil ||
			st.LastError != "working directory: no such file or directory" ||
			!st.NextAttempt.Equal(t0.Add(time.Second)) {
			t.Fatalf("status = %+v", st)
		}

		p := nextStart(t, f)
		mu.Lock()
		var gaps []time.Duration
		for i := 1; i < len(attempts); i++ {
			gaps = append(gaps, attempts[i].Sub(attempts[i-1]))
		}
		mu.Unlock()
		want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
		if len(gaps) != len(want) {
			t.Fatalf("gaps = %v, want %v", gaps, want)
		}
		for i := range want {
			if gaps[i] != want[i] {
				t.Fatalf("gaps = %v, want %v", gaps, want)
			}
		}
		st = status(t, s, "web")
		if st.State != supervisor.Running || st.Pid != p.Pid() || st.Restarts != 4 {
			t.Fatalf("status = %+v", st)
		}
		// A run after recovery that ends quickly continues the sequence.
		p.Exit(1)
		exited := time.Now()
		p = nextStart(t, f)
		if got := time.Since(exited); got != 16*time.Second {
			t.Fatalf("waited %v, want 16s", got)
		}
		shutdown(t, s, f, p)
	})
}

func TestApplyUnchangedKeepsProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		mk := func() map[string]supervisor.Spec {
			spec := svc("x")
			spec.Run.Env = map[string]string{"A": "1"}
			return map[string]supervisor.Spec{"web": spec}
		}
		specs := mk()
		s.Apply(specs)
		p := startedNow(t, f)
		before := status(t, s, "web")

		time.Sleep(time.Minute)
		specs["web"].Run.Env["A"] = "mutated after Apply"
		s.Apply(mk())
		noStartFor(t, f, time.Hour)
		if isStopped(p) {
			t.Fatal("unchanged service was stopped")
		}
		if after := status(t, s, "web"); after != before {
			t.Fatalf("status changed from %+v to %+v", before, after)
		}
		shutdown(t, s, f, p)
	})
}

func TestApplyChangedRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("old")})
		p := startedNow(t, f)
		// Build up restarts and backoff so the reset is visible.
		p.Exit(1)
		p = nextStart(t, f)
		p.Exit(1)
		p = nextStart(t, f)

		s.Apply(map[string]supervisor.Spec{"web": svc("new")})
		synctest.Wait()
		if !isStopped(p) {
			t.Fatal("old process not stopped")
		}
		st := status(t, s, "web")
		if st.State != supervisor.Stopping || st.Pid != p.Pid() || !st.Since.Equal(time.Now()) {
			t.Fatalf("status = %+v", st)
		}
		noStartFor(t, f, 5*time.Second)

		p.ExitSignal(syscall.SIGTERM)
		n := startedNow(t, f)
		if n.Spec.Command != "new" {
			t.Fatalf("started %q, want new", n.Spec.Command)
		}
		st = status(t, s, "web")
		if st.State != supervisor.Running || st.Pid != n.Pid() || st.Restarts != 0 ||
			st.Last == nil || st.Last.Reason != runner.Stopped {
			t.Fatalf("status = %+v", st)
		}
		noStartFor(t, f, time.Hour)

		// Applying the new spec again is not a change.
		s.Apply(map[string]supervisor.Spec{"web": svc("new")})
		noStartFor(t, f, time.Hour)
		if isStopped(n) {
			t.Fatal("unchanged service was stopped")
		}

		// Backoff starts over at the first step.
		n.Exit(1)
		exited := time.Now()
		n = nextStart(t, f)
		if got := time.Since(exited); got != time.Second {
			t.Fatalf("waited %v, want 1s", got)
		}
		shutdown(t, s, f, n)
	})
}

func TestRemove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("x"), "db": svc("y")})
		synctest.Wait()
		procs := map[string]*runnertest.FakeProc{}
		for range 2 {
			p := startedNow(t, f)
			procs[p.Spec.Unit] = p
		}

		s.Apply(map[string]supervisor.Spec{"db": svc("y")})
		synctest.Wait()
		if !isStopped(procs["web"]) || isStopped(procs["db"]) {
			t.Fatal("wrong process stopped")
		}
		if st := status(t, s, "web"); st.State != supervisor.Stopping {
			t.Fatalf("status = %+v", st)
		}
		procs["web"].Exit(0)
		synctest.Wait()
		if sts := s.Status(); len(sts) != 1 || sts[0].Unit != "db" {
			t.Fatalf("status = %+v", sts)
		}
		noStartFor(t, f, time.Hour)
		shutdown(t, s, f, procs["db"])
	})
}

func TestRemoveDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		p := startedNow(t, f)
		p.Exit(1)
		if st := status(t, s, "web"); st.State != supervisor.BackingOff {
			t.Fatalf("status = %+v", st)
		}
		s.Apply(nil)
		synctest.Wait()
		if sts := s.Status(); len(sts) != 0 {
			t.Fatalf("status = %+v", sts)
		}
		noStartFor(t, f, time.Hour)
		shutdown(t, s, f)
	})
}

func TestChangeDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("old")})
		p := startedNow(t, f)
		p.Exit(1)
		synctest.Wait()
		s.Apply(map[string]supervisor.Spec{"web": svc("new")})
		p = startedNow(t, f)
		if p.Spec.Command != "new" {
			t.Fatalf("started %q, want new", p.Spec.Command)
		}
		if st := status(t, s, "web"); st.State != supervisor.Running || st.Restarts != 0 {
			t.Fatalf("status = %+v", st)
		}
		// The cancelled backoff timer must not cause another start.
		noStartFor(t, f, time.Hour)
		shutdown(t, s, f, p)
	})
}

func TestRapidApplyConverges(t *testing.T) {
	for _, settle := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var stopping atomic.Int32
			s, f := newSup(t, supervisor.Options{OnChange: func(st supervisor.Status) {
				if st.State == supervisor.Stopping {
					stopping.Add(1)
				}
			}})
			s.Apply(map[string]supervisor.Spec{"web": svc("a")})
			p := startedNow(t, f)
			s.Apply(map[string]supervisor.Spec{"web": svc("b")})
			if settle {
				// The service sees both changes while the old process stops.
				synctest.Wait()
			}
			s.Apply(map[string]supervisor.Spec{"web": svc("c")})
			synctest.Wait()
			if !isStopped(p) {
				t.Fatal("old process not stopped")
			}
			p.Exit(0)
			p = startedNow(t, f)
			if p.Spec.Command != "c" {
				t.Fatalf("settle=%v: started %q, want c", settle, p.Spec.Command)
			}
			noStartFor(t, f, time.Hour)
			if n := stopping.Load(); n != 1 {
				t.Fatalf("settle=%v: %d transitions to stopping, want 1", settle, n)
			}
			shutdown(t, s, f, p)
		})
	}
}

func TestRemoveDuringPendingChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("a")})
		p := startedNow(t, f)
		s.Apply(map[string]supervisor.Spec{"web": svc("b")})
		synctest.Wait()
		s.Apply(nil)
		synctest.Wait()
		p.Exit(0)
		synctest.Wait()
		if sts := s.Status(); len(sts) != 0 {
			t.Fatalf("status = %+v", sts)
		}
		noStartFor(t, f, time.Hour)
		shutdown(t, s, f)
	})
}

func TestRemoveThenReadd(t *testing.T) {
	for _, settle := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, f := newSup(t, supervisor.Options{})
			specs := map[string]supervisor.Spec{"web": svc("a")}
			s.Apply(specs)
			p := startedNow(t, f)
			s.Apply(nil)
			if settle {
				// The service sees the removal before the re-add.
				synctest.Wait()
			}
			s.Apply(specs)
			synctest.Wait()
			if !isStopped(p) {
				t.Fatal("old process not stopped")
			}
			p.Exit(0)
			p = startedNow(t, f)
			if st := status(t, s, "web"); st.State != supervisor.Running || st.Pid != p.Pid() {
				t.Fatalf("settle=%v: status = %+v", settle, st)
			}
			noStartFor(t, f, time.Hour)
			shutdown(t, s, f, p)
		})
	}
}

func TestShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"a": svc("x"), "b": svc("y"), "c": svc("z")})
		procs := map[string]*runnertest.FakeProc{}
		for range 3 {
			p := startedNow(t, f)
			procs[p.Spec.Unit] = p
		}
		procs["c"].Exit(1)
		if st := status(t, s, "c"); st.State != supervisor.BackingOff {
			t.Fatalf("status = %+v", st)
		}

		errc := make(chan error, 1)
		go func() { errc <- s.Shutdown(context.Background()) }()
		synctest.Wait()
		if !isStopped(procs["a"]) || !isStopped(procs["b"]) {
			t.Fatal("not all processes stopped in parallel")
		}
		if st := status(t, s, "c"); st.State != supervisor.Stopped {
			t.Fatalf("backing-off service: status = %+v", st)
		}
		time.Sleep(3 * time.Second)
		procs["a"].ExitSignal(syscall.SIGTERM)
		synctest.Wait()
		select {
		case err := <-errc:
			t.Fatalf("Shutdown returned %v before all processes were done", err)
		default:
		}
		procs["b"].Exit(0)
		if err := <-errc; err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		for _, st := range s.Status() {
			if st.State != supervisor.Stopped || st.Pid != 0 {
				t.Fatalf("after shutdown: %+v", st)
			}
		}

		s.Apply(map[string]supervisor.Spec{"d": svc("new")})
		noStartFor(t, f, time.Hour)
		if n := len(s.Status()); n != 3 {
			t.Fatalf("Apply after Shutdown changed status: %+v", s.Status())
		}
		if err := s.Shutdown(context.Background()); err != nil {
			t.Fatalf("second Shutdown: %v", err)
		}
	})
}

func TestShutdownDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		p := startedNow(t, f)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		t0 := time.Now()
		if err := s.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want deadline exceeded", err)
		}
		if got := time.Since(t0); got != 5*time.Second {
			t.Fatalf("Shutdown returned after %v, want 5s", got)
		}
		if st := status(t, s, "web"); st.State != supervisor.Stopping {
			t.Fatalf("status = %+v", st)
		}

		// The process finally exits with a failure: still no restart.
		p.Exit(1)
		noStartFor(t, f, time.Hour)
		if st := status(t, s, "web"); st.State != supervisor.Stopped {
			t.Fatalf("status = %+v", st)
		}
	})
}

func TestShutdownPreventsRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newSup(t, supervisor.Options{})
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		p := startedNow(t, f)

		errc := make(chan error, 1)
		go func() { errc <- s.Shutdown(context.Background()) }()
		synctest.Wait()
		// An exit the supervisor did not cause, racing with the stop.
		p.Exit(1)
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
		noStartFor(t, f, time.Hour)
	})
}

func TestOnChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var got []supervisor.Status
		s, f := newSup(t, supervisor.Options{OnChange: func(st supervisor.Status) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, st)
		}})
		s.Apply(map[string]supervisor.Spec{"web": svc("x")})
		p1 := startedNow(t, f)
		time.Sleep(10 * time.Second)
		p1.Exit(3)
		p2 := nextStart(t, f)
		shutdown(t, s, f, p2)

		mu.Lock()
		defer mu.Unlock()
		type step struct {
			state    supervisor.State
			pid      int
			restarts int
			last     int // pid of Last, 0 if nil
		}
		want := []step{
			{supervisor.Running, p1.Pid(), 0, 0},
			{supervisor.BackingOff, 0, 0, p1.Pid()},
			{supervisor.Running, p2.Pid(), 1, p1.Pid()},
			{supervisor.Stopping, p2.Pid(), 1, p1.Pid()},
			{supervisor.Stopped, 0, 1, p2.Pid()},
		}
		if len(got) != len(want) {
			t.Fatalf("got %d changes, want %d: %+v", len(got), len(want), got)
		}
		for i, st := range got {
			last := 0
			if st.Last != nil {
				last = st.Last.Pid
			}
			if g := (step{st.State, st.Pid, st.Restarts, last}); g != want[i] || st.Unit != "web" {
				t.Errorf("change %d = %+v (%v), want %+v", i, g, st.State, want[i])
			}
		}
		if !got[1].NextAttempt.Equal(got[1].Since.Add(time.Second)) {
			t.Errorf("backing-off NextAttempt = %v, Since = %v", got[1].NextAttempt, got[1].Since)
		}
		if got[2].Since.Sub(got[0].Since) != 11*time.Second {
			t.Errorf("restart Since = %v, first Since = %v", got[2].Since, got[0].Since)
		}
	})
}

func TestStrings(t *testing.T) {
	states := map[supervisor.State]string{
		supervisor.Stopped:    "stopped",
		supervisor.Running:    "running",
		supervisor.Stopping:   "stopping",
		supervisor.BackingOff: "backing-off",
		supervisor.Exited:     "exited",
		supervisor.State(42):  "State(42)",
	}
	for st, want := range states {
		if got := st.String(); got != want {
			t.Errorf("State(%d).String() = %q, want %q", int(st), got, want)
		}
	}
	policies := map[supervisor.Policy]string{
		supervisor.Always:     "always",
		supervisor.OnFailure:  "on-failure",
		supervisor.Policy(42): "Policy(42)",
	}
	for p, want := range policies {
		if got := p.String(); got != want {
			t.Errorf("Policy(%d).String() = %q, want %q", int(p), got, want)
		}
	}
}

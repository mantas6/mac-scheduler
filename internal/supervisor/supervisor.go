// Package supervisor keeps long-running services alive, restarting them with
// exponential backoff when they exit.
package supervisor

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
)

// Policy says which exits lead to a restart.
type Policy int

const (
	// Always restarts after every exit.
	Always Policy = iota
	// OnFailure restarts unless the command exited with status 0.
	OnFailure
)

// String returns the policy name as written in the config.
func (p Policy) String() string {
	switch p {
	case Always:
		return "always"
	case OnFailure:
		return "on-failure"
	default:
		return fmt.Sprintf("Policy(%d)", int(p))
	}
}

// Spec describes one service.
type Spec struct {
	Run      runner.Spec // Run.Unit is set to the service name
	Restart  Policy
	Delay    time.Duration // first backoff step; 0 means 1s
	MaxDelay time.Duration // backoff cap; 0 means 1m
}

// State is where a service is in its lifecycle.
type State int

const (
	Stopped    State = iota // not running and not going to be restarted
	Running                 // the process is running
	Stopping                // a stop was requested and the process is not gone yet
	BackingOff              // waiting to restart after an exit or start error
	Exited                  // exited with status 0 under OnFailure; stays until changed
)

// String returns a short lower-case name for logs and status output.
func (s State) String() string {
	switch s {
	case Stopped:
		return "stopped"
	case Running:
		return "running"
	case Stopping:
		return "stopping"
	case BackingOff:
		return "backing-off"
	case Exited:
		return "exited"
	default:
		return fmt.Sprintf("State(%d)", int(s))
	}
}

// Status is a snapshot of one service.
type Status struct {
	Unit        string
	State       State
	Pid         int            // 0 unless Running or Stopping
	Since       time.Time      // when the current state was entered
	Restarts    int            // automatic restarts since the service was (re)applied
	NextAttempt time.Time      // set while BackingOff
	Last        *runner.Result // most recent finished run, nil if none; shared, do not modify
	LastError   string         // most recent start error, "" if none
}

// Options configures a Supervisor.
type Options struct {
	Log *slog.Logger // nil means discard
	// OnChange is called after every state change with a copy of the status.
	// It may be called from several goroutines at once and must not block.
	OnChange func(Status)
	// Jitter returns a value in [0,1); nil means math/rand/v2.
	Jitter func() float64
}

// Supervisor runs services and restarts them when they exit.
type Supervisor struct {
	r        runner.Runner
	log      *slog.Logger
	onChange func(Status)
	jitter   func() float64
	wg       sync.WaitGroup
	// closed is read by service goroutines without mu so that a backoff timer
	// firing just after Shutdown cannot start anything.
	closed atomic.Bool

	mu      sync.Mutex
	handles map[string]*handle
	status  map[string]Status
}

// handle is the Supervisor's side of one service goroutine; its fields are
// guarded by Supervisor.mu.
type handle struct {
	cmd     chan command // capacity 1, holds only the latest command
	spec    Spec         // latest spec sent, for change detection
	removed bool
}

// command is the desired state of a service. A nil spec without shutdown
// means remove.
type command struct {
	spec     *Spec
	shutdown bool
}

// send replaces any command the service has not picked up yet, which is safe
// because each command fully describes the desired state. Callers hold
// Supervisor.mu, so there is a single sender and the send cannot block.
func (h *handle) send(c command) {
	select {
	case <-h.cmd:
	default:
	}
	h.cmd <- c
}

// New returns a Supervisor that starts processes with r.
func New(r runner.Runner, opts Options) *Supervisor {
	s := &Supervisor{
		r:        r,
		log:      opts.Log,
		onChange: opts.OnChange,
		jitter:   opts.Jitter,
		handles:  make(map[string]*handle),
		status:   make(map[string]Status),
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.jitter == nil {
		s.jitter = rand.Float64
	}
	return s
}

// Apply makes specs, keyed by service name, the set of services to run. New
// services are started, missing ones stopped and removed, changed ones
// restarted with the new spec, and unchanged ones left alone. It does not wait
// for processes to stop. After Shutdown it does nothing.
func (s *Supervisor) Apply(specs map[string]Spec) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() {
		return
	}
	for name, spec := range specs {
		spec.Run.Unit = name
		// The caller may reuse its map for the next config.
		spec.Run.Env = maps.Clone(spec.Run.Env)
		h, ok := s.handles[name]
		switch {
		case !ok:
			h = &handle{cmd: make(chan command, 1), spec: spec}
			s.handles[name] = h
			st := Status{Unit: name, State: Stopped, Since: time.Now()}
			s.status[name] = st
			svc := &service{s: s, h: h, log: s.log.With("unit", name), spec: spec, st: st}
			s.wg.Go(svc.run)
		case h.removed || !reflect.DeepEqual(h.spec, spec):
			h.spec, h.removed = spec, false
			h.send(command{spec: &spec})
		}
	}
	for name, h := range s.handles {
		if _, ok := specs[name]; !ok && !h.removed {
			h.removed = true
			h.send(command{})
		}
	}
}

// Status returns a snapshot of every service, sorted by unit name.
func (s *Supervisor) Status() []Status {
	s.mu.Lock()
	out := slices.Collect(maps.Values(s.status))
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b Status) int { return strings.Compare(a.Unit, b.Unit) })
	return out
}

// Shutdown stops every service and waits until their processes are gone or
// ctx is done, in which case it returns ctx.Err(). Nothing is started or
// restarted once Shutdown has been called.
func (s *Supervisor) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed.Swap(true) {
		for _, h := range s.handles {
			h.send(command{shutdown: true})
		}
	}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Supervisor) publish(st Status) {
	s.mu.Lock()
	s.status[st.Unit] = st
	s.mu.Unlock()
	if s.onChange != nil {
		s.onChange(st)
	}
}

// drop forgets a removed service. It fails if the service was added back in
// the meantime, in which case a command is waiting for it.
func (s *Supervisor) drop(h *handle, unit string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !h.removed {
		return false
	}
	delete(s.handles, unit)
	delete(s.status, unit)
	return true
}

// Package runnertest provides a fake runner.Runner for tests of packages that
// start units. It starts no goroutines or timers of its own, so it works
// inside testing/synctest bubbles; create it inside the bubble.
package runnertest

import (
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
)

// Fake is a runner.Runner whose processes run until the test ends them.
type Fake struct {
	// Starts receives every started process. If nil, starts are not reported.
	Starts chan *FakeProc
	// StartErr, if set, is consulted on each Start; a non-nil error fails it.
	StartErr func(runner.Spec) error

	lastPid atomic.Int64
}

var _ runner.Runner = (*Fake)(nil)

// NewFake returns a Fake whose Starts channel has room for 64 processes.
func NewFake() *Fake {
	return &Fake{Starts: make(chan *FakeProc, 64)}
}

// Start implements runner.Runner.
func (f *Fake) Start(spec runner.Spec) (runner.Process, error) {
	if f.StartErr != nil {
		if err := f.StartErr(spec); err != nil {
			return nil, err
		}
	}
	stopped := make(chan struct{})
	pid := int(f.lastPid.Add(1)) + 1000
	p := &FakeProc{
		Spec:    spec,
		Stopped: stopped,
		pid:     pid,
		stopped: stopped,
		done:    make(chan struct{}),
		result:  runner.Result{Unit: spec.Unit, Pid: pid, StartedAt: time.Now()},
	}
	if f.Starts != nil {
		f.Starts <- p
	}
	return p, nil
}

// FakeProc is a process started by Fake. It implements runner.Process.
type FakeProc struct {
	Spec    runner.Spec
	Stopped <-chan struct{} // closed on the first Stop

	pid     int
	stopped chan struct{}
	done    chan struct{}

	mu       sync.Mutex
	stopCall bool
	exited   bool
	result   runner.Result
}

var _ runner.Process = (*FakeProc)(nil)

// Pid returns a fake pid, unique within the Fake.
func (p *FakeProc) Pid() int { return p.pid }

// Done is closed by Exit or ExitSignal.
func (p *FakeProc) Done() <-chan struct{} { return p.done }

// Result returns the outcome set by Exit or ExitSignal.
func (p *FakeProc) Result() runner.Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.result
}

// Stop closes Stopped on the first call. The process keeps running until the
// test calls Exit or ExitSignal.
func (p *FakeProc) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.stopCall {
		p.stopCall = true
		close(p.stopped)
	}
}

// Exit completes the process with the given exit code. The Reason is Stopped
// if Stop was called first, otherwise Exited. Later calls do nothing.
func (p *FakeProc) Exit(code int) { p.end(code, 0) }

// ExitSignal completes the process as if it was killed by sig.
func (p *FakeProc) ExitSignal(sig syscall.Signal) { p.end(-1, sig) }

func (p *FakeProc) end(code int, sig syscall.Signal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exited {
		return
	}
	p.exited = true
	p.result.EndedAt = time.Now()
	p.result.ExitCode = code
	p.result.Signal = sig
	if p.stopCall {
		p.result.Reason = runner.Stopped
	}
	close(p.done)
}

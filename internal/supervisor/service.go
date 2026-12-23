package supervisor

import (
	"log/slog"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
)

// service is owned by a single goroutine; none of its fields are shared.
type service struct {
	s   *Supervisor
	h   *handle
	log *slog.Logger

	spec Spec
	next *Spec // started once the current process is gone

	removing bool
	quitting bool

	proc  runner.Process
	timer *time.Timer
	step  time.Duration // last backoff step, 0 after a reset
	st    Status
}

func (v *service) run() {
	v.start()
	for {
		var done <-chan struct{}
		if v.proc != nil {
			done = v.proc.Done()
		}
		var fire <-chan time.Time
		if v.timer != nil {
			fire = v.timer.C
		}
		select {
		case c := <-v.h.cmd:
			v.command(c)
		case <-done:
			v.exited()
		case <-fire:
			v.timer = nil
			v.st.Restarts++
			v.start()
		}

		if v.proc != nil || !(v.removing || v.quitting) {
			continue
		}
		if v.st.State != Stopped {
			v.set(Stopped)
		}
		if v.removing && v.s.drop(v.h, v.st.Unit) {
			return
		}
		if v.quitting {
			return
		}
	}
}

func (v *service) command(c command) {
	switch {
	case c.shutdown:
		v.quitting, v.next = true, nil
		v.halt()
	case c.spec == nil:
		v.removing, v.next = true, nil
		v.halt()
	default:
		v.removing = false
		if v.proc != nil {
			v.next = c.spec
			v.halt()
			return
		}
		v.cancelTimer()
		v.reset(*c.spec)
		v.start()
	}
}

// halt stops the process or cancels a pending restart.
func (v *service) halt() {
	if v.proc == nil {
		v.cancelTimer()
		return
	}
	if v.st.State != Stopping {
		v.log.Info("stopping service", "pid", v.proc.Pid())
		v.proc.Stop()
		v.set(Stopping)
	}
}

func (v *service) cancelTimer() {
	if v.timer != nil {
		v.timer.Stop()
		v.timer = nil
	}
}

func (v *service) reset(spec Spec) {
	v.spec = spec
	v.step = 0
	v.st.Restarts = 0
}

func (v *service) exited() {
	res := v.proc.Result()
	v.proc = nil
	v.st.Last = &res
	v.log.Info("service exited", "result", res.String())
	switch {
	case v.removing || v.quitting:
		// run moves the service to Stopped.
	case v.next != nil:
		v.reset(*v.next)
		v.next = nil
		v.start()
	case v.spec.Restart == OnFailure && res.Success():
		v.set(Exited)
	default:
		v.scheduleRestart(res.EndedAt.Sub(res.StartedAt))
	}
}

func (v *service) start() {
	if v.s.closed.Load() {
		// The shutdown command is on its way and will end the goroutine.
		if v.st.State != Stopped {
			v.set(Stopped)
		}
		return
	}
	proc, err := v.s.r.Start(v.spec.Run)
	if err != nil {
		v.st.LastError = err.Error()
		v.log.Warn("service failed to start", "err", err)
		v.scheduleRestart(0)
		return
	}
	v.proc = proc
	v.st.Pid = proc.Pid()
	v.log.Info("service started", "pid", proc.Pid())
	v.set(Running)
}

func (v *service) scheduleRestart(ran time.Duration) {
	var wait time.Duration
	v.step, wait = backoff(v.step, ran, v.spec.Delay, v.spec.MaxDelay, v.s.jitter())
	v.timer = time.NewTimer(wait)
	v.st.NextAttempt = time.Now().Add(wait)
	v.log.Info("restart scheduled", "delay", wait)
	v.set(BackingOff)
}

func (v *service) set(state State) {
	v.st.State = state
	v.st.Since = time.Now()
	if state != Running && state != Stopping {
		v.st.Pid = 0
	}
	if state != BackingOff {
		v.st.NextAttempt = time.Time{}
	}
	v.s.publish(v.st)
}

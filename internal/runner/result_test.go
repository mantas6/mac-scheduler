package runner_test

import (
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
)

func TestResultString(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	after := func(d time.Duration) (time.Time, time.Time) { return t0, t0.Add(d) }
	res := func(d time.Duration, code int, sig syscall.Signal, reason runner.Reason) runner.Result {
		s, e := after(d)
		return runner.Result{StartedAt: s, EndedAt: e, ExitCode: code, Signal: sig, Reason: reason}
	}
	tests := []struct {
		r    runner.Result
		want string
	}{
		{res(3*time.Minute+2*time.Second+300*time.Millisecond, 0, 0, runner.Exited), "exit 0 after 3m2s"},
		{res(2*time.Second, 143, 0, runner.Exited), "exit 143 (SIGTERM?) after 2s"},
		{res(2*time.Second, 200, 0, runner.Exited), "exit 200 after 2s"},
		{res(1500*time.Millisecond, -1, syscall.SIGKILL, runner.Exited), "killed by SIGKILL after 2s"},
		{res(250*time.Millisecond, 1, 0, runner.Exited), "exit 1 after 250ms"},
		{res(2*time.Hour+400*time.Millisecond, -1, syscall.SIGTERM, runner.TimedOut), "timed out after 2h (killed by SIGTERM)"},
		{res(90*time.Minute, 0, 0, runner.Stopped), "stopped after 1h30m (exit 0)"},
		{res(10*time.Minute, -1, syscall.Signal(77), runner.Stopped), "stopped after 10m (killed by signal 77)"},
		{runner.Result{ExitCode: -1, Reason: runner.StartFailed, Err: errors.New("no such dir")}, "failed to start: no such dir"},
	}
	for _, tt := range tests {
		if got := tt.r.String(); got != tt.want {
			t.Errorf("String() = %q, want %q", got, tt.want)
		}
	}
}

func TestResultSuccess(t *testing.T) {
	if !(runner.Result{}).Success() {
		t.Error("exit 0 is not a success")
	}
	for _, r := range []runner.Result{
		{ExitCode: 1},
		{ExitCode: -1, Signal: syscall.SIGTERM},
		{Reason: runner.Stopped},
		{Reason: runner.TimedOut},
		{Reason: runner.StartFailed, ExitCode: -1},
	} {
		if r.Success() {
			t.Errorf("%+v is a success", r)
		}
	}
}

func TestReasonString(t *testing.T) {
	for r, want := range map[runner.Reason]string{
		runner.Exited: "exited", runner.Stopped: "stopped", runner.TimedOut: "timed out", runner.StartFailed: "start failed",
	} {
		if got := r.String(); got != want {
			t.Errorf("%d: %q, want %q", int(r), got, want)
		}
	}
}

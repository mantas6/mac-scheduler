// Package runner starts unit commands through the user's login shell and
// supervises them as whole process groups.
package runner

import (
	"fmt"
	"io"
	"strings"
	"syscall"
	"time"
)

// Reason says why a run ended.
type Reason int

const (
	Exited Reason = iota
	Stopped
	TimedOut
	StartFailed
)

// String returns a short lower-case name for logs.
func (r Reason) String() string {
	switch r {
	case Exited:
		return "exited"
	case Stopped:
		return "stopped"
	case TimedOut:
		return "timed out"
	case StartFailed:
		return "start failed"
	default:
		return fmt.Sprintf("Reason(%d)", int(r))
	}
}

// Spec describes one run of a unit.
type Spec struct {
	Unit        string
	Command     string // source text in the user's shell syntax
	Dir         string // "" means the user's home directory
	Env         map[string]string
	Interactive bool
	Stdout      io.Writer // an *os.File is handed to the child directly (preferred); nil discards
	Stderr      io.Writer
	StopSignal  syscall.Signal // 0 means SIGTERM
	StopTimeout time.Duration  // 0 means 10s
	Timeout     time.Duration  // 0 means none; on expiry the process is stopped and Reason is TimedOut
}

// Result is the outcome of a run.
type Result struct {
	Unit      string
	Pid       int
	StartedAt time.Time
	EndedAt   time.Time      // when the leader exited
	ExitCode  int            // -1 if killed by a signal or never started
	Signal    syscall.Signal // 0 unless killed by a signal
	Reason    Reason         // precedence: StartFailed > TimedOut > Stopped > Exited
	Err       error
}

// Success reports whether the command ran to completion with status 0.
func (r Result) Success() bool {
	return r.Reason == Exited && r.ExitCode == 0
}

// String returns a short human form for logs, such as "exit 0 after 3m2s".
func (r Result) String() string {
	if r.Reason == StartFailed {
		if r.Err != nil {
			return "failed to start: " + r.Err.Error()
		}
		return "failed to start"
	}
	var status string
	if r.Signal != 0 {
		status = "killed by " + signalName(r.Signal)
	} else {
		status = fmt.Sprintf("exit %d", r.ExitCode)
		// Shells report a child killed by signal N as exit 128+N.
		if n := r.ExitCode - 128; n > 0 && n < 32 {
			if name, ok := signalNames[syscall.Signal(n)]; ok {
				status += " (" + name + "?)"
			}
		}
	}
	d := formatDuration(r.EndedAt.Sub(r.StartedAt))
	switch r.Reason {
	case TimedOut:
		return fmt.Sprintf("timed out after %s (%s)", d, status)
	case Stopped:
		return fmt.Sprintf("stopped after %s (%s)", d, status)
	default:
		return status + " after " + d
	}
}

// formatDuration drops sub-second noise and zero trailing units: "2h", "3m2s".
func formatDuration(d time.Duration) string {
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// Runner starts processes.
type Runner interface {
	// Start runs spec. An error means nothing was started.
	Start(spec Spec) (Process, error)
}

// Process is a started run.
type Process interface {
	Pid() int
	// Done is closed when the leader is reaped and its process group is empty.
	Done() <-chan struct{}
	// Result is valid after Done is closed.
	Result() Result
	// Stop sends the stop signal to the group and SIGKILL after StopTimeout.
	// It is idempotent and does not block.
	Stop()
}

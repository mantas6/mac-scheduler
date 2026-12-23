package runner

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mantas6/mac-scheduler/internal/shell"
)

const (
	defaultStopTimeout = 10 * time.Second
	defaultPATH        = "/usr/bin:/bin:/usr/sbin:/sbin"
	waitDelay          = 2 * time.Second
	pollInterval       = 50 * time.Millisecond
)

// ShellRunner runs commands through a login shell, each in its own session.
type ShellRunner struct {
	Shell shell.Shell
	// BaseEnv is the environment before Spec.Env; nil means os.Environ().
	// HOME, USER, LOGNAME and SHELL are filled in if missing, and PATH
	// defaults to /usr/bin:/bin:/usr/sbin:/sbin.
	BaseEnv []string
	Tracker *Tracker     // optional
	Log     *slog.Logger // optional
}

var currentUser = sync.OnceValues(user.Current)

// Start launches spec. A missing working directory or shell is an error and
// nothing is started.
func (r *ShellRunner) Start(spec Spec) (Process, error) {
	if r.Shell.Path == "" {
		return nil, errors.New("no shell configured")
	}
	env := r.environ(spec.Env)
	dir := spec.Dir
	if dir == "" {
		dir = lookupEnv(env, "HOME")
	}
	if fi, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("working directory: %w", err)
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("working directory %s: not a directory", dir)
	}
	// exec.Cmd sets PWD only when Env is nil; without it the shell falls back
	// to getcwd, which resolves symlinks.
	if abs, err := filepath.Abs(dir); err == nil {
		env = append(env, "PWD="+abs)
	}

	path, argv := r.Shell.Command(spec.Command, spec.Env, spec.Interactive)
	cmd := &exec.Cmd{
		Path:   path,
		Args:   argv,
		Dir:    dir,
		Env:    env,
		Stdout: output(spec.Stdout),
		Stderr: output(spec.Stderr),
		// Setsid alone: the child leads a new session and group with no
		// controlling terminal. Adding Setpgid makes darwin fail with EPERM.
		SysProcAttr: &syscall.SysProcAttr{Setsid: true},
	}
	if piped(cmd.Stdout) || piped(cmd.Stderr) {
		// A grandchild holding the pipe would otherwise block Wait forever.
		cmd.WaitDelay = waitDelay
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	p := &process{
		pid:         cmd.Process.Pid,
		stopSignal:  spec.StopSignal,
		stopTimeout: spec.StopTimeout,
		timeout:     spec.Timeout,
		log:         r.logger().With("unit", spec.Unit, "pid", cmd.Process.Pid),
		tracker:     r.Tracker,
		stopReq:     make(chan struct{}),
		done:        make(chan struct{}),
		result:      Result{Unit: spec.Unit, Pid: cmd.Process.Pid, StartedAt: time.Now()},
	}
	if p.stopSignal == 0 {
		p.stopSignal = syscall.SIGTERM
	}
	if p.stopTimeout <= 0 {
		p.stopTimeout = defaultStopTimeout
	}
	if err := r.Tracker.add(trackedProc{Unit: spec.Unit, Pid: p.pid, Pgid: p.pid, StartedAt: p.result.StartedAt}); err != nil {
		p.log.Warn("cannot record process for orphan cleanup", "err", err)
	}
	go p.supervise(cmd)
	return p, nil
}

func (r *ShellRunner) logger() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (r *ShellRunner) environ(extra map[string]string) []string {
	base := r.BaseEnv
	if base == nil {
		base = os.Environ()
	}
	env := slices.Clone(base)
	fill := func(key string, value func() string) {
		if lookupEnv(env, key) == "" {
			if v := value(); v != "" {
				env = append(env, key+"="+v)
			}
		}
	}
	username := func() string {
		if u, err := currentUser(); err == nil {
			return u.Username
		}
		return ""
	}
	fill("HOME", func() string {
		if u, err := currentUser(); err == nil {
			return u.HomeDir
		}
		return ""
	})
	fill("USER", username)
	fill("LOGNAME", username)
	fill("SHELL", func() string { return r.Shell.Path })
	fill("PATH", func() string { return defaultPATH })
	if !r.Shell.InlineEnv() {
		for _, k := range slices.Sorted(maps.Keys(extra)) {
			env = append(env, k+"="+extra[k])
		}
	}
	return env
}

// lookupEnv returns the last value of key, matching how exec.Cmd deduplicates.
func lookupEnv(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v
		}
	}
	return ""
}

func output(w io.Writer) io.Writer {
	if w == io.Discard {
		return nil
	}
	return w
}

func piped(w io.Writer) bool {
	if w == nil {
		return false
	}
	_, isFile := w.(*os.File)
	return !isFile
}

type process struct {
	pid         int
	stopSignal  syscall.Signal
	stopTimeout time.Duration
	timeout     time.Duration
	log         *slog.Logger
	tracker     *Tracker

	stopOnce sync.Once
	stopReq  chan struct{}
	done     chan struct{}

	mu     sync.Mutex
	result Result
}

func (p *process) Pid() int              { return p.pid }
func (p *process) Done() <-chan struct{} { return p.done }

func (p *process) Result() Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.result
}

func (p *process) Stop() {
	p.stopOnce.Do(func() { close(p.stopReq) })
}

// supervise owns every signal sent to the group, so nothing can signal it
// after done is closed and the group id may have been reused.
func (p *process) supervise(cmd *exec.Cmd) {
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	var timeoutC, killC, pollC <-chan time.Time
	if p.timeout > 0 {
		t := time.NewTimer(p.timeout)
		defer t.Stop()
		timeoutC = t.C
	}
	stopReq := p.stopReq
	stopping := false
	var stopped, timedOut bool

	// One deadline covers the whole group, even if the leader dies from the
	// first signal while something else in the group ignores it.
	beginStop := func(why string) {
		if stopping {
			return
		}
		stopping = true
		p.signal(p.stopSignal, why)
		t := time.NewTimer(p.stopTimeout)
		killC = t.C
	}

	p.mu.Lock()
	res := p.result
	p.mu.Unlock()
	for {
		select {
		case <-stopReq:
			stopReq = nil
			stopped = true
			beginStop("stop requested")
		case <-timeoutC:
			timeoutC = nil
			timedOut = true
			beginStop("timeout")
		case <-killC:
			killC = nil
			p.signal(syscall.SIGKILL, "stop timeout elapsed")
		case err := <-waited:
			waited, stopReq, timeoutC = nil, nil, nil
			res.EndedAt = time.Now()
			classify(&res, cmd.ProcessState, err)
			switch {
			case timedOut:
				res.Reason = TimedOut
			case stopped:
				res.Reason = Stopped
			}
			if !groupAlive(p.pid) {
				p.finish(res)
				return
			}
			beginStop("leader exited, group not empty")
			t := time.NewTicker(pollInterval)
			defer t.Stop()
			pollC = t.C
		case <-pollC:
			if !groupAlive(p.pid) {
				p.finish(res)
				return
			}
		}
	}
}

func (p *process) signal(sig syscall.Signal, why string) {
	p.log.Debug("signalling process group", "signal", signalName(sig), "why", why)
	if err := syscall.Kill(-p.pid, sig); err != nil && err != syscall.ESRCH {
		p.log.Warn("cannot signal process group", "signal", signalName(sig), "err", err)
	}
}

func (p *process) finish(res Result) {
	if err := p.tracker.remove(p.pid); err != nil {
		p.log.Warn("cannot update orphan tracking file", "err", err)
	}
	p.mu.Lock()
	p.result = res
	p.mu.Unlock()
	close(p.done)
}

func classify(res *Result, state *os.ProcessState, err error) {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) || errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	res.Err = err
	res.ExitCode = -1
	if state == nil {
		return
	}
	ws, ok := state.Sys().(syscall.WaitStatus)
	if !ok {
		res.ExitCode = state.ExitCode()
		return
	}
	if ws.Signaled() {
		res.Signal = ws.Signal()
		return
	}
	res.ExitCode = ws.ExitStatus()
}

// groupAlive reports whether any process, zombies included, is still in the
// group. EPERM means a member exists that we may not signal.
func groupAlive(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return err == nil || err == syscall.EPERM
}

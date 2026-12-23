package daemon

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mantas6/mac-scheduler/internal/logfile"
	"github.com/mantas6/mac-scheduler/internal/runner"
)

// ExitHint returns a short explanation for results that usually mean a
// setup problem rather than a failing command, or "" if there is none.
func ExitHint(res runner.Result) string {
	if res.Reason == runner.Exited && res.ExitCode == 127 {
		return "command not found? PATH comes from the login shell profile (for zsh ~/.zprofile), " +
			"not from rc files such as ~/.zshrc; set interactive = true for the unit to read those too"
	}
	return ""
}

// logRunner sends each run's output to its unit's log file and brackets it
// with start and end markers.
type logRunner struct {
	inner    runner.Runner
	dir      string
	maxBytes int64
	keep     int
	log      *slog.Logger
	now      func() time.Time
	// rotateMu serialises copy-and-truncate with the periodic rotation, so
	// two rotations of one file cannot interleave.
	rotateMu *sync.Mutex
}

var _ runner.Runner = (*logRunner)(nil)

func (r *logRunner) Start(spec runner.Spec) (runner.Process, error) {
	path := logfile.Path(r.dir, spec.Unit)
	r.rotateMu.Lock()
	_, err := logfile.Rotate(path, r.maxBytes, r.keep)
	r.rotateMu.Unlock()
	if err != nil {
		r.log.Warn("cannot rotate unit log", "unit", spec.Unit, "err", err)
	}
	f, err := logfile.Open(r.dir, spec.Unit)
	if err != nil {
		return nil, fmt.Errorf("opening log file: %w", err)
	}
	logfile.Marker(f, r.now(), "start: %s", summarize(spec.Command))
	spec.Stdout, spec.Stderr = f, f
	p, err := r.inner.Start(spec)
	if err != nil {
		logfile.Marker(f, r.now(), "failed to start: %v", err)
		f.Close()
		return nil, err
	}
	lp := &logProcess{Process: p, done: make(chan struct{})}
	go func() {
		<-p.Done()
		res := p.Result()
		msg := fmt.Sprintf("end: %s (pid %d)", res.String(), p.Pid())
		if hint := ExitHint(res); hint != "" {
			msg += "; " + hint
		}
		logfile.Marker(f, r.now(), "%s", msg)
		f.Close()
		close(lp.done)
	}()
	return lp, nil
}

// summarize keeps a marker on one line however long the script is.
func summarize(command string) string {
	const limit = 200
	s := strings.TrimSpace(command)
	first, rest, multi := strings.Cut(s, "\n")
	if multi && strings.TrimSpace(rest) != "" {
		first += " ..."
	}
	if len(first) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(first[cut]) {
			cut--
		}
		first = first[:cut] + "..."
	}
	return first
}

// logProcess delays Done until the end marker is written and the log file
// closed, so whoever waits on it sees the complete log.
type logProcess struct {
	runner.Process
	done chan struct{}
}

func (p *logProcess) Done() <-chan struct{} { return p.done }

// rotateAll checks every log in dir, the daemon's own included. The daemon
// calls it periodically because a service may run for months without a
// restart that would rotate its log.
func rotateAll(mu *sync.Mutex, dir string, maxBytes int64, keep int, log *slog.Logger) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range paths {
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if rotated, err := logfile.Rotate(p, maxBytes, keep); err != nil {
			log.Warn("cannot rotate log", "path", p, "err", err)
		} else if rotated {
			log.Info("rotated log", "path", p)
		}
	}
}

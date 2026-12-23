package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	startTimeTolerance = 2 * time.Second
	orphanStopTimeout  = 5 * time.Second
)

// Tracker records running process groups in a file so that a daemon started
// after a crash can kill what the previous one left behind. Units run in
// their own sessions, outside launchd's reach, and would otherwise survive a
// SIGKILL of the daemon and keep holding ports or files.
type Tracker struct {
	Log *slog.Logger // optional

	path  string
	mu    sync.Mutex
	procs map[int]trackedProc
}

type trackedProc struct {
	Unit      string    `json:"unit"`
	Pid       int       `json:"pid"`
	Pgid      int       `json:"pgid"`
	StartedAt time.Time `json:"started_at"`
}

// NewTracker returns a Tracker that keeps its list at path.
func NewTracker(path string) *Tracker {
	return &Tracker{path: path, procs: make(map[int]trackedProc)}
}

func (t *Tracker) add(p trackedProc) error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.procs[p.Pid] = p
	return t.saveLocked()
}

func (t *Tracker) remove(pid int) error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.procs, pid)
	return t.saveLocked()
}

func (t *Tracker) saveLocked() error {
	list := slices.SortedFunc(maps.Values(t.procs), func(a, b trackedProc) int { return cmp.Compare(a.Pid, b.Pid) })
	if list == nil {
		list = []trackedProc{}
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(t.path, append(data, '\n'))
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func (t *Tracker) logger() *slog.Logger {
	if t.Log != nil {
		return t.Log
	}
	return slog.New(slog.DiscardHandler)
}

// ReapOrphans kills the process groups recorded by a previous daemon that are
// still running, then clears the file. Call it once at startup, before any
// unit starts. A missing or corrupt file is not an error.
func (t *Tracker) ReapOrphans(ctx context.Context) error {
	log := t.logger()
	var prev []trackedProc
	switch data, err := os.ReadFile(t.path); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		log.Warn("cannot read orphan tracking file", "path", t.path, "err", err)
	default:
		if err := json.Unmarshal(data, &prev); err != nil {
			log.Warn("ignoring corrupt orphan tracking file", "path", t.path, "err", err)
			prev = nil
		}
	}

	self := syscall.Getpgrp()
	var groups []int
	for _, p := range prev {
		// Guard against kill(-1) and kill(0), which would hit far more than
		// one group, and against entries this package would never write.
		if p.Pid <= 1 || p.Pgid != p.Pid || p.Pgid == self {
			log.Warn("ignoring invalid orphan entry", "unit", p.Unit, "pid", p.Pid, "pgid", p.Pgid)
			continue
		}
		if !processAlive(p.Pid) {
			continue
		}
		started, err := processStartTime(ctx, p.Pid)
		if err != nil {
			log.Warn("cannot read process start time", "unit", p.Unit, "pid", p.Pid, "err", err)
			continue
		}
		if d := started.Sub(p.StartedAt).Abs(); d > startTimeTolerance {
			// The pid now belongs to an unrelated process.
			log.Debug("pid reused, leaving it alone", "unit", p.Unit, "pid", p.Pid)
			continue
		}
		log.Info("stopping orphaned process group", "unit", p.Unit, "pid", p.Pid)
		if err := syscall.Kill(-p.Pgid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
			log.Warn("cannot signal orphaned process group", "unit", p.Unit, "pid", p.Pid, "err", err)
		}
		groups = append(groups, p.Pgid)
	}

	ctxErr := waitGroupsGone(ctx, groups, orphanStopTimeout)
	for _, g := range groups {
		if groupAlive(g) {
			log.Warn("killing orphaned process group", "pid", g)
			syscall.Kill(-g, syscall.SIGKILL)
		}
	}

	t.mu.Lock()
	err := t.saveLocked()
	t.mu.Unlock()
	return errors.Join(ctxErr, err)
}

// waitGroupsGone polls until every group is empty, the timeout passes or ctx
// is done; only the last is an error.
func waitGroupsGone(ctx context.Context, groups []int, timeout time.Duration) error {
	if len(groups) == 0 {
		return nil
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		if !slices.ContainsFunc(groups, groupAlive) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return nil
		case <-tick.C:
		}
	}
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// processStartTime asks ps, whose lstart format is the same on darwin and
// Linux under the C locale, e.g. "Wed Dec  2 09:51:12 2026".
func processStartTime(ctx context.Context, pid int) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return time.Time{}, fmt.Errorf("ps: %w", err)
	}
	return parseLstart(string(out))
}

func parseLstart(s string) (time.Time, error) {
	return time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(s), " "), time.Local)
}

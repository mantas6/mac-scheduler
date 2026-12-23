// Package state persists per-timer bookkeeping so that runs missed while the
// machine was off or asleep can be detected on the next start.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Version is the state file format version written by this build.
const Version = 1

// ErrNewerVersion is returned by Load when the file has a version above Version.
var ErrNewerVersion = errors.New("state file written by a newer version")

// TimerState is what is remembered about one timer between daemon runs.
type TimerState struct {
	Sig        string    `json:"sig"`    // schedule signature; a change resets the anchor
	Anchor     time.Time `json:"anchor"` // every occurrence at or before this instant is settled
	FirstSeen  time.Time `json:"first_seen"`
	LastStart  time.Time `json:"last_start,omitzero"`
	LastFinish time.Time `json:"last_finish,omitzero"`
	LastMissed time.Time `json:"last_missed,omitzero"`
	LastExit   int       `json:"last_exit"`
	LastResult string    `json:"last_result,omitempty"` // "success", "failed", "skipped-overlap", "missed"
}

// Store loads and saves the state of all timers, keyed by timer name.
type Store interface {
	Load() (map[string]TimerState, error)
	Save(map[string]TimerState) error
}

var (
	_ Store = (*FileStore)(nil)
	_ Store = (*MemStore)(nil)
)

type fileFormat struct {
	Version int                   `json:"version"`
	Timers  map[string]TimerState `json:"timers"`
}

const tmpPattern = ".state-*.tmp"

// staleTmpAge guards against Load (which may run in a separate CLI process)
// deleting the temp file of a Save that is in flight in the daemon.
const staleTmpAge = time.Minute

// FileStore is a Store backed by a JSON file that is replaced atomically.
type FileStore struct {
	path string

	mu          sync.Mutex
	lastCorrupt string
}

// NewFileStore returns a FileStore for the file at path.
func NewFileStore(path string) *FileStore {
	return &FileStore{path: path}
}

// LastCorrupt returns the path the most recent Load moved an unparsable state
// file to, or "" if the last Load found no corrupt file.
func (s *FileStore) LastCorrupt() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCorrupt
}

// Load reads the state file. A missing file yields an empty map. A file that
// is not valid JSON is moved aside to "<path>.corrupt-<unix seconds>" (see
// LastCorrupt) and also yields an empty map. A file from a newer version is
// left untouched and ErrNewerVersion is returned.
func (s *FileStore) Load() (map[string]TimerState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastCorrupt = ""
	s.removeStaleTemps()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]TimerState{}, nil
		}
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%d", s.path, time.Now().Unix())
		if rerr := os.Rename(s.path, backup); rerr != nil {
			return nil, fmt.Errorf("state file %s is corrupt (%v) and could not be moved aside: %w", s.path, err, rerr)
		}
		s.lastCorrupt = backup
		return map[string]TimerState{}, nil
	}
	if f.Version > Version {
		return nil, fmt.Errorf("%s: %w (version %d, supported %d)", s.path, ErrNewerVersion, f.Version, Version)
	}
	if f.Timers == nil {
		f.Timers = map[string]TimerState{}
	}
	return f.Timers, nil
}

func (s *FileStore) removeStaleTemps() {
	dir := filepath.Dir(s.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if ok, _ := filepath.Match(tmpPattern, e.Name()); !ok || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < staleTmpAge {
			continue
		}
		os.Remove(filepath.Join(dir, e.Name()))
	}
}

// Save atomically replaces the state file with timers: it writes a temp file
// in the same directory, syncs it, renames it over the old file and then
// syncs the directory on a best-effort basis.
func (s *FileStore) Save(timers map[string]TimerState) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	f := fileFormat{Version: Version, Timers: make(map[string]TimerState, len(timers))}
	for name, ts := range timers {
		f.Timers[name] = normalize(ts)
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, tmpPattern)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	// On darwin, File.Sync issues F_FULLFSYNC, which is what makes this durable.
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	ok = true
	syncDir(dir)
	return nil
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	d.Sync()
	d.Close()
}

// normalize strips monotonic clock readings, which JSON cannot represent and
// which would make in-memory and reloaded values compare differently.
func normalize(ts TimerState) TimerState {
	ts.Anchor = ts.Anchor.Round(0)
	ts.FirstSeen = ts.FirstSeen.Round(0)
	ts.LastStart = ts.LastStart.Round(0)
	ts.LastFinish = ts.LastFinish.Round(0)
	ts.LastMissed = ts.LastMissed.Round(0)
	return ts
}

// MemStore is an in-memory Store for tests.
type MemStore struct {
	mu     sync.Mutex
	timers map[string]TimerState
	saves  int
}

// NewMemStore returns an empty MemStore.
func NewMemStore() *MemStore {
	return &MemStore{timers: map[string]TimerState{}}
}

// Load returns a copy of the last saved state.
func (m *MemStore) Load() (map[string]TimerState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.timers), nil
}

// Save stores a copy of timers, normalized the same way FileStore does.
func (m *MemStore) Save(timers map[string]TimerState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.timers = make(map[string]TimerState, len(timers))
	for name, ts := range timers {
		m.timers[name] = normalize(ts)
	}
	m.saves++
	return nil
}

// Saves reports how many times Save has been called.
func (m *MemStore) Saves() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saves
}

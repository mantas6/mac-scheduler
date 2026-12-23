// Package status defines the snapshot the daemon writes for the status
// command, and reads and writes it atomically.
package status

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Snapshot is the daemon's state as last written.
type Snapshot struct {
	Updated  time.Time `json:"updated"`
	Daemon   Daemon    `json:"daemon"`
	Services []Service `json:"services"`
	Timers   []Timer   `json:"timers"`
	Disabled []string  `json:"disabled,omitempty"` // names of units with enabled = false
}

// Daemon describes the daemon process itself.
type Daemon struct {
	Pid          int       `json:"pid"`
	Version      string    `json:"version"`
	Started      time.Time `json:"started"`
	ConfigPath   string    `json:"config_path"`
	ConfigLoaded time.Time `json:"config_loaded,omitzero"` // last successful load
	ConfigError  string    `json:"config_error,omitempty"` // why the current config is not in effect
	Shell        string    `json:"shell,omitempty"`
	ShellSource  string    `json:"shell_source,omitempty"`
	Stopping     bool      `json:"stopping,omitempty"`
}

// Service is one supervised service.
type Service struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Command     string    `json:"command,omitempty"`
	State       string    `json:"state"`
	Pid         int       `json:"pid,omitempty"`
	Since       time.Time `json:"since,omitzero"`
	Restarts    int       `json:"restarts"`
	NextAttempt time.Time `json:"next_attempt,omitzero"`
	LastResult  string    `json:"last_result,omitempty"` // such as "exit 1 after 3s"
	LastExit    *int      `json:"last_exit,omitempty"`   // -1 when killed by a signal
	LastError   string    `json:"last_error,omitempty"`  // most recent start error
}

// Timer is one scheduled timer.
type Timer struct {
	Name           string    `json:"name"`
	Description    string    `json:"description,omitempty"`
	Command        string    `json:"command,omitempty"`
	Schedule       string    `json:"schedule"` // a cron expression or "every 15m"
	Persistent     bool      `json:"persistent,omitempty"`
	Running        bool      `json:"running,omitempty"`
	Pid            int       `json:"pid,omitempty"`
	NextRun        time.Time `json:"next_run,omitzero"`
	PendingCatchup bool      `json:"pending_catchup,omitempty"`
	LastStart      time.Time `json:"last_start,omitzero"`
	LastFinish     time.Time `json:"last_finish,omitzero"`
	LastResult     string    `json:"last_result,omitempty"` // "success", "failed", "skipped-overlap" or "missed"
	LastExit       *int      `json:"last_exit,omitempty"`   // set once a run has finished
	LastMissed     time.Time `json:"last_missed,omitzero"`
}

// Write replaces the file at path with snap. Readers see either the old or
// the new file, never a partial one.
func Write(path string, snap Snapshot) error {
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	// No fsync: the snapshot is rewritten constantly and losing the last one
	// in a power cut is harmless, while F_FULLFSYNC on darwin is slow.
	_, err = f.Write(data)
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

// Read loads the snapshot at path. When the file does not exist the error
// matches fs.ErrNotExist.
func Read(path string) (*Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &snap, nil
}

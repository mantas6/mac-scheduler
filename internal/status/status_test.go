package status

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func sample() Snapshot {
	t0 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	zero, one := 0, 1
	return Snapshot{
		Updated: t0.Add(time.Minute),
		Daemon: Daemon{
			Pid: 42, Version: "1.0.0", Started: t0, ConfigPath: "/cfg/config.toml",
			ConfigLoaded: t0, Shell: "/bin/zsh", ShellSource: "dscl",
		},
		Services: []Service{{
			Name: "web", Command: "serve", State: "running", Pid: 100, Since: t0, Restarts: 2,
			LastResult: "exit 1 after 3s", LastExit: &one,
		}},
		Timers: []Timer{
			{Name: "backup", Schedule: "0 3 * * *", Persistent: true, NextRun: t0.Add(17 * time.Hour),
				LastStart: t0, LastFinish: t0.Add(time.Minute), LastResult: "success", LastExit: &zero},
			{Name: "fresh", Schedule: "every 15m", NextRun: t0.Add(15 * time.Minute)},
		},
		Disabled: []string{"old"},
	}
}

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	want := sample()
	if err := Write(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", *got, want)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode %o, want 600", perm)
	}
}

func TestAbsentValuesOmitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	if err := Write(path, sample()); err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Daemon map[string]any   `json:"daemon"`
		Timers []map[string]any `json:"timers"`
	}
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"config_error", "stopping"} {
		if _, ok := raw.Daemon[k]; ok {
			t.Errorf("daemon has %q although unset", k)
		}
	}
	fresh := raw.Timers[1]
	for _, k := range []string{"last_start", "last_finish", "last_exit", "last_result", "last_missed", "pid", "running"} {
		if _, ok := fresh[k]; ok {
			t.Errorf("never-run timer has %q: %v", k, fresh[k])
		}
	}
	if v, ok := raw.Timers[0]["last_exit"]; !ok || v != 0.0 {
		t.Errorf("exit code 0 must be kept, got %v", v)
	}
}

func TestReadMissing(t *testing.T) {
	_, err := Read(filepath.Join(t.TempDir(), "status.json"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist", err)
	}
}

func TestReadCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	os.WriteFile(path, []byte("{"), 0o600)
	_, err := Read(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), path) {
		t.Errorf("err = %v", err)
	}
}

// TestNoPartialFile has readers race a writer whose snapshots differ in
// size; a reader must never see a truncated or mixed file.
func TestNoPartialFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	if err := Write(path, Snapshot{}); err != nil {
		t.Fatal(err)
	}
	big := sample()
	for range 200 {
		big.Timers = append(big.Timers, big.Timers[0])
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var failures sync.Map
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := Read(path); err != nil {
					failures.Store(err.Error(), true)
				}
			}
		})
	}
	for i := range 300 {
		snap := Snapshot{}
		if i%2 == 0 {
			snap = big
		}
		if err := Write(path, snap); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	failures.Range(func(k, _ any) bool {
		t.Errorf("reader saw: %v", k)
		return true
	})

	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("leftover files: %v", names)
	}
}

func TestWriteFailureLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	// Renaming a file over a directory fails.
	path := filepath.Join(dir, "status.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, sample()); err == nil {
		t.Fatal("Write over a non-empty directory succeeded")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("temp file left behind: %d entries", len(entries))
	}
}

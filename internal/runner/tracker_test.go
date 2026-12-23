package runner_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
)

type entry struct {
	Unit      string    `json:"unit"`
	Pid       int       `json:"pid"`
	Pgid      int       `json:"pgid"`
	StartedAt time.Time `json:"started_at"`
}

// spawnOrphan starts a helper group the way ShellRunner would, as if a
// previous daemon had left it behind. The returned channel is closed once
// the leader is reaped, standing in for launchd reaping a real orphan.
func spawnOrphan(t *testing.T) (leader, grandchild int, started time.Time, reaped <-chan struct{}) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := pidFile(t)
	cmd := exec.Command(exe, "spawn-grandchild", f, "sleep")
	cmd.Env = append(os.Environ(), helperEnv+"=1", "GORACE=atexit_sleep_ms=0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	pid := cmd.Process.Pid
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	return pid, waitPid(t, f), started, done
}

func writeEntries(t *testing.T, path string, entries ...entry) {
	t.Helper()
	b, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readEntries(t *testing.T, path string) []entry {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries []entry
	if err := json.Unmarshal(b, &entries); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, b)
	}
	return entries
}

func TestReapOrphansKillsTrackedGroup(t *testing.T) {
	leader, gc, started, reaped := spawnOrphan(t)
	path := filepath.Join(t.TempDir(), "procs.json")
	writeEntries(t, path, entry{Unit: "web", Pid: leader, Pgid: leader, StartedAt: started})

	if err := runner.NewTracker(path).ReapOrphans(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reaped:
	case <-time.After(5 * time.Second):
		t.Fatal("leader still running after ReapOrphans")
	}
	waitGone(t, gc)
	if got := readEntries(t, path); len(got) != 0 {
		t.Errorf("file not cleared: %+v", got)
	}
}

func TestReapOrphansSparesReusedPid(t *testing.T) {
	leader, gc, started, reaped := spawnOrphan(t)
	path := filepath.Join(t.TempDir(), "procs.json")
	writeEntries(t, path, entry{Unit: "web", Pid: leader, Pgid: leader, StartedAt: started.Add(-time.Hour)})

	if err := runner.NewTracker(path).ReapOrphans(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reaped:
		t.Fatal("ReapOrphans killed a process whose start time does not match")
	case <-time.After(200 * time.Millisecond):
	}
	if gone(gc) {
		t.Fatal("ReapOrphans killed the grandchild of a process whose start time does not match")
	}
	if got := readEntries(t, path); len(got) != 0 {
		t.Errorf("file not cleared: %+v", got)
	}
}

func TestReapOrphansBadFiles(t *testing.T) {
	for name, content := range map[string]string{
		"missing": "",
		"corrupt": "{not json",
		"empty":   "",
		"invalid": `[{"unit":"x","pid":1,"pgid":1,"started_at":"2026-01-01T00:00:00Z"},{"unit":"y","pid":0,"pgid":0}]`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "procs.json")
			if name != "missing" {
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := runner.NewTracker(path).ReapOrphans(context.Background()); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(b)) != "[]" {
				t.Errorf("file = %q, want an empty list", b)
			}
		})
	}
}

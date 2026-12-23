package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/daemon"
	"github.com/mantas6/mac-scheduler/internal/lock"
	"github.com/mantas6/mac-scheduler/internal/status"
)

// isolate points every location the commands use at a temp dir and
// returns the state directory.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	return filepath.Join(home, ".local", "state", "mac-scheduler")
}

var statusNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return statusNow.Add(-d) }

func intp(n int) *int { return &n }

func sampleSnapshot() *status.Snapshot {
	return &status.Snapshot{
		Updated: ago(2 * time.Second),
		Daemon: status.Daemon{
			Pid: 4000, Version: "1.2.0", Started: ago(3*time.Hour + 12*time.Minute),
			ConfigPath: "/cfg/config.toml", ConfigLoaded: ago(time.Hour),
			Shell: "/bin/zsh", ShellSource: "dscl",
		},
		Services: []status.Service{
			{Name: "syncthing", State: "running", Pid: 4242, Since: ago(time.Hour), Restarts: 2,
				LastResult: "exit 1 after 3s", LastExit: intp(1)},
			{Name: "web", State: "backing-off", Since: ago(5 * time.Second), Restarts: 4,
				NextAttempt: statusNow.Add(8 * time.Second), LastError: "working directory: stat /nope: no such file or directory"},
		},
		Timers: []status.Timer{
			{Name: "backup", Schedule: "0 3 * * *", Persistent: true, NextRun: statusNow.Add(15 * time.Hour),
				LastStart: ago(9 * time.Hour), LastFinish: ago(9*time.Hour - time.Minute), LastResult: "success", LastExit: intp(0)},
			{Name: "fresh", Schedule: "every 15m", NextRun: statusNow.Add(14*time.Minute + 30*time.Second)},
			{Name: "mail", Schedule: "every 5m", Running: true, Pid: 4300, NextRun: statusNow.Add(5 * time.Minute),
				LastStart: ago(10 * time.Second), LastFinish: ago(5 * time.Minute), LastResult: "failed", LastExit: intp(2)},
		},
		Disabled: []string{"old", "older"},
	}
}

func renderStatus(snap *status.Snapshot, running bool, pid int) string {
	var b strings.Builder
	printStatus(&b, snap, running, pid, statusNow)
	return b.String()
}

func TestPrintStatusRunning(t *testing.T) {
	got := renderStatus(sampleSnapshot(), true, 4000)
	want := `mac-scheduler 1.2.0 is running (pid 4000, up 3h12m)
Config: /cfg/config.toml (loaded 2026-03-01 11:00:00)
Shell:  /bin/zsh (dscl)

SERVICE    STATE                      PID   SINCE   RESTARTS  LAST RESULT
syncthing  running                    4242  1h ago  2         exit 1 after 3s
web        backing-off (retry in 8s)  -     5s ago  4         -
web: last start error: working directory: stat /nope: no such file or directory

TIMER   SCHEDULE   NEXT RUN                      LAST RESULT         LAST RUN
backup  0 3 * * *  2026-03-02 03:00 (in 15h)     success             2026-03-01 03:00 (9h ago)
fresh   every 15m  2026-03-01 12:14 (in 14m30s)  never run           -
mail    every 5m   2026-03-01 12:05 (in 5m)      running (pid 4300)  2026-03-01 11:59 (10s ago)

Disabled: old, older
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintStatusNotRunning(t *testing.T) {
	snap := sampleSnapshot()
	snap.Updated = ago(2 * time.Hour)
	got := renderStatus(snap, false, 0)
	for _, s := range []string{
		"mac-scheduler is not running\n",
		"Last known status, written 2026-03-01 10:00:00 (2h ago) by pid 4000; none of it is running now.\n",
		"SERVICE    STATE        SINCE   RESTARTS  LAST RESULT\n",
		"TIMER   SCHEDULE   LAST RESULT      LAST RUN\n",
		"mail    every 5m   failed (exit 2)  2026-03-01 11:59 (10s ago)\n",
		"Disabled: old, older\n",
	} {
		if !strings.Contains(got, s) {
			t.Errorf("output lacks %q:\n%s", s, got)
		}
	}
	for _, s := range []string{"4242", "4300", "PID", "NEXT RUN", "retry", "up 3h"} {
		if strings.Contains(got, s) {
			t.Errorf("output of a stopped daemon shows %q:\n%s", s, got)
		}
	}
}

func TestPrintStatusStaleSnapshot(t *testing.T) {
	// A new daemon holds the lock but has not replaced the old snapshot yet.
	got := renderStatus(sampleSnapshot(), true, 5000)
	if !strings.HasPrefix(got, "mac-scheduler is running (pid 5000)\nLast known status") || strings.Contains(got, "4242") {
		t.Errorf("stale snapshot:\n%s", got)
	}
}

func TestPrintStatusNoSnapshot(t *testing.T) {
	if got := renderStatus(nil, false, 0); got != "mac-scheduler is not running\nNo status has been recorded.\n" {
		t.Errorf("got %q", got)
	}
	if got := renderStatus(nil, true, 77); got != "mac-scheduler is running (pid 77)\nNo status has been written yet.\n" {
		t.Errorf("got %q", got)
	}
}

func TestPrintStatusConfigError(t *testing.T) {
	snap := &status.Snapshot{
		Updated: statusNow,
		Daemon: status.Daemon{Pid: 1, Version: "dev", Started: ago(time.Minute), ConfigPath: "/cfg/config.toml",
			ConfigError: "config file /cfg/config.toml does not exist"},
		Services: []status.Service{}, Timers: []status.Timer{},
	}
	want := `mac-scheduler dev is running (pid 1, up 1m)
Config: /cfg/config.toml (never loaded)

CONFIG ERROR: no units run until it is fixed and the daemon reloaded:
  config file /cfg/config.toml does not exist
`
	if got := renderStatus(snap, true, 1); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}

	snap = sampleSnapshot()
	snap.Daemon.ConfigError = "a.toml:3:1: unknown key \"restat\"\nservice.web.command: is required"
	got := renderStatus(snap, true, 4000)
	want = "CONFIG ERROR: the last reload failed; units keep running with the previous config:\n" +
		"  a.toml:3:1: unknown key \"restat\"\n  service.web.command: is required\n\nSERVICE"
	if !strings.Contains(got, want) {
		t.Errorf("output lacks %q:\n%s", want, got)
	}
}

func TestPrintStatusStopping(t *testing.T) {
	snap := sampleSnapshot()
	snap.Daemon.Stopping = true
	if got := renderStatus(snap, true, 4000); !strings.HasPrefix(got, "mac-scheduler 1.2.0 is stopping (pid 4000)\n") {
		t.Errorf("got:\n%s", got)
	}
}

func TestTimerResult(t *testing.T) {
	cases := []struct {
		t    status.Timer
		want string
	}{
		{status.Timer{}, "never run"},
		{status.Timer{LastResult: "success", LastExit: intp(0)}, "success"},
		{status.Timer{LastResult: "failed", LastExit: intp(3)}, "failed (exit 3)"},
		{status.Timer{LastResult: "failed", LastExit: intp(-1)}, "failed"},
		{status.Timer{LastResult: "missed"}, "missed"},
		{status.Timer{LastResult: "skipped-overlap"}, "skipped (previous run still going)"},
	}
	for _, c := range cases {
		if got := timerResult(c.t); got != c.want {
			t.Errorf("timerResult(%+v) = %q, want %q", c.t, got, c.want)
		}
	}
}

func TestHumanDuration(t *testing.T) {
	cases := map[time.Duration]string{
		-time.Second:                     "0s",
		0:                                "0s",
		1500 * time.Millisecond:          "1s",
		59 * time.Second:                 "59s",
		time.Minute:                      "1m",
		5*time.Minute + 3*time.Second:    "5m3s",
		3*time.Hour + 12*time.Minute + 9: "3h12m",
		24 * time.Hour:                   "1d",
		51*time.Hour + 59*time.Minute:    "2d3h",
	}
	for d, want := range cases {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestStatusCommand(t *testing.T) {
	stateDir := isolate(t)
	code, stdout, _ := runCapture("status")
	if code != 1 || stdout != "mac-scheduler is not running\nNo status has been recorded.\n" {
		t.Errorf("no daemon: exit %d, stdout %q", code, stdout)
	}

	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	snap := sampleSnapshot()
	snap.Daemon.Pid = os.Getpid()
	if err := status.Write(daemon.StatusPath(stateDir), *snap); err != nil {
		t.Fatal(err)
	}

	code, stdout, _ = runCapture("status", "--json")
	var out struct {
		Running bool          `json:"running"`
		Daemon  status.Daemon `json:"daemon"`
		Timers  []status.Timer
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("--json output: %v\n%s", err, stdout)
	}
	if code != 1 || out.Running || out.Daemon.Pid != os.Getpid() || len(out.Timers) != 3 {
		t.Errorf("--json without daemon: exit %d, %+v", code, out)
	}

	lk, err := lock.Acquire(daemon.LockPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	defer lk.Release()
	code, stdout, _ = runCapture("status")
	if code != 0 || !strings.Contains(stdout, "is running (pid ") || !strings.Contains(stdout, "4242") {
		t.Errorf("with daemon: exit %d, stdout:\n%s", code, stdout)
	}
	code, stdout, _ = runCapture("status", "--json")
	if err := json.Unmarshal([]byte(stdout), &out); err != nil || code != 0 || !out.Running {
		t.Errorf("--json with daemon: exit %d, err %v, %s", code, err, stdout)
	}

	if code, _, _ := runCapture("status", "extra"); code != 2 {
		t.Errorf("extra argument: exit %d", code)
	}
}

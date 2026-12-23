package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/lock"
	"github.com/mantas6/mac-scheduler/internal/status"
)

const pollTimeout = 20 * time.Second

// testEnv isolates the daemon from the developer's real home, config and
// state, and returns a scratch directory for unit output.
func testEnv(t *testing.T) (dir, stateDir string) {
	t.Helper()
	dir = t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	return dir, filepath.Join(dir, "state")
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

type testDaemon struct {
	t        *testing.T
	stateDir string
	sigs     chan os.Signal
	cancel   context.CancelFunc

	done     chan struct{}
	err      error
	finished sync.Once
}

func startDaemon(t *testing.T, configPath, stateDir string) *testDaemon {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	td := &testDaemon{t: t, stateDir: stateDir, sigs: make(chan os.Signal, 4), cancel: cancel, done: make(chan struct{})}
	go func() {
		td.err = run(ctx, Options{ConfigPath: configPath, StateDir: stateDir, Version: "test"}, td.sigs)
		close(td.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-td.done:
		case <-time.After(30 * time.Second):
			t.Error("daemon did not stop after cancel")
		}
		if t.Failed() {
			b, _ := os.ReadFile(filepath.Join(LogDir(stateDir), "daemon.log"))
			t.Logf("daemon.log:\n%s", b)
		}
	})
	return td
}

// wait returns Run's result, failing the test if it does not return in time.
func (td *testDaemon) wait(timeout time.Duration) error {
	td.t.Helper()
	select {
	case <-td.done:
		return td.err
	case <-time.After(timeout):
		td.t.Fatalf("daemon still running after %s", timeout)
		return nil
	}
}

func (td *testDaemon) exited() bool {
	select {
	case <-td.done:
		return true
	default:
		return false
	}
}

// waitSnapshot polls status.json until ok accepts it.
func (td *testDaemon) waitSnapshot(desc string, ok func(*status.Snapshot) bool) *status.Snapshot {
	td.t.Helper()
	deadline := time.Now().Add(pollTimeout)
	var last *status.Snapshot
	for time.Now().Before(deadline) {
		if td.exited() {
			td.t.Fatalf("daemon exited while waiting for %s: %v", desc, td.err)
		}
		if snap, err := status.Read(StatusPath(td.stateDir)); err == nil {
			last = snap
			if ok(snap) {
				return snap
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	td.t.Fatalf("timed out waiting for %s; last snapshot: %+v", desc, last)
	return nil
}

func service(snap *status.Snapshot, name string) status.Service {
	for _, s := range snap.Services {
		if s.Name == name {
			return s
		}
	}
	return status.Service{}
}

func timerStatus(snap *status.Snapshot, name string) status.Timer {
	for _, s := range snap.Timers {
		if s.Name == name {
			return s
		}
	}
	return status.Timer{}
}

func alive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

func runningWithPid(snap *status.Snapshot, name string) bool {
	s := service(snap, name)
	return s.State == "running" && alive(s.Pid)
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

func waitLines(t *testing.T, path string, n int) {
	t.Helper()
	deadline := time.Now().Add(pollTimeout)
	for len(lines(t, path)) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%s has %q, want %d lines", path, lines(t, path), n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// serviceConfig defines a service per entry of commands, keyed by name. The
// services sleep for a bounded time so a failed test leaks nothing for long.
func serviceConfig(services map[string]string) string {
	var b strings.Builder
	b.WriteString("[daemon]\nshell = \"/bin/sh\"\n")
	for _, name := range []string{"a", "b", "c"} {
		if cmd, ok := services[name]; ok {
			fmt.Fprintf(&b, "\n[service.%s]\ncommand = %q\nrestart_delay = \"200ms\"\n", name, cmd)
		}
	}
	return b.String()
}

func TestDaemonServices(t *testing.T) {
	dir, stateDir := testEnv(t)
	aOut, bOut := filepath.Join(dir, "a.out"), filepath.Join(dir, "b.out")
	configPath := filepath.Join(dir, "config.toml")
	writeFile(t, configPath, serviceConfig(map[string]string{
		"a": "echo a1 >> " + aOut + "; exec sleep 120",
		"b": "echo b >> " + bOut + "; exec sleep 120",
	}))
	td := startDaemon(t, configPath, stateDir)

	snap := td.waitSnapshot("both services running", func(s *status.Snapshot) bool {
		return runningWithPid(s, "a") && runningWithPid(s, "b")
	})
	waitLines(t, aOut, 1)
	if snap.Daemon.Pid != os.Getpid() || snap.Daemon.Version != "test" || snap.Daemon.ConfigPath != configPath ||
		snap.Daemon.Shell != "/bin/sh" || snap.Daemon.ShellSource != "config" || snap.Daemon.ConfigError != "" || snap.Daemon.ConfigLoaded.IsZero() {
		t.Errorf("daemon status %+v", snap.Daemon)
	}
	if a := service(snap, "a"); !strings.Contains(a.Command, "echo a1") {
		t.Errorf("service a: %+v", a)
	}
	if b, _ := os.ReadFile(filepath.Join(LogDir(stateDir), "a.log")); !strings.Contains(string(b), "start: echo a1") {
		t.Errorf("a.log:\n%s", b)
	}

	t.Run("second instance", func(t *testing.T) {
		err := run(context.Background(), Options{ConfigPath: configPath, StateDir: stateDir}, nil)
		want := fmt.Sprintf("already running (pid %d)", os.Getpid())
		if err == nil || err.Error() != want {
			t.Errorf("second Run: %v, want %q", err, want)
		}
	})

	aPid, bPid := service(snap, "a").Pid, service(snap, "b").Pid
	t.Run("restart after kill", func(t *testing.T) {
		if err := syscall.Kill(aPid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		snap = td.waitSnapshot("a restarted", func(s *status.Snapshot) bool {
			a := service(s, "a")
			return runningWithPid(s, "a") && a.Pid != aPid
		})
		waitLines(t, aOut, 2)
		a := service(snap, "a")
		if a.Restarts != 1 || !strings.Contains(a.LastResult, "killed by SIGKILL") || a.LastExit == nil || *a.LastExit != -1 {
			t.Errorf("after kill: %+v", a)
		}
		aPid = a.Pid
	})

	t.Run("reload with a changed command", func(t *testing.T) {
		writeFile(t, configPath, serviceConfig(map[string]string{
			"a": "echo a2 >> " + aOut + "; exec sleep 120",
			"b": "echo b >> " + bOut + "; exec sleep 120",
		}))
		td.sigs <- syscall.SIGHUP
		snap = td.waitSnapshot("a replaced", func(s *status.Snapshot) bool {
			a := service(s, "a")
			return runningWithPid(s, "a") && a.Pid != aPid && strings.Contains(a.Command, "a2")
		})
		if got := lines(t, aOut); got[len(got)-1] != "a2" {
			t.Errorf("a.out = %q", got)
		}
		if alive(aPid) {
			t.Errorf("old process %d of a still alive", aPid)
		}
		if b := service(snap, "b"); b.Pid != bPid || !alive(bPid) {
			t.Errorf("unchanged service b was touched: pid %d -> %d", bPid, b.Pid)
		}
		if n := len(lines(t, bOut)); n != 1 {
			t.Errorf("b started %d times", n)
		}
		aPid = service(snap, "a").Pid
	})

	t.Run("reload with a broken config", func(t *testing.T) {
		loaded := snap.Daemon.ConfigLoaded
		writeFile(t, configPath, "[service.a]\ncommand = \"x\"\nrestat = \"always\"\n")
		td.sigs <- syscall.SIGHUP
		snap = td.waitSnapshot("config error", func(s *status.Snapshot) bool { return s.Daemon.ConfigError != "" })
		if !strings.Contains(snap.Daemon.ConfigError, `unknown key "restat"`) {
			t.Errorf("config error %q", snap.Daemon.ConfigError)
		}
		if !snap.Daemon.ConfigLoaded.Equal(loaded) {
			t.Errorf("config_loaded moved from %v to %v", loaded, snap.Daemon.ConfigLoaded)
		}
		if service(snap, "a").Pid != aPid || service(snap, "b").Pid != bPid || !alive(aPid) || !alive(bPid) {
			t.Errorf("services changed after a broken reload: %+v", snap.Services)
		}
	})

	t.Run("stop", func(t *testing.T) {
		td.sigs <- syscall.SIGTERM
		if err := td.wait(30 * time.Second); err != nil {
			t.Fatalf("Run returned %v", err)
		}
		for _, pid := range []int{aPid, bPid} {
			if alive(pid) {
				t.Errorf("process %d still alive after stop", pid)
			}
		}
		if pid, held, err := lock.Holder(LockPath(stateDir)); held || err != nil {
			t.Errorf("lock still held by %d (err %v)", pid, err)
		}
		snap, err := status.Read(StatusPath(stateDir))
		if err != nil {
			t.Fatal(err)
		}
		if !snap.Daemon.Stopping {
			t.Error("final snapshot does not say stopping")
		}
		for _, s := range snap.Services {
			if s.State != "stopped" || s.Pid != 0 {
				t.Errorf("final snapshot: %+v", s)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(LogDir(stateDir), "a.log")); !strings.Contains(string(b), "end: stopped after") {
			t.Errorf("a.log lacks the stop marker:\n%s", b)
		}
	})
}

func TestDaemonMissingConfig(t *testing.T) {
	dir, stateDir := testEnv(t)
	configPath := filepath.Join(dir, "config.toml")
	out := filepath.Join(dir, "c.out")
	td := startDaemon(t, configPath, stateDir)

	snap := td.waitSnapshot("missing config reported", func(s *status.Snapshot) bool { return s.Daemon.ConfigError != "" })
	if want := "config file " + configPath + " does not exist"; snap.Daemon.ConfigError != want {
		t.Errorf("config error %q, want %q", snap.Daemon.ConfigError, want)
	}
	if len(snap.Services) != 0 || len(snap.Timers) != 0 || !snap.Daemon.ConfigLoaded.IsZero() || snap.Daemon.Shell != "" {
		t.Errorf("snapshot without config: %+v", snap)
	}

	// A config that parses but names a shell that does not exist is a
	// config error too.
	writeFile(t, configPath, "[daemon]\nshell = \""+filepath.Join(dir, "nosh")+"\"\n")
	td.sigs <- syscall.SIGHUP
	snap = td.waitSnapshot("shell error reported", func(s *status.Snapshot) bool {
		return strings.Contains(s.Daemon.ConfigError, "configured shell")
	})

	writeFile(t, configPath, serviceConfig(map[string]string{"c": "echo c >> " + out + "; exec sleep 120"})+
		"\n[timer.off]\ncommand = \"true\"\nevery = \"1h\"\nenabled = false\n")
	td.sigs <- syscall.SIGHUP
	snap = td.waitSnapshot("service started after reload", func(s *status.Snapshot) bool { return runningWithPid(s, "c") })
	waitLines(t, out, 1)
	if snap.Daemon.ConfigError != "" || snap.Daemon.ConfigLoaded.IsZero() || snap.Daemon.Shell != "/bin/sh" {
		t.Errorf("daemon status after reload: %+v", snap.Daemon)
	}
	if len(snap.Disabled) != 1 || snap.Disabled[0] != "off" {
		t.Errorf("disabled = %q", snap.Disabled)
	}
}

func TestDaemonTimer(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a 10s timer")
	}
	dir, stateDir := testEnv(t)
	out := filepath.Join(dir, "tick.out")
	configPath := filepath.Join(dir, "config.toml")
	writeFile(t, configPath, "[daemon]\nshell = \"/bin/sh\"\n\n[timer.tick]\ncommand = \"echo tick >> "+out+"; echo to-the-log\"\nevery = \"10s\"\n")
	td := startDaemon(t, configPath, stateDir)

	snap := td.waitSnapshot("timer scheduled", func(s *status.Snapshot) bool { return !timerStatus(s, "tick").NextRun.IsZero() })
	if tm := timerStatus(snap, "tick"); tm.Schedule != "every 10s" || tm.LastExit != nil || !tm.LastStart.IsZero() {
		t.Errorf("before the first run: %+v", tm)
	}

	snap = td.waitSnapshot("first run finished", func(s *status.Snapshot) bool { return timerStatus(s, "tick").LastResult != "" })
	tm := timerStatus(snap, "tick")
	if tm.LastResult != "success" || tm.LastExit == nil || *tm.LastExit != 0 || tm.LastStart.IsZero() || tm.LastFinish.IsZero() || tm.Running {
		t.Errorf("after the first run: %+v", tm)
	}
	if got := lines(t, out); len(got) != 1 || got[0] != "tick" {
		t.Errorf("tick.out = %q", got)
	}
	b, err := os.ReadFile(filepath.Join(LogDir(stateDir), "tick.log"))
	if err != nil {
		t.Fatal(err)
	}
	log := string(b)
	start, output, end := strings.Index(log, "start: echo tick"), strings.Index(log, "to-the-log\n"), strings.Index(log, "end: exit 0 after")
	if start < 0 || output < start || end < output {
		t.Errorf("tick.log:\n%s", log)
	}
}

// TestDaemonSecondStopSignal uses a service that ignores SIGTERM, so
// shutdown would wait for its stop timeout; a second signal cuts it short.
func TestDaemonSecondStopSignal(t *testing.T) {
	dir, stateDir := testEnv(t)
	configPath := filepath.Join(dir, "config.toml")
	writeFile(t, configPath, "[daemon]\nshell = \"/bin/sh\"\n\n[service.stubborn]\n"+
		"command = \"trap '' TERM; while :; do sleep 1; done\"\nstop_timeout = \"20s\"\n")
	td := startDaemon(t, configPath, stateDir)
	snap := td.waitSnapshot("service running", func(s *status.Snapshot) bool { return runningWithPid(s, "stubborn") })
	pid := service(snap, "stubborn").Pid
	t.Cleanup(func() {
		// Whatever the outcome, take the group down and wait for the runner
		// to record that, so nothing writes into the temp dir afterwards.
		syscall.Kill(-pid, syscall.SIGKILL)
		deadline := time.Now().Add(pollTimeout)
		for time.Now().Before(deadline) {
			b, _ := os.ReadFile(filepath.Join(stateDir, "procs.json"))
			l, _ := os.ReadFile(filepath.Join(LogDir(stateDir), "stubborn.log"))
			if !strings.Contains(string(b), strconv.Itoa(pid)) && strings.Contains(string(l), "end:") {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})

	td.sigs <- syscall.SIGTERM
	td.waitSnapshot("stopping", func(s *status.Snapshot) bool {
		return s.Daemon.Stopping && service(s, "stubborn").State == "stopping"
	})
	td.sigs <- syscall.SIGINT
	err := td.wait(5 * time.Second)
	if err == nil || !strings.Contains(err.Error(), "second") {
		t.Errorf("Run returned %v, want a second-signal error", err)
	}
	if !alive(pid) {
		t.Errorf("service %d was not left running", pid)
	}
	if _, held, _ := lock.Holder(LockPath(stateDir)); held {
		t.Error("lock still held")
	}
}

func TestRestartOnlyChanges(t *testing.T) {
	old := defaultSettings()
	cur := old
	cur.Interactive = !old.Interactive
	if keys := restartOnlyChanges(old, cur); len(keys) != 0 {
		t.Errorf("interactive reported as needing a restart: %q", keys)
	}
	cur.Shell = "/bin/zsh"
	cur.LogKeep++
	cur.CatchupDelay += time.Second
	if got := strings.Join(restartOnlyChanges(old, cur), ","); got != "shell,log_keep,catchup_delay" {
		t.Errorf("keys = %q", got)
	}
}

package main

import (
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/daemon"
	"github.com/mantas6/mac-scheduler/internal/lock"
)

// fakeDaemon holds the daemon lock in this process and catches the SIGHUP
// that reload sends to the lock holder.
func fakeDaemon(t *testing.T, stateDir string) <-chan os.Signal {
	t.Helper()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(hup) })
	lk, err := lock.Acquire(daemon.LockPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lk.Release() })
	return hup
}

func TestReloadInvalidConfig(t *testing.T) {
	hup := fakeDaemon(t, isolate(t))
	path := writeConfig(t, "[service.web]\nrestart = \"always\"\n")
	code, stdout, stderr := runCapture("reload", "--config", path)
	if code != 1 || stdout != "" {
		t.Errorf("exit %d, stdout %q", code, stdout)
	}
	if !strings.Contains(stderr, "service.web.command: is required") || !strings.Contains(stderr, "has 1 problem") {
		t.Errorf("stderr %q", stderr)
	}
	select {
	case <-hup:
		t.Error("daemon was signalled despite an invalid config")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestReloadNotRunning(t *testing.T) {
	isolate(t)
	path := writeConfig(t, "[service.web]\ncommand = \"true\"\n")
	code, stdout, stderr := runCapture("reload", "--config", path)
	if code != 1 || stdout != "" || stderr != "mac-scheduler reload: the daemon is not running\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestReloadSignalsDaemon(t *testing.T) {
	hup := fakeDaemon(t, isolate(t))
	path := writeConfig(t, "[service.web]\ncommand = \"true\"\n")
	code, stdout, stderr := runCapture("reload", "--config", path)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "to reload") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	select {
	case <-hup:
	case <-time.After(10 * time.Second):
		t.Error("no SIGHUP received")
	}
}

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/daemon"
)

func setupLogs(t *testing.T) string {
	t.Helper()
	logDir := daemon.LogDir(isolate(t))
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var web strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&web, "web line %d\n", i)
	}
	writeFile(t, filepath.Join(logDir, "web.log"), web.String())
	writeFile(t, filepath.Join(logDir, "backup.log"), "backup ran\n")
	writeFile(t, filepath.Join(logDir, "daemon.log"), "daemon started\nconfig applied\n")
	return logDir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLogsUnit(t *testing.T) {
	setupLogs(t)
	code, stdout, stderr := runCapture("logs", "web")
	got := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if code != 0 || stderr != "" || len(got) != 50 || got[0] != "web line 11" || got[49] != "web line 60" {
		t.Errorf("exit %d, stderr %q, %d lines: first %q", code, stderr, len(got), got[0])
	}
	code, stdout, _ = runCapture("logs", "-n", "2", "web")
	if code != 0 || stdout != "web line 59\nweb line 60\n" {
		t.Errorf("-n 2: exit %d, %q", code, stdout)
	}
}

func TestLogsDaemon(t *testing.T) {
	setupLogs(t)
	code, stdout, stderr := runCapture("logs")
	if code != 0 || stderr != "" || stdout != "daemon started\nconfig applied\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestLogsUnknownUnit(t *testing.T) {
	setupLogs(t)
	for _, unit := range []string{"nope", "../logs/web", ".hidden"} {
		code, stdout, stderr := runCapture("logs", unit)
		want := fmt.Sprintf("mac-scheduler logs: no log for unit %q; units with logs: backup, web\n", unit)
		if code != 1 || stdout != "" || stderr != want {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", unit, code, stdout, stderr)
		}
	}
}

func TestLogsConfiguredUnitWithoutLog(t *testing.T) {
	setupLogs(t)
	cfgDir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "mac-scheduler")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(cfgDir, "config.toml"), "[timer.later]\ncommand = \"true\"\nevery = \"1h\"\n")
	code, stdout, stderr := runCapture("logs", "later")
	if code != 0 || stdout != "" || !strings.Contains(stderr, "later has not written a log yet") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestLogsUsage(t *testing.T) {
	setupLogs(t)
	for _, args := range [][]string{{"logs", "a", "b"}, {"logs", "-n", "-1"}, {"logs", "--bogus"}} {
		if code, _, _ := runCapture(args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}

// syncBuffer is written by Follow while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestLogsFollow(t *testing.T) {
	logDir := setupLogs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out syncBuffer
	var errOut bytes.Buffer
	done := make(chan int)
	go func() { done <- logs(ctx, []string{"-f", "-n", "1", "web"}, &out, &errOut) }()

	waitFor := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(out.String(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("output %q lacks %q", out.String(), want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFor("web line 60\n")
	// Follow starts at the size it sees first; give it a moment to look.
	time.Sleep(100 * time.Millisecond)
	f, err := os.OpenFile(filepath.Join(logDir, "web.log"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("appended later\n")
	f.Close()
	waitFor("appended later\n")

	cancel()
	select {
	case code := <-done:
		if code != 0 || errOut.Len() != 0 {
			t.Errorf("exit %d, stderr %q", code, errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("logs -f did not stop when cancelled")
	}
	if got := out.String(); got != "web line 60\nappended later\n" {
		t.Errorf("output %q", got)
	}
}

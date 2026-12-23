package main

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func execConfig(t *testing.T, workDir string) string {
	t.Helper()
	isolate(t)
	return writeConfig(t, `
[daemon]
shell = "/bin/sh"

[timer.ok]
command = "echo to-stdout; echo to-stderr >&2"
every = "1h"

[timer.fail]
command = "exit 3"
every = "1h"
enabled = false

[service.where]
command = 'pwd; echo "greeting=$GREETING"; echo "leak=${MAC_SCHEDULER_TEST_LEAK:-unset}"'
working_dir = "`+workDir+`"
env = { GREETING = "hello there" }

[service.selfkill]
command = "kill -TERM $$"

[service.missing]
command = "no-such-command-for-mac-scheduler-tests"
`)
}

func TestExecSuccess(t *testing.T) {
	path := execConfig(t, t.TempDir())
	code, stdout, stderr := runCapture("exec", "--config", path, "ok")
	if code != 0 || stdout != "to-stdout\n" || stderr != "to-stderr\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestExecFailure(t *testing.T) {
	path := execConfig(t, t.TempDir())
	// Disabled units can still be run by hand.
	if code, _, stderr := runCapture("exec", "--config", path, "fail"); code != 3 || stderr != "" {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	code, _, stderr := runCapture("exec", "--config", path, "missing")
	if code != 127 || !strings.Contains(stderr, "command not found?") || !strings.Contains(stderr, "interactive = true") {
		t.Errorf("missing command: exit %d, stderr %q", code, stderr)
	}
	if code, _, _ := runCapture("exec", "--config", path, "selfkill"); code != 128+int(syscall.SIGTERM) {
		t.Errorf("killed by SIGTERM: exit %d, want %d", code, 128+int(syscall.SIGTERM))
	}
}

func TestExecEnvAndWorkingDir(t *testing.T) {
	work := t.TempDir()
	path := execConfig(t, work)
	t.Setenv("MAC_SCHEDULER_TEST_LEAK", "1")
	code, stdout, stderr := runCapture("exec", "--config", path, "where")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 3 {
		t.Fatalf("stdout %q", stdout)
	}
	resolved, _ := filepath.EvalSymlinks(work)
	if lines[0] != work && lines[0] != resolved {
		t.Errorf("pwd = %q, want %q", lines[0], work)
	}
	if lines[1] != "greeting=hello there" {
		t.Errorf("env not applied: %q", lines[1])
	}
	// The terminal's environment is not passed through, as under launchd.
	if lines[2] != "leak=unset" {
		t.Errorf("terminal environment leaked: %q", lines[2])
	}
}

func TestExecUnknownUnit(t *testing.T) {
	path := execConfig(t, t.TempDir())
	code, stdout, stderr := runCapture("exec", "--config", path, "nope")
	want := `mac-scheduler exec: no unit named "nope" in ` + path + "; units: fail, ok, missing, selfkill, where\n"
	if code != 1 || stdout != "" || stderr != want {
		t.Errorf("exit %d, stdout %q, stderr:\n%s\nwant:\n%s", code, stdout, stderr, want)
	}
}

func TestExecStartFailure(t *testing.T) {
	path := execConfig(t, filepath.Join(t.TempDir(), "gone"))
	code, _, stderr := runCapture("exec", "--config", path, "where")
	if code != 1 || !strings.Contains(stderr, "failed to start: working directory") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestExecUsage(t *testing.T) {
	isolate(t)
	if code, _, _ := runCapture("exec"); code != 2 {
		t.Errorf("no unit: exit %d, want 2", code)
	}
	if code, _, _ := runCapture("exec", "a", "b"); code != 2 {
		t.Errorf("two units: exit %d, want 2", code)
	}
	code, _, stderr := runCapture("exec", "--config", filepath.Join(t.TempDir(), "does-not-exist.toml"), "x")
	if code != 1 || !strings.Contains(stderr, "does not exist") {
		t.Errorf("missing config: exit %d, stderr %q", code, stderr)
	}
}

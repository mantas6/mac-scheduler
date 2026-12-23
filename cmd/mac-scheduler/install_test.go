package main

import (
	"bytes"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallPrint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{"install", "--print", "--bin", "/Users/example/bin/mac-scheduler"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"<string>local.mac-scheduler</string>",
		"<string>/Users/example/bin/mac-scheduler</string>",
		"<string>" + filepath.Join(home, ".config", "mac-scheduler", "config.toml") + "</string>",
		"<string>" + filepath.Join(home, ".local", "state", "mac-scheduler", "logs", "launchd.log") + "</string>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("plist lacks %s\n%s", want, out)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(home, "*")); len(matches) != 0 {
		t.Errorf("--print created files: %v", matches)
	}
}

func TestLaunchdCommandsNeedMacOS(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("would change the real launchd domain")
	}
	t.Setenv("HOME", t.TempDir())
	for _, cmd := range []string{"install", "uninstall", "restart"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{cmd}, &stdout, &stderr); code != 1 {
			t.Errorf("%s: exit %d, want 1", cmd, code)
		}
		if !strings.Contains(stderr.String(), "mac-scheduler "+cmd+": ") || !strings.Contains(stderr.String(), "macOS") {
			t.Errorf("%s: stderr = %q", cmd, stderr.String())
		}
	}
}

func TestLaunchdCommandsRejectArguments(t *testing.T) {
	for _, cmd := range []string{"install", "uninstall", "restart"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{cmd, "extra"}, &stdout, &stderr); code != 2 {
			t.Errorf("%s extra: exit %d, want 2", cmd, code)
		}
	}
}

package main

import (
	"bytes"
	"strings"
	"testing"
)

func runCapture(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"-h"}, {"--help"}, {"help"}} {
		code, stdout, stderr := runCapture(args...)
		if code != 0 {
			t.Errorf("%q: exit %d, want 0", args, code)
		}
		if stderr != "" {
			t.Errorf("%q: unexpected stderr %q", args, stderr)
		}
		if !strings.HasPrefix(stdout, "Usage: mac-scheduler") {
			t.Errorf("%q: stdout does not start with usage:\n%s", args, stdout)
		}
		for _, c := range commands {
			if !strings.Contains(stdout, "  "+c.name+" ") || !strings.Contains(stdout, c.summary) {
				t.Errorf("%q: usage does not list %q", args, c.name)
			}
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	code, stdout, stderr := runCapture("frobnicate")
	if code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("unexpected stdout %q", stdout)
	}
	if !strings.Contains(stderr, `unknown command "frobnicate"`) || !strings.Contains(stderr, "Usage: mac-scheduler") {
		t.Errorf("stderr lacks error or usage:\n%s", stderr)
	}
}

func TestUnknownGlobalFlag(t *testing.T) {
	code, stdout, stderr := runCapture("-nope")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "Usage: mac-scheduler") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestVersion(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })

	version = "1.2.3"
	code, stdout, stderr := runCapture("version")
	if code != 0 || stdout != "mac-scheduler 1.2.3\n" || stderr != "" {
		t.Errorf("version = (%d, %q, %q)", code, stdout, stderr)
	}

	version = "dev"
	code, stdout, _ = runCapture("version")
	if code != 0 || !strings.HasPrefix(stdout, "mac-scheduler ") || strings.TrimSpace(strings.TrimPrefix(stdout, "mac-scheduler ")) == "" {
		t.Errorf("dev version = (%d, %q)", code, stdout)
	}

	if code, _, _ := runCapture("version", "extra"); code != 2 {
		t.Errorf("version with argument: exit %d, want 2", code)
	}
}

func TestHelpCommand(t *testing.T) {
	code, stdout, stderr := runCapture("help", "version")
	if code != 0 || !strings.Contains(stdout, "Usage: mac-scheduler version") || stderr != "" {
		t.Errorf("help version = (%d, %q, %q)", code, stdout, stderr)
	}
	code, _, stderr = runCapture("help", "nope")
	if code != 2 || !strings.Contains(stderr, `unknown command "nope"`) {
		t.Errorf("help nope = (%d, %q)", code, stderr)
	}
}

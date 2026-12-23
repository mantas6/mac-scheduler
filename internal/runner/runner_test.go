package runner_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/shell"
)

var sh = shell.Shell{Path: "/bin/sh", Family: shell.FamilyPOSIX}

// newRunner uses a temp HOME so the login shell never reads real dotfiles.
func newRunner(t *testing.T) *runner.ShellRunner {
	return &runner.ShellRunner{
		Shell:   sh,
		BaseEnv: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")},
	}
}

func newSpec(t *testing.T, command string) runner.Spec {
	return runner.Spec{
		Unit:    t.Name(),
		Command: command,
		Dir:     t.TempDir(),
		// The race runtime otherwise sleeps 1s when a helper exits.
		Env: map[string]string{helperEnv: "1", "GORACE": "atexit_sleep_ms=0"},
	}
}

func start(t *testing.T, r runner.Runner, spec runner.Spec) runner.Process {
	t.Helper()
	p, err := r.Start(spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		select {
		case <-p.Done():
		default:
			syscall.Kill(-p.Pid(), syscall.SIGKILL)
		}
	})
	return p
}

func wait(t *testing.T, p runner.Process) runner.Result {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("process %d not done within 5s", p.Pid())
	}
	res := p.Result()
	// Done promises the whole group is gone, zombies included.
	if err := syscall.Kill(-p.Pid(), 0); err != syscall.ESRCH {
		t.Errorf("process group %d still exists after Done: kill: %v", p.Pid(), err)
	}
	return res
}

func TestExitClassification(t *testing.T) {
	tests := []struct {
		name     string
		command  func(t *testing.T) string
		code     int
		signal   syscall.Signal
		success  bool
		hasError bool
	}{
		{"exit 0", func(*testing.T) string { return "exit 0" }, 0, 0, true, false},
		{"shell exit 7", func(*testing.T) string { return "exit 7" }, 7, 0, false, false},
		{"helper exit 3", func(t *testing.T) string { return "exec " + helperCommand(t, "exit", "3") }, 3, 0, false, false},
		{"not exec'd helper exit 4", func(t *testing.T) string { return helperCommand(t, "exit", "4") + "; exit $?" }, 4, 0, false, false},
		{"killed by SIGTERM", func(*testing.T) string { return "kill -TERM $$" }, -1, syscall.SIGTERM, false, false},
		{"killed by SIGKILL", func(*testing.T) string { return "kill -KILL $$" }, -1, syscall.SIGKILL, false, false},
		{"command not found", func(*testing.T) string { return "definitely-not-a-command-xyz" }, 127, 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := wait(t, start(t, newRunner(t), newSpec(t, tt.command(t))))
			if res.ExitCode != tt.code || res.Signal != tt.signal || res.Reason != runner.Exited {
				t.Fatalf("got exit %d signal %v reason %v, want exit %d signal %v reason exited",
					res.ExitCode, res.Signal, res.Reason, tt.code, tt.signal)
			}
			if res.Success() != tt.success {
				t.Errorf("Success = %v, want %v", res.Success(), tt.success)
			}
			if res.Err != nil {
				t.Errorf("Err = %v", res.Err)
			}
			if res.Pid <= 0 || res.StartedAt.IsZero() || res.EndedAt.Before(res.StartedAt) {
				t.Errorf("bad bookkeeping: %+v", res)
			}
			if res.Unit != t.Name() {
				t.Errorf("Unit = %q, want %q", res.Unit, t.Name())
			}
		})
	}
}

func TestStop(t *testing.T) {
	p := start(t, newRunner(t), newSpec(t, "exec "+helperCommand(t, "sleep")))
	p.Stop()
	p.Stop() // idempotent
	res := wait(t, p)
	if res.Reason != runner.Stopped || res.Signal != syscall.SIGTERM {
		t.Fatalf("got %v (reason %v, signal %v), want stopped by SIGTERM", res, res.Reason, res.Signal)
	}
	p.Stop() // after Done
}

func TestStopCustomSignal(t *testing.T) {
	f := pidFile(t)
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	spec := newSpec(t, "exec "+helperCommand(t, "report-signal", f))
	spec.StopSignal = syscall.SIGINT
	spec.Stdout = out
	p := start(t, newRunner(t), spec)
	waitPid(t, f)
	p.Stop()
	if res := wait(t, p); res.Reason != runner.Stopped {
		t.Errorf("Reason = %v, want stopped", res.Reason)
	}
	got, _ := os.ReadFile(out.Name())
	if want := strconv.Itoa(int(syscall.SIGINT)); string(got) != want {
		t.Fatalf("helper received signal %q, want %s", got, want)
	}
}

func TestStopEscalatesToKill(t *testing.T) {
	tests := []struct {
		name    string
		command func(t *testing.T, pidfile string) string
	}{
		// The leader itself ignores SIGTERM.
		{"leader", func(t *testing.T, f string) string { return "exec " + helperCommand(t, "ignore-term", f) }},
		// The leader dies from SIGTERM at once; its child ignores it and must
		// still be killed when the same deadline passes.
		{"child of dead leader", func(t *testing.T, f string) string { return helperCommand(t, "ignore-term", f) + " & wait" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := pidFile(t)
			spec := newSpec(t, tt.command(t, f))
			spec.StopTimeout = 200 * time.Millisecond
			p := start(t, newRunner(t), spec)
			pid := waitPid(t, f)
			begin := time.Now()
			p.Stop()
			res := wait(t, p)
			if elapsed := time.Since(begin); elapsed < spec.StopTimeout {
				t.Errorf("done after %v, before the %v stop timeout", elapsed, spec.StopTimeout)
			}
			if res.Reason != runner.Stopped {
				t.Errorf("Reason = %v, want stopped", res.Reason)
			}
			if pid == p.Pid() && res.Signal != syscall.SIGKILL {
				t.Errorf("Signal = %v, want SIGKILL", res.Signal)
			}
			waitGone(t, pid)
		})
	}
}

func TestStopKillsGrandchild(t *testing.T) {
	f := pidFile(t)
	p := start(t, newRunner(t), newSpec(t, "exec "+helperCommand(t, "spawn-grandchild", f, "sleep")))
	gc := waitPid(t, f)
	p.Stop()
	if res := wait(t, p); res.Reason != runner.Stopped {
		t.Errorf("Reason = %v, want stopped", res.Reason)
	}
	waitGone(t, gc)
}

func TestLeftoverGrandchildCleanedUp(t *testing.T) {
	f := pidFile(t)
	p := start(t, newRunner(t), newSpec(t, "exec "+helperCommand(t, "spawn-grandchild", f, "exit")))
	gc := waitPid(t, f)
	res := wait(t, p)
	if !res.Success() {
		t.Errorf("got %v, want success: the leader exited 0 on its own", res)
	}
	waitGone(t, gc)
}

func TestHoldStdoutDoesNotBlockDone(t *testing.T) {
	for _, group := range []string{"same", "setsid"} {
		t.Run(group, func(t *testing.T) {
			f := pidFile(t)
			var out bytes.Buffer
			spec := newSpec(t, "exec "+helperCommand(t, "hold-stdout", f, group))
			spec.Stdout = &out
			begin := time.Now()
			p := start(t, newRunner(t), spec)
			gc := waitPid(t, f)
			if group == "setsid" {
				t.Cleanup(func() { syscall.Kill(-gc, syscall.SIGKILL) })
			}
			res := wait(t, p)
			if elapsed := time.Since(begin); elapsed > 4*time.Second {
				t.Errorf("Done after %v, want about the 2s WaitDelay", elapsed)
			}
			if !res.Success() || res.Err != nil {
				t.Errorf("got %v (err %v), want success", res, res.Err)
			}
			if !strings.Contains(out.String(), "hello from leader") {
				t.Errorf("stdout = %q", out.String())
			}
			if group == "same" {
				waitGone(t, gc)
			}
		})
	}
}

func TestTimeout(t *testing.T) {
	spec := newSpec(t, "exec "+helperCommand(t, "sleep"))
	spec.Timeout = 300 * time.Millisecond
	begin := time.Now()
	res := wait(t, start(t, newRunner(t), spec))
	if res.Reason != runner.TimedOut || res.Signal != syscall.SIGTERM {
		t.Fatalf("got %v (reason %v, signal %v), want timed out by SIGTERM", res, res.Reason, res.Signal)
	}
	if elapsed := time.Since(begin); elapsed < spec.Timeout {
		t.Errorf("done after %v, before the timeout", elapsed)
	}
}

func TestStartErrors(t *testing.T) {
	t.Run("missing dir", func(t *testing.T) {
		spec := newSpec(t, "true")
		spec.Dir = filepath.Join(t.TempDir(), "missing")
		if p, err := newRunner(t).Start(spec); err == nil {
			t.Fatalf("Start succeeded with pid %d", p.Pid())
		}
	})
	t.Run("dir is a file", func(t *testing.T) {
		spec := newSpec(t, "true")
		spec.Dir = filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(spec.Dir, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if p, err := newRunner(t).Start(spec); err == nil {
			t.Fatalf("Start succeeded with pid %d", p.Pid())
		}
	})
	t.Run("missing shell", func(t *testing.T) {
		r := newRunner(t)
		r.Shell = shell.Shell{Path: filepath.Join(t.TempDir(), "sh"), Family: shell.FamilyPOSIX}
		if p, err := r.Start(newSpec(t, "true")); err == nil {
			t.Fatalf("Start succeeded with pid %d", p.Pid())
		}
	})
}

func TestEnvAndOutputFiles(t *testing.T) {
	for _, family := range []shell.Family{shell.FamilyPOSIX, shell.FamilyOther} {
		t.Run(family.String(), func(t *testing.T) {
			r := newRunner(t)
			r.Shell.Family = family
			home := strings.TrimPrefix(r.BaseEnv[0], "HOME=")
			dir := t.TempDir()
			stdout, err := os.Create(filepath.Join(dir, "out"))
			if err != nil {
				t.Fatal(err)
			}
			defer stdout.Close()
			stderr, err := os.Create(filepath.Join(dir, "err"))
			if err != nil {
				t.Fatal(err)
			}
			defer stderr.Close()

			spec := newSpec(t, `printf '%s|%s' "$GREETING" "$PWD"; echo oops >&2`)
			spec.Dir = ""
			spec.Env = map[string]string{"GREETING": `hi "there"`}
			spec.Stdout, spec.Stderr = stdout, stderr
			if res := wait(t, start(t, r, spec)); !res.Success() {
				t.Fatalf("got %v", res)
			}
			got, _ := os.ReadFile(stdout.Name())
			if want := `hi "there"|` + home; string(got) != want {
				t.Errorf("stdout = %q, want %q", got, want)
			}
			if got, _ := os.ReadFile(stderr.Name()); string(got) != "oops\n" {
				t.Errorf("stderr = %q", got)
			}
		})
	}
}

func TestTrackerFollowsProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "procs.json")
	r := newRunner(t)
	r.Tracker = runner.NewTracker(path)
	p := start(t, r, newSpec(t, "exec "+helperCommand(t, "sleep")))

	var entries []struct {
		Unit      string    `json:"unit"`
		Pid       int       `json:"pid"`
		Pgid      int       `json:"pgid"`
		StartedAt time.Time `json:"started_at"`
	}
	read := func() {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		entries = nil
		if err := json.Unmarshal(b, &entries); err != nil {
			t.Fatalf("procs.json: %v\n%s", err, b)
		}
	}
	read()
	if len(entries) != 1 || entries[0].Pid != p.Pid() || entries[0].Pgid != p.Pid() ||
		entries[0].Unit != t.Name() || entries[0].StartedAt.IsZero() {
		t.Fatalf("entries = %+v, want one for pid %d", entries, p.Pid())
	}
	p.Stop()
	wait(t, p)
	read()
	if len(entries) != 0 {
		t.Fatalf("entries after exit = %+v", entries)
	}
}

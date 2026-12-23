package daemon

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/runner/runnertest"
)

var markerTime = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func newLogRunner(t *testing.T, inner runner.Runner) *logRunner {
	return &logRunner{
		inner:    inner,
		dir:      t.TempDir(),
		maxBytes: 1 << 20,
		keep:     2,
		log:      slog.New(slog.DiscardHandler),
		now:      func() time.Time { return markerTime },
		rotateMu: &sync.Mutex{},
	}
}

func startFake(t *testing.T, lr *logRunner, fake *runnertest.Fake, spec runner.Spec) (runner.Process, *runnertest.FakeProc) {
	t.Helper()
	p, err := lr.Start(spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return p, <-fake.Starts
}

func waitDone(t *testing.T, p runner.Process) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("process not done")
	}
}

func readLog(t *testing.T, lr *logRunner, unit string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(lr.dir, unit+".log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLogRunnerMarkers(t *testing.T) {
	fake := runnertest.NewFake()
	lr := newLogRunner(t, fake)
	p, fp := startFake(t, lr, fake, runner.Spec{Unit: "web", Command: "serve --port 8080\n"})

	f, ok := fp.Spec.Stdout.(*os.File)
	if !ok || fp.Spec.Stderr != fp.Spec.Stdout {
		t.Fatalf("Stdout %T, Stderr %T: want the same *os.File", fp.Spec.Stdout, fp.Spec.Stderr)
	}
	if f.Name() != filepath.Join(lr.dir, "web.log") {
		t.Errorf("log file %s", f.Name())
	}
	f.Write([]byte("hello from the child\n"))
	if p.Pid() != fp.Pid() {
		t.Errorf("Pid %d, want %d", p.Pid(), fp.Pid())
	}
	fp.Exit(3)
	waitDone(t, p)
	if p.Result().ExitCode != 3 {
		t.Errorf("Result %+v", p.Result())
	}

	want := "--- 2026-03-01T10:00:00Z start: serve --port 8080 ---\n" +
		"hello from the child\n"
	got := readLog(t, lr, "web")
	if !strings.HasPrefix(got, want) {
		t.Fatalf("log:\n%s\nwant prefix:\n%s", got, want)
	}
	end := regexp.MustCompile(`^--- 2026-03-01T10:00:00Z end: exit 3 after \S+ \(pid \d+\) ---\n$`)
	if rest := strings.TrimPrefix(got, want); !end.MatchString(rest) {
		t.Errorf("end marker %q", rest)
	}
	if strings.Contains(got, "not found") {
		t.Errorf("hint on exit 3:\n%s", got)
	}
	if _, err := f.Write([]byte("x")); err == nil {
		t.Error("log file still open after Done")
	}
}

func TestLogRunnerAppendsAcrossRuns(t *testing.T) {
	fake := runnertest.NewFake()
	lr := newLogRunner(t, fake)
	for range 2 {
		p, fp := startFake(t, lr, fake, runner.Spec{Unit: "job", Command: "true"})
		fp.Exit(0)
		waitDone(t, p)
	}
	if n := strings.Count(readLog(t, lr, "job"), "start: true"); n != 2 {
		t.Errorf("%d start markers, want 2", n)
	}
}

func TestLogRunnerNotFoundHint(t *testing.T) {
	fake := runnertest.NewFake()
	lr := newLogRunner(t, fake)
	p, fp := startFake(t, lr, fake, runner.Spec{Unit: "job", Command: "nosuchcmd"})
	fp.Exit(127)
	waitDone(t, p)
	got := readLog(t, lr, "job")
	for _, s := range []string{"end: exit 127", "command not found?", "~/.zprofile", "interactive = true"} {
		if !strings.Contains(got, s) {
			t.Errorf("log lacks %q:\n%s", s, got)
		}
	}
	if strings.Count(got, "\n") != 2 {
		t.Errorf("hint is not part of the single end marker line:\n%s", got)
	}
}

func TestLogRunnerStartError(t *testing.T) {
	fake := runnertest.NewFake()
	fake.StartErr = func(runner.Spec) error { return errors.New("working directory: no such file") }
	lr := newLogRunner(t, fake)
	_, err := lr.Start(runner.Spec{Unit: "job", Command: "true"})
	if err == nil || !strings.Contains(err.Error(), "working directory") {
		t.Fatalf("err = %v", err)
	}
	want := "--- 2026-03-01T10:00:00Z start: true ---\n" +
		"--- 2026-03-01T10:00:00Z failed to start: working directory: no such file ---\n"
	if got := readLog(t, lr, "job"); got != want {
		t.Errorf("log:\n%s\nwant:\n%s", got, want)
	}
}

func TestLogRunnerRotatesAtStart(t *testing.T) {
	fake := runnertest.NewFake()
	lr := newLogRunner(t, fake)
	lr.maxBytes = 300
	path := filepath.Join(lr.dir, "job.log")
	old := strings.Repeat("old output\n", 40)
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	p, fp := startFake(t, lr, fake, runner.Spec{Unit: "job", Command: "true"})
	fp.Exit(0)
	waitDone(t, p)

	if b, _ := os.ReadFile(path + ".1"); string(b) != old {
		t.Errorf("job.log.1 = %q", b)
	}
	if got := readLog(t, lr, "job"); strings.Contains(got, "old output") || !strings.HasPrefix(got, "--- ") {
		t.Errorf("job.log after rotation:\n%s", got)
	}

	// Below the limit nothing moves.
	p, fp = startFake(t, lr, fake, runner.Spec{Unit: "job", Command: "true"})
	fp.Exit(0)
	waitDone(t, p)
	if _, err := os.Stat(path + ".2"); err == nil {
		t.Error("rotated although below the limit")
	}
}

// TestLogRunnerDoneAfterEndMarker holds the end marker's write and checks
// that Done stays open until it is through.
func TestLogRunnerDoneAfterEndMarker(t *testing.T) {
	fake := runnertest.NewFake()
	lr := newLogRunner(t, fake)
	var calls int
	var mu sync.Mutex
	entered, release := make(chan struct{}), make(chan struct{})
	lr.now = func() time.Time {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 2 {
			close(entered)
			<-release
		}
		return markerTime
	}
	p, fp := startFake(t, lr, fake, runner.Spec{Unit: "job", Command: "true"})
	fp.Exit(0)
	<-entered
	select {
	case <-p.Done():
		t.Fatal("Done closed before the end marker was written")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitDone(t, p)
	if got := readLog(t, lr, "job"); !strings.Contains(got, "end: exit 0") {
		t.Errorf("log at Done:\n%s", got)
	}
}

func TestLogRunnerStopForwarded(t *testing.T) {
	fake := runnertest.NewFake()
	lr := newLogRunner(t, fake)
	p, fp := startFake(t, lr, fake, runner.Spec{Unit: "job", Command: "true"})
	p.Stop()
	select {
	case <-fp.Stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop not forwarded")
	}
	fp.Exit(143)
	waitDone(t, p)
	if !strings.Contains(readLog(t, lr, "job"), "end: stopped after") {
		t.Errorf("log:\n%s", readLog(t, lr, "job"))
	}
}

func TestSummarize(t *testing.T) {
	cases := map[string]string{
		"echo hi":                 "echo hi",
		"  echo hi\n":             "echo hi",
		"set -e\nmake\n":          "set -e ...",
		strings.Repeat("é", 150):  strings.Repeat("é", 100) + "...",
		strings.Repeat("a", 201):  strings.Repeat("a", 200) + "...",
		"cd /tmp &&\n  run thing": "cd /tmp && ...",
	}
	for in, want := range cases {
		if got := summarize(in); got != want {
			t.Errorf("summarize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRotateAll(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("x", 200)
	for _, name := range []string{"daemon.log", "web.log", "small.log", "notes.txt"} {
		content := big
		if name == "small.log" {
			content = "x"
		}
		os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
	}
	rotateAll(&sync.Mutex{}, dir, 100, 1, slog.New(slog.DiscardHandler))
	for name, wantSize := range map[string]int64{"daemon.log": 0, "web.log": 0, "small.log": 1, "notes.txt": 200, "daemon.log.1": 200, "web.log.1": 200} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if fi.Size() != wantSize {
			t.Errorf("%s: size %d, want %d", name, fi.Size(), wantSize)
		}
	}
}

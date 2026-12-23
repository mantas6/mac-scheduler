package logfile

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	f, err := Open(dir, "backup")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Name() != Path(dir, "backup") || Path(dir, "backup") != filepath.Join(dir, "backup.log") {
		t.Errorf("unexpected path %q", f.Name())
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, f.Name(): 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
	f.WriteString("one\n")
	f2, err := Open(dir, "backup")
	if err != nil {
		t.Fatal(err)
	}
	f2.WriteString("two\n")
	f2.Close()
	if got := readFile(t, f.Name()); got != "one\ntwo\n" {
		t.Errorf("contents = %q, want appended lines", got)
	}
}

func TestRotateShiftsAndPrunes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unit.log")
	writeFile(t, path, "current-contents\n")
	writeFile(t, path+".1", "gen1")
	writeFile(t, path+".2", "gen2")
	writeFile(t, path+".3", "gen3")
	writeFile(t, path+".7", "gen7")
	writeFile(t, path+".+4", "foreign")
	writeFile(t, path+".old", "foreign")

	rotated, err := Rotate(path, 4, 3)
	if err != nil || !rotated {
		t.Fatalf("Rotate = (%v, %v), want (true, nil)", rotated, err)
	}
	want := map[string]string{
		path:          "",
		path + ".1":   "current-contents\n",
		path + ".2":   "gen1",
		path + ".3":   "gen2",
		path + ".+4":  "foreign",
		path + ".old": "foreign",
	}
	for p, w := range want {
		if got := readFile(t, p); got != w {
			t.Errorf("%s = %q, want %q", filepath.Base(p), got, w)
		}
	}
	for _, gone := range []string{path + ".4", path + ".7"} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s should not exist (err %v)", filepath.Base(gone), err)
		}
	}
	info, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("rotated copy mode = %o, want 600", perm)
	}
}

func TestRotateBelowLimitAndMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unit.log")
	if rotated, err := Rotate(path, 10, 2); err != nil || rotated {
		t.Fatalf("Rotate missing = (%v, %v), want (false, nil)", rotated, err)
	}
	writeFile(t, path, "0123456789")
	if rotated, err := Rotate(path, 10, 2); err != nil || rotated {
		t.Fatalf("Rotate at limit = (%v, %v), want (false, nil)", rotated, err)
	}
	if got := readFile(t, path); got != "0123456789" {
		t.Errorf("file changed: %q", got)
	}
}

func TestRotateKeepZero(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unit.log")
	writeFile(t, path, "some output\n")
	writeFile(t, path+".1", "old")
	rotated, err := Rotate(path, 1, 0)
	if err != nil || !rotated {
		t.Fatalf("Rotate = (%v, %v), want (true, nil)", rotated, err)
	}
	if got := readFile(t, path); got != "" {
		t.Errorf("file not truncated: %q", got)
	}
	if _, err := os.Stat(path + ".1"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unit.log.1 should be removed with keep=0 (err %v)", err)
	}
}

func TestRotateAppendWriterContinuesAtStart(t *testing.T) {
	dir := t.TempDir()
	w, err := Open(dir, "svc")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.WriteString(strings.Repeat("x", 100) + "\n"); err != nil {
		t.Fatal(err)
	}
	path := Path(dir, "svc")
	if rotated, err := Rotate(path, 50, 1); err != nil || !rotated {
		t.Fatalf("Rotate = (%v, %v), want (true, nil)", rotated, err)
	}
	if _, err := w.WriteString("after\n"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "after\n" {
		t.Errorf("after rotation file = %q, want %q (no hole, offset 0)", got, "after\n")
	}
	if got := readFile(t, path+".1"); len(got) != 101 {
		t.Errorf("rotated copy has %d bytes, want 101", len(got))
	}
}

func TestMarker(t *testing.T) {
	var calls int
	var buf bytes.Buffer
	w := writerFunc(func(p []byte) (int, error) {
		calls++
		return buf.Write(p)
	})
	now := time.Date(2026, 3, 4, 5, 6, 7, 890, time.UTC)
	Marker(w, now, "started %s pid=%d", "backup", 42)
	if calls != 1 {
		t.Errorf("Marker made %d Write calls, want 1", calls)
	}
	if got, want := buf.String(), "--- 2026-03-04T05:06:07Z started backup pid=42 ---\n"; got != want {
		t.Errorf("Marker wrote %q, want %q", got, want)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestTail(t *testing.T) {
	long := strings.Repeat("L", 3*tailChunk+17)
	cases := []struct {
		name, data string
		n          int
		want       string
	}{
		{"empty", "", 3, ""},
		{"zero n", "a\nb\n", 0, ""},
		{"shorter than n", "a\nb\n", 5, "a\nb\n"},
		{"exactly n", "a\nb\nc\n", 3, "a\nb\nc\n"},
		{"longer than n", "a\nb\nc\nd\n", 2, "c\nd\n"},
		{"no trailing newline", "a\nb\nc", 2, "b\nc"},
		{"single line no newline", "only", 1, "only"},
		{"blank lines", "a\n\n\nb\n", 3, "\n\nb\n"},
		{"long lines", "first\n" + long + "\n" + long + "\n", 2, long + "\n" + long + "\n"},
		{"long last line no newline", "x\ny\n" + long, 2, "y\n" + long},
	}
	dir := t.TempDir()
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, "t"+string(rune('a'+i)))
			writeFile(t, path, tc.data)
			got, err := Tail(path, tc.n)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("Tail(%d) = %q, want %q", tc.n, abbrev(got), abbrev([]byte(tc.want)))
			}
			// A tiny chunk exercises lines spanning many chunk boundaries.
			got, err = tail(strings.NewReader(tc.data), int64(len(tc.data)), tc.n, 3)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("tail(chunk=3, %d) = %q, want %q", tc.n, abbrev(got), abbrev([]byte(tc.want)))
			}
		})
	}
}

func abbrev(b []byte) string {
	if len(b) > 40 {
		return string(b[:20]) + "..." + string(b[len(b)-20:])
	}
	return string(b)
}

func TestTailMissingFile(t *testing.T) {
	got, err := Tail(filepath.Join(t.TempDir(), "nope.log"), 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("Tail missing = (%q, %v), want empty, nil", got, err)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitFor(t *testing.T, b *syncBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b.String() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("followed output = %q, want %q", b.String(), want)
}

// startFollow runs follow with a short interval and returns once it has
// recorded its starting offset.
func startFollow(t *testing.T, path string, out *syncBuffer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- follow(ctx, path, out, 10*time.Millisecond, func() { close(started) })
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("follow returned %v, want nil after cancel", err)
		}
	})
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("follow exited early: %v", err)
	}
}

func appendString(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func TestFollowAppendAndTruncate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unit.log")
	writeFile(t, path, "existing content is skipped\n")
	out := &syncBuffer{}
	startFollow(t, path, out)

	appendString(t, path, "one\n")
	waitFor(t, out, "one\n")
	appendString(t, path, "two\n")
	waitFor(t, out, "one\ntwo\n")

	if rotated, err := Rotate(path, 1, 1); err != nil || !rotated {
		t.Fatalf("Rotate = (%v, %v)", rotated, err)
	}
	// Shorter than the old offset, so follow sees a shrink even if it polls late.
	appendString(t, path, "3\n")
	waitFor(t, out, "one\ntwo\n3\n")
}

func TestFollowFileCreatedLater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "later.log")
	out := &syncBuffer{}
	startFollow(t, path, out)
	appendString(t, path, "hello\n")
	waitFor(t, out, "hello\n")
}

func TestFollowPublicCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	path := filepath.Join(t.TempDir(), "x.log")
	done := make(chan error, 1)
	go func() { done <- Follow(ctx, path, &syncBuffer{}) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Follow = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Follow did not return after cancel")
	}
}

package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sample() map[string]TimerState {
	base := time.Date(2026, 5, 6, 7, 8, 9, 123456789, time.FixedZone("EEST", 3*3600))
	return map[string]TimerState{
		"backup": {
			Sig:        "cron:0 3 * * *",
			Anchor:     base,
			FirstSeen:  base.Add(-48 * time.Hour),
			LastStart:  base.Add(time.Second),
			LastFinish: base.Add(time.Minute),
			LastExit:   0,
			LastResult: "success",
		},
		"never-ran": {
			Sig:       "every:1h",
			Anchor:    base,
			FirstSeen: base,
		},
	}
}

func equalStates(t *testing.T, got, want map[string]TimerState) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d timers, want %d", len(got), len(want))
	}
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Fatalf("timer %q missing", name)
		}
		if g.Sig != w.Sig || g.LastExit != w.LastExit || g.LastResult != w.LastResult ||
			!g.Anchor.Equal(w.Anchor) || !g.FirstSeen.Equal(w.FirstSeen) ||
			!g.LastStart.Equal(w.LastStart) || !g.LastFinish.Equal(w.LastFinish) ||
			!g.LastMissed.Equal(w.LastMissed) {
			t.Errorf("timer %q = %+v, want %+v", name, g, w)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	s := NewFileStore(path)
	want := sample()
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := NewFileStore(path).Load()
	if err != nil {
		t.Fatal(err)
	}
	equalStates(t, got, want)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("state file mode = %o, want 600", perm)
	}
	dinfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := dinfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("state dir mode = %o, want 700", perm)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("directory has %d entries after Save, want only the state file", len(entries))
	}
}

func TestFileFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := NewFileStore(path).Save(sample()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\n  \"version\": 1,") {
		t.Errorf("file is not indented or lacks version:\n%s", data)
	}
	var raw struct {
		Version int                                   `json:"version"`
		Timers  map[string]map[string]json.RawMessage `json:"timers"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Version != Version {
		t.Errorf("version = %d, want %d", raw.Version, Version)
	}
	var anchor string
	if err := json.Unmarshal(raw.Timers["backup"]["anchor"], &anchor); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339, anchor); err != nil {
		t.Errorf("anchor %q is not RFC3339: %v", anchor, err)
	}
	nr := raw.Timers["never-ran"]
	for _, k := range []string{"last_start", "last_finish", "last_missed", "last_result"} {
		if _, ok := nr[k]; ok {
			t.Errorf("zero field %q was written", k)
		}
	}
	for _, k := range []string{"sig", "anchor", "first_seen", "last_exit"} {
		if _, ok := nr[k]; !ok {
			t.Errorf("field %q missing", k)
		}
	}
}

func TestSaveStripsMonotonic(t *testing.T) {
	now := time.Now()
	if now.String() == now.Round(0).String() {
		t.Skip("clock has no monotonic reading")
	}
	m := NewMemStore()
	path := filepath.Join(t.TempDir(), "state.json")
	f := NewFileStore(path)
	in := map[string]TimerState{"t": {Anchor: now, FirstSeen: now, LastStart: now}}
	for _, s := range []Store{m, f} {
		if err := s.Save(in); err != nil {
			t.Fatal(err)
		}
		got, err := s.Load()
		if err != nil {
			t.Fatal(err)
		}
		// Location pointers differ after a JSON round trip, so compare the
		// instant and look for the monotonic reading in the printed form.
		for _, ts := range []time.Time{got["t"].Anchor, got["t"].FirstSeen, got["t"].LastStart} {
			if !ts.Equal(now) || strings.Contains(ts.String(), "m=") {
				t.Errorf("%T: monotonic reading not stripped: %v", s, ts)
			}
		}
	}
}

func TestLoadMissing(t *testing.T) {
	s := NewFileStore(filepath.Join(t.TempDir(), "absent", "state.json"))
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("Load = %v, want empty non-nil map", got)
	}
	if s.LastCorrupt() != "" {
		t.Errorf("LastCorrupt = %q, want empty", s.LastCorrupt())
	}
}

func TestLoadEmptyObject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := NewFileStore(path).Load()
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("Load = (%v, %v), want empty non-nil map", got, err)
	}
}

func TestLoadCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	garbage := []byte(`{"version":1,"timers":{`)
	if err := os.WriteFile(path, garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewFileStore(path)
	before := time.Now().Unix()
	got, err := s.Load()
	if err != nil {
		t.Fatalf("Load corrupt: %v", err)
	}
	if len(got) != 0 || got == nil {
		t.Fatalf("Load corrupt = %v, want empty map", got)
	}
	backup := s.LastCorrupt()
	if !strings.HasPrefix(backup, path+".corrupt-") {
		t.Fatalf("LastCorrupt = %q, want %s.corrupt-<unix>", backup, path)
	}
	ts, err := strconv.ParseInt(strings.TrimPrefix(backup, path+".corrupt-"), 10, 64)
	if err != nil || ts < before || ts > time.Now().Unix() {
		t.Errorf("backup suffix %q is not the current unix time", backup)
	}
	data, err := os.ReadFile(backup)
	if err != nil || string(data) != string(garbage) {
		t.Errorf("backup contents = %q, %v", data, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("corrupt file still at original path (err %v)", err)
	}

	// A clean Load afterwards resets LastCorrupt.
	if _, err := s.Load(); err != nil {
		t.Fatal(err)
	}
	if s.LastCorrupt() != "" {
		t.Errorf("LastCorrupt after clean Load = %q", s.LastCorrupt())
	}
}

func TestLoadNewerVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	content := []byte(`{"version":2,"timers":{"x":{"sig":"s"}},"future":true}`)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	_, err := NewFileStore(path).Load()
	if !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("Load = %v, want ErrNewerVersion", err)
	}
	data, rerr := os.ReadFile(path)
	if rerr != nil || string(data) != string(content) {
		t.Errorf("file changed: %q, %v", data, rerr)
	}
	after, _ := os.Stat(path)
	if !before.ModTime().Equal(after.ModTime()) {
		t.Error("file was rewritten")
	}
}

func TestLoadRemovesLeftoverTemps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	stale := filepath.Join(dir, ".state-123.tmp")
	fresh := filepath.Join(dir, ".state-456.tmp")
	other := filepath.Join(dir, "unrelated.tmp")
	for _, p := range []string{stale, fresh, other} {
		if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * staleTmpAge)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileStore(path).Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale temp file not removed (err %v)", err)
	}
	// A recent temp file may belong to a Save in progress in another process.
	for _, p := range []string{fresh, other} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s should be kept: %v", filepath.Base(p), err)
		}
	}
}

func TestSaveOverwrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := NewFileStore(path)
	if err := s.Save(sample()); err != nil {
		t.Fatal(err)
	}
	next := map[string]TimerState{"only": {Sig: "new", LastResult: "missed", LastExit: 3}}
	if err := s.Save(next); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	equalStates(t, got, next)
}

func TestMemStore(t *testing.T) {
	m := NewMemStore()
	got, err := m.Load()
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty Load = (%v, %v)", got, err)
	}
	in := sample()
	if err := m.Save(in); err != nil {
		t.Fatal(err)
	}
	in["backup"] = TimerState{Sig: "mutated after save"}
	got, _ = m.Load()
	equalStates(t, got, sample())
	got["extra"] = TimerState{}
	again, _ := m.Load()
	if _, ok := again["extra"]; ok {
		t.Error("Load result aliases internal state")
	}
	m.Save(nil)
	if n := m.Saves(); n != 2 {
		t.Errorf("Saves() = %d, want 2", n)
	}
}

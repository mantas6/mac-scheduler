package timer

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
	_ "time/tzdata" // zone lookups must not depend on the test machine
)

func TestSystemZoneHonoursTZ(t *testing.T) {
	for _, tz := range []string{"Asia/Tokyo", ""} {
		t.Setenv("TZ", tz)
		f := SystemZone()
		if got := f(); got != time.Local || f() != got {
			t.Errorf("TZ=%q: got %v, want the fixed time.Local", tz, got)
		}
	}
}

func TestZoneNameFromLink(t *testing.T) {
	for target, want := range map[string]string{
		"/var/db/timezone/zoneinfo/Europe/Paris":             "Europe/Paris",
		"/var/db/timezone/tz/2025a.1.0/zoneinfo/Asia/Tokyo":  "Asia/Tokyo",
		"/usr/share/zoneinfo/America/Argentina/Buenos_Aires": "America/Argentina/Buenos_Aires",
		"../usr/share/zoneinfo/UTC":                          "UTC",
		"/usr/share/zoneinfo/":                               "",
		"/etc/localtime.backup":                              "",
		"":                                                   "",
	} {
		if got := zoneNameFromLink(target); got != want {
			t.Errorf("zoneNameFromLink(%q) = %q, want %q", target, got, want)
		}
	}
}

// tzif returns a minimal version 1 TZif file for a zone with one fixed offset.
func tzif(abbr string, offset int32) []byte {
	var b bytes.Buffer
	b.WriteString("TZif")
	b.Write(make([]byte, 16)) // version 1 and reserved bytes
	chars := abbr + "\x00"
	// isutcnt, isstdcnt, leapcnt, timecnt, typecnt, charcnt
	for _, n := range []uint32{0, 0, 0, 0, 1, uint32(len(chars))} {
		binary.Write(&b, binary.BigEndian, n)
	}
	binary.Write(&b, binary.BigEndian, offset)
	b.Write([]byte{0, 0}) // isdst, abbreviation index
	b.WriteString(chars)
	return b.Bytes()
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func relink(t *testing.T, target, link string) {
	t.Helper()
	os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func offsetOf(loc *time.Location) int {
	_, off := time.Date(2026, 1, 1, 0, 0, 0, 0, loc).Zone()
	return off
}

func TestZoneTrackerFollowsLink(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "db", "zoneinfo")
	writeFile(t, filepath.Join(db, "Asia", "Tokyo"), tzif("JST", 9*3600))
	writeFile(t, filepath.Join(db, "Europe", "Paris"), tzif("CET", 3600))
	writeFile(t, filepath.Join(db, "Nowhere", "Special"), tzif("XST", 5*3600))
	link := filepath.Join(dir, "localtime")
	z := &zoneTracker{path: link}

	relink(t, filepath.Join(db, "Asia", "Tokyo"), link)
	tokyo := z.current()
	if tokyo.String() != "Asia/Tokyo" {
		t.Fatalf("zone = %q, want Asia/Tokyo", tokyo)
	}
	if z.current() != tokyo {
		t.Fatal("pointer changed while nothing changed")
	}

	relink(t, filepath.Join(db, "Europe", "Paris"), link)
	paris := z.current()
	if paris == tokyo || paris.String() != "Europe/Paris" {
		t.Fatalf("after relink got %q (same pointer: %v)", paris, paris == tokyo)
	}

	// A name the zone database does not know falls back to the file contents.
	relink(t, filepath.Join(db, "Nowhere", "Special"), link)
	special := z.current()
	if special.String() != "Nowhere/Special" || offsetOf(special) != 5*3600 {
		t.Fatalf("fallback zone = %q with offset %d", special, offsetOf(special))
	}

	// Through a transient read failure the last zone is kept.
	os.Remove(link)
	if z.current() != special {
		t.Fatal("zone changed while the link was missing")
	}
}

func TestZoneTrackerPlainFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "localtime")
	writeFile(t, path, tzif("AAA", 2*3600))
	z := &zoneTracker{path: path}
	first := z.current()
	if offsetOf(first) != 2*3600 {
		t.Fatalf("offset = %d", offsetOf(first))
	}
	if z.current() != first {
		t.Fatal("pointer changed while nothing changed")
	}
	writeFile(t, path, tzif("BBB", -4*3600))
	second := z.current()
	if second == first || offsetOf(second) != -4*3600 {
		t.Fatalf("contents change not noticed: offset %d", offsetOf(second))
	}

	writeFile(t, path, []byte("not a zone file"))
	if got := z.current(); got != time.Local {
		t.Fatalf("unparsable file gave %v, want time.Local", got)
	}

	missing := &zoneTracker{path: filepath.Join(t.TempDir(), "missing")}
	if got := missing.current(); got != time.Local {
		t.Fatalf("missing file gave %v, want time.Local", got)
	}
}

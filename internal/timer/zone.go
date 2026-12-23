package timer

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"time"
)

// SystemZone returns a function reporting the current system time zone. Go loads time.Local once at
// process start, so a daemon would not notice a zone change while travelling. If $TZ is set it wins and
// the result is fixed. Otherwise the function re-reads /etc/localtime (on macOS a symlink into the zone
// database) and returns a new *time.Location when the link target or contents change.
func SystemZone() func() *time.Location {
	if _, ok := os.LookupEnv("TZ"); ok {
		loc := time.Local
		return func() *time.Location { return loc }
	}
	z := &zoneTracker{path: "/etc/localtime"}
	return z.current
}

type zoneTracker struct {
	path string

	mu     sync.Mutex
	target string
	data   []byte
	loc    *time.Location
}

// current returns the identical pointer while the file is unchanged, so that
// callers can detect a change by comparing pointers.
func (z *zoneTracker) current() *time.Location {
	z.mu.Lock()
	defer z.mu.Unlock()
	target, _ := os.Readlink(z.path)
	data, err := os.ReadFile(z.path)
	if err != nil {
		// Keep the last known zone through a transient failure, such as the
		// moment the link is being replaced.
		if z.loc == nil {
			z.loc = time.Local
		}
		return z.loc
	}
	if z.loc != nil && target == z.target && bytes.Equal(data, z.data) {
		return z.loc
	}
	z.target, z.data, z.loc = target, data, loadZone(target, data)
	return z.loc
}

func loadZone(target string, data []byte) *time.Location {
	name := zoneNameFromLink(target)
	if name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	} else {
		name = "Local"
	}
	if loc, err := time.LoadLocationFromTZData(name, data); err == nil {
		return loc
	}
	return time.Local
}

// zoneNameFromLink extracts a zone name such as "Europe/Paris" from the target
// of a localtime link, or returns "" if the target is not in a zone database.
func zoneNameFromLink(target string) string {
	const marker = "zoneinfo/"
	i := strings.LastIndex(target, marker)
	if i < 0 {
		return ""
	}
	return strings.Trim(target[i+len(marker):], "/")
}

// Package schedule computes when timers fire: cron expressions evaluated on
// wall-clock dates, and fixed intervals.
package schedule

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// Schedule yields the firing times of a timer.
type Schedule interface {
	// Next returns the first firing time strictly after after, or the zero
	// time if there is none.
	Next(after time.Time) time.Time
	// Signature returns a normalised form of the schedule, so that callers
	// can tell whether a schedule was edited.
	Signature() string
}

// ZoneFunc returns the zone a cron schedule is evaluated in.
type ZoneFunc func() *time.Location

// Shorter intervals are almost certainly a configuration mistake.
const minEvery = 10 * time.Second

type every struct {
	d time.Duration
}

// Every returns a schedule that fires d after the time it is given.
func Every(d time.Duration) (Schedule, error) {
	if d < minEvery {
		return nil, fmt.Errorf("interval %s is shorter than the minimum of %s", d, minEvery)
	}
	return every{d: d}, nil
}

func (e every) Next(after time.Time) time.Time {
	return after.Round(0).Add(e.d)
}

func (e every) Signature() string {
	return "every:" + e.d.String()
}

// ParseDuration is time.ParseDuration with an extra "d" unit of 24 hours,
// as in "1d" or "1d12h". Negative durations are rejected.
func ParseDuration(s string) (time.Duration, error) {
	if strings.HasPrefix(s, "-") {
		return 0, fmt.Errorf("invalid duration %q: negative durations are not allowed", s)
	}
	if !strings.Contains(s, "d") {
		d, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return d, nil
	}

	var total time.Duration
	var rest strings.Builder
	body := strings.TrimPrefix(s, "+")
	for body != "" {
		i := 0
		for i < len(body) && (body[i] == '.' || body[i] >= '0' && body[i] <= '9') {
			i++
		}
		j := i
		for j < len(body) && body[j] != '.' && (body[j] < '0' || body[j] > '9') {
			j++
		}
		num, unit := body[:i], body[i:j]
		body = body[j:]
		if num == "" || unit == "" {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		if unit != "d" {
			rest.WriteString(num + unit)
			continue
		}
		// Parsing the count as hours keeps fractional days exact.
		h, err := time.ParseDuration(num + "h")
		if err != nil || h > math.MaxInt64/24 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		var ok bool
		if total, ok = addDuration(total, h*24); !ok {
			return 0, fmt.Errorf("invalid duration %q: out of range", s)
		}
	}
	if rest.Len() > 0 {
		d, err := time.ParseDuration(rest.String())
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		var ok bool
		if total, ok = addDuration(total, d); !ok {
			return 0, fmt.Errorf("invalid duration %q: out of range", s)
		}
	}
	return total, nil
}

func addDuration(a, b time.Duration) (time.Duration, bool) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, false
	}
	return a + b, true
}

package schedule

import (
	"errors"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
	"time"
)

// Enough to reach the next 29 February from any date, including across a
// non-leap century year.
const searchDays = 8 * 366

var macros = map[string]string{
	"@hourly":   "0 * * * *",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@weekly":   "0 0 * * 0",
	"@monthly":  "0 0 1 * *",
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
}

type fieldSpec struct {
	name     string
	min, max int
	names    map[string]int
	// Day-of-week accepts 7 as a second spelling of Sunday.
	sevenIsZero bool
}

var (
	monthNames = map[string]int{
		"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	}
	dayNames = map[string]int{
		"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
	}
	specs = [5]fieldSpec{
		{name: "minute", min: 0, max: 59},
		{name: "hour", min: 0, max: 23},
		{name: "day-of-month", min: 1, max: 31},
		{name: "month", min: 1, max: 12, names: monthNames},
		{name: "day-of-week", min: 0, max: 7, names: dayNames, sevenIsZero: true},
	}
	// February counts 29 days so that "29 2" is accepted; it fires in leap years.
	maxDaysInMonth = [13]int{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
)

type cron struct {
	minute, hour, dom, month, dow uint64
	// Vixie rule: when both day fields are restricted, either may match.
	dayOr bool
	sig   string
	zone  ZoneFunc
}

// ParseCron parses a five-field cron expression or one of the @hourly,
// @daily, @midnight, @weekly, @monthly, @yearly and @annually macros. A nil
// zone means time.Local; zone is consulted on every call to Next.
func ParseCron(expr string, zone ZoneFunc) (Schedule, error) {
	c, err := parseCron(expr)
	if err != nil {
		return nil, fmt.Errorf("cron %q: %w", expr, err)
	}
	c.zone = zone
	return c, nil
}

func parseCron(expr string) (*cron, error) {
	// Case is kept until the end so that errors quote the text as written.
	body := strings.TrimSpace(expr)
	if strings.HasPrefix(body, "@") {
		macro := strings.ToLower(strings.Fields(body)[0])
		switch {
		case macro == "@reboot":
			return nil, errors.New("@reboot is not supported")
		case strings.HasPrefix(macro, "@every"):
			return nil, errors.New("@every is not supported; use an interval schedule instead")
		case len(strings.Fields(body)) > 1:
			return nil, fmt.Errorf("%s takes no arguments", macro)
		}
		var ok bool
		if body, ok = macros[macro]; !ok {
			return nil, fmt.Errorf("unknown macro %q", macro)
		}
	}

	fields := strings.Fields(body)
	if len(fields) != 5 {
		msg := fmt.Sprintf("got %d fields, want 5 (minute hour day-of-month month day-of-week)", len(fields))
		if len(fields) == 6 {
			msg += "; a seconds field is not supported"
		}
		return nil, errors.New(msg)
	}

	var sets [5]uint64
	for i, f := range fields {
		set, err := parseField(f, specs[i])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", specs[i].name, err)
		}
		sets[i] = set
	}
	c := &cron{
		minute: sets[0],
		hour:   sets[1],
		dom:    sets[2],
		month:  sets[3],
		dow:    sets[4],
		dayOr:  fields[2] != "*" && fields[4] != "*",
		sig:    strings.ToLower(strings.Join(fields, " ")),
	}

	if fields[2] != "*" && fields[4] == "*" && !c.domFitsMonth() {
		return nil, fmt.Errorf("day-of-month: %q never occurs in month %q", fields[2], fields[3])
	}
	return c, nil
}

func (c *cron) domFitsMonth() bool {
	for m := 1; m <= 12; m++ {
		if c.month&(1<<m) != 0 && bits.TrailingZeros64(c.dom) <= maxDaysInMonth[m] {
			return true
		}
	}
	return false
}

func parseField(text string, spec fieldSpec) (uint64, error) {
	if strings.ContainsAny(text, "?#") {
		return 0, fmt.Errorf("%q: ? and # are not supported", text)
	}
	var set uint64
	for part := range strings.SplitSeq(text, ",") {
		if part == "" {
			return 0, fmt.Errorf("%q: empty list element", text)
		}
		lo, hi, step, err := parsePart(part, spec)
		if err != nil {
			return 0, err
		}
		for v := lo; v <= hi; v += step {
			set |= 1 << v
		}
	}
	if spec.sevenIsZero && set&(1<<7) != 0 {
		set = set&^(1<<7) | 1
	}
	return set, nil
}

func parsePart(part string, spec fieldSpec) (lo, hi, step int, err error) {
	base, stepText, hasStep := strings.Cut(part, "/")
	step = 1
	if hasStep {
		if !isDigits(stepText) {
			return 0, 0, 0, fmt.Errorf("%q: invalid step %q", part, stepText)
		}
		if step, err = strconv.Atoi(stepText); err != nil {
			return 0, 0, 0, fmt.Errorf("%q: invalid step %q", part, stepText)
		}
		if step < 1 {
			return 0, 0, 0, fmt.Errorf("%q: step must be at least 1", part)
		}
		// Any step wider than the field selects only its start; capping it
		// keeps lo+step from overflowing.
		step = min(step, 64)
	}

	if base == "*" {
		hi = spec.max
		if spec.sevenIsZero {
			hi = 6
		}
		return spec.min, hi, step, nil
	}
	if from, to, isRange := strings.Cut(base, "-"); isRange {
		if lo, err = parseValue(from, spec); err != nil {
			return 0, 0, 0, err
		}
		if hi, err = parseValue(to, spec); err != nil {
			return 0, 0, 0, err
		}
		if lo > hi {
			return 0, 0, 0, fmt.Errorf("%q: range start is after its end", part)
		}
		return lo, hi, step, nil
	}
	if hasStep {
		return 0, 0, 0, fmt.Errorf("%q: a step needs * or a range before it", part)
	}
	lo, err = parseValue(base, spec)
	return lo, lo, 1, err
}

func parseValue(text string, spec fieldSpec) (int, error) {
	if isDigits(text) {
		v, err := strconv.Atoi(text)
		if err != nil || v < spec.min || v > spec.max {
			return 0, fmt.Errorf("%s out of range %d-%d", text, spec.min, spec.max)
		}
		return v, nil
	}
	lower := strings.ToLower(text)
	if v, ok := spec.names[lower]; ok {
		return v, nil
	}
	if isLW(lower) {
		return 0, fmt.Errorf("%q: L and W are not supported", text)
	}
	return 0, fmt.Errorf("invalid value %q", text)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isLW recognises the Quartz-style L and W forms: "l", "5l", "lw", "15w".
func isLW(s string) bool {
	switch {
	case s == "l", s == "lw":
		return true
	case strings.HasSuffix(s, "l"), strings.HasSuffix(s, "w"):
		return isDigits(s[:len(s)-1])
	}
	return false
}

func (c *cron) Signature() string { return c.sig }

func (c *cron) Next(after time.Time) time.Time {
	loc := time.Local
	if c.zone != nil {
		if z := c.zone(); z != nil {
			loc = z
		}
	}
	after = after.Round(0)
	wall := after.In(loc)
	y, mo, d := wall.Date()
	firstDayMinute := wall.Hour()*60 + wall.Minute()

	for i := range searchDays {
		// Calendar arithmetic in UTC never meets a DST transition.
		day := time.Date(y, mo, d+i, 0, 0, 0, 0, time.UTC)
		if !c.dayMatches(day) {
			continue
		}
		for h := range setBits(c.hour) {
			for m := range setBits(c.minute) {
				// A wall time at or before after's own wall time maps to an
				// instant at or before after, so it cannot be the answer.
				if i == 0 && h*60+m <= firstDayMinute {
					continue
				}
				civil := day.Unix() + int64(h*3600+m*60)
				if t := firstAtOrAfter(civil, loc); t.After(after) {
					return t
				}
			}
		}
	}
	return time.Time{}
}

func (c *cron) dayMatches(day time.Time) bool {
	if c.month&(1<<int(day.Month())) == 0 {
		return false
	}
	domOK := c.dom&(1<<day.Day()) != 0
	dowOK := c.dow&(1<<int(day.Weekday())) != 0
	if c.dayOr {
		return domOK || dowOK
	}
	return domOK && dowOK
}

func setBits(set uint64) func(yield func(int) bool) {
	return func(yield func(int) bool) {
		for set != 0 {
			v := bits.TrailingZeros64(set)
			if !yield(v) {
				return
			}
			set &^= 1 << v
		}
	}
}

// firstAtOrAfter returns the earliest instant whose wall clock in loc reads
// civil or later, civil being a wall time expressed as seconds since the Unix
// epoch as if it were UTC. This single rule is the DST policy: a wall time in
// a spring-forward gap maps to the end of the gap, and one in a repeated
// fall-back hour maps to its first pass.
func firstAtOrAfter(civil int64, loc *time.Location) time.Time {
	// No zone offset reaches a day, so every instant before u reads earlier
	// than civil.
	u := civil - 24*3600
	for range 64 {
		t := time.Unix(u, 0).In(loc)
		_, offset := t.Zone()
		_, end := t.ZoneBounds()
		// Within one zone period the wall clock is u+offset and increases
		// steadily, so the answer, if it lies in this period, is closed form.
		cand := max(u, civil-int64(offset))
		if end.IsZero() || cand < end.Unix() {
			return time.Unix(cand, 0).In(loc)
		}
		u = end.Unix()
	}
	return time.Time{}
}

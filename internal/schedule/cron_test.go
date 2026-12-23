package schedule

import (
	"strings"
	"testing"
	"time"
)

func loadZone(t testing.TB, name string) *time.Location {
	t.Helper()
	if name == "UTC" {
		return time.UTC
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("zone %s unavailable: %v", name, err)
	}
	return loc
}

func fixedZone(loc *time.Location) ZoneFunc {
	return func() *time.Location { return loc }
}

func mustTime(t testing.TB, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("bad test time %q: %v", s, err)
	}
	return ts
}

type nextCase struct {
	name  string
	zone  string
	expr  string
	start string
	want  []string
}

// runNext checks that successive calls to Next, each fed the previous
// result, produce want.
func runNext(t *testing.T, tc nextCase) {
	t.Helper()
	loc := loadZone(t, tc.zone)
	s, err := ParseCron(tc.expr, fixedZone(loc))
	if err != nil {
		t.Fatalf("ParseCron(%q): %v", tc.expr, err)
	}
	cur := mustTime(t, tc.start)
	for i, w := range tc.want {
		got := s.Next(cur)
		want := mustTime(t, w)
		if !got.Equal(want) {
			t.Fatalf("step %d: Next(%s) = %s, want %s", i, cur.In(loc), got.In(loc), want.In(loc))
		}
		if got.Location() != loc {
			t.Errorf("step %d: result location %v, want %v", i, got.Location(), loc)
		}
		cur = got
	}
}

func TestCronGrammar(t *testing.T) {
	// 2026-01-01 is a Thursday.
	const start = "2026-01-01T00:00:00Z"
	cases := []nextCase{
		{name: "every minute", expr: "* * * * *", want: []string{"2026-01-01T00:01:00Z", "2026-01-01T00:02:00Z"}},
		{name: "single minute", expr: "5 * * * *", want: []string{"2026-01-01T00:05:00Z", "2026-01-01T01:05:00Z"}},
		{name: "minute range", expr: "0-2 * * * *", want: []string{"2026-01-01T00:01:00Z", "2026-01-01T00:02:00Z", "2026-01-01T01:00:00Z"}},
		{name: "minute list", expr: "10,20,40 * * * *", want: []string{"2026-01-01T00:10:00Z", "2026-01-01T00:20:00Z", "2026-01-01T00:40:00Z", "2026-01-01T01:10:00Z"}},
		{name: "step on star", expr: "*/20 * * * *", want: []string{"2026-01-01T00:20:00Z", "2026-01-01T00:40:00Z", "2026-01-01T01:00:00Z"}},
		{name: "step on range", expr: "10-30/10 * * * *", want: []string{"2026-01-01T00:10:00Z", "2026-01-01T00:20:00Z", "2026-01-01T00:30:00Z", "2026-01-01T01:10:00Z"}},
		{name: "step wider than field", expr: "*/90 * * * *", want: []string{"2026-01-01T01:00:00Z", "2026-01-01T02:00:00Z"}},
		{name: "list of ranges and steps", expr: "0 1-2,20-23/2 * * *", want: []string{"2026-01-01T01:00:00Z", "2026-01-01T02:00:00Z", "2026-01-01T20:00:00Z", "2026-01-01T22:00:00Z", "2026-01-02T01:00:00Z"}},
		{name: "hour step", expr: "0 */6 * * *", want: []string{"2026-01-01T06:00:00Z", "2026-01-01T12:00:00Z", "2026-01-01T18:00:00Z", "2026-01-02T00:00:00Z"}},
		{name: "hour range step", expr: "0 9-17/4 * * *", want: []string{"2026-01-01T09:00:00Z", "2026-01-01T13:00:00Z", "2026-01-01T17:00:00Z", "2026-01-02T09:00:00Z"}},
		{name: "month name range", expr: "0 0 1 jan-mar *", want: []string{"2026-02-01T00:00:00Z", "2026-03-01T00:00:00Z", "2027-01-01T00:00:00Z"}},
		{name: "month names any case", expr: "0 0 1 JUL,Dec *", want: []string{"2026-07-01T00:00:00Z", "2026-12-01T00:00:00Z", "2027-07-01T00:00:00Z"}},
		{name: "month numbers", expr: "0 0 15 2,11 *", want: []string{"2026-02-15T00:00:00Z", "2026-11-15T00:00:00Z"}},
		{name: "weekday name range", expr: "0 0 * * mon-fri", want: []string{"2026-01-02T00:00:00Z", "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z"}},
		{name: "weekday names any case", expr: "0 0 * * SAT,Sun", want: []string{"2026-01-03T00:00:00Z", "2026-01-04T00:00:00Z", "2026-01-10T00:00:00Z"}},
		{name: "sunday as 0", expr: "0 0 * * 0", want: []string{"2026-01-04T00:00:00Z", "2026-01-11T00:00:00Z"}},
		{name: "sunday as 7", expr: "0 0 * * 7", want: []string{"2026-01-04T00:00:00Z", "2026-01-11T00:00:00Z"}},
		{name: "range ending in 7", expr: "0 0 * * 5-7", want: []string{"2026-01-02T00:00:00Z", "2026-01-03T00:00:00Z", "2026-01-04T00:00:00Z", "2026-01-09T00:00:00Z"}},
		{name: "weekday step", expr: "0 0 * * */2", want: []string{"2026-01-03T00:00:00Z", "2026-01-04T00:00:00Z", "2026-01-06T00:00:00Z", "2026-01-08T00:00:00Z"}},
		{name: "hourly", expr: "@hourly", want: []string{"2026-01-01T01:00:00Z", "2026-01-01T02:00:00Z"}},
		{name: "daily", expr: "@daily", want: []string{"2026-01-02T00:00:00Z", "2026-01-03T00:00:00Z"}},
		{name: "midnight", expr: "@midnight", want: []string{"2026-01-02T00:00:00Z"}},
		{name: "weekly", expr: "@weekly", want: []string{"2026-01-04T00:00:00Z", "2026-01-11T00:00:00Z"}},
		{name: "monthly", expr: "@monthly", want: []string{"2026-02-01T00:00:00Z", "2026-03-01T00:00:00Z"}},
		{name: "yearly", expr: "@yearly", want: []string{"2027-01-01T00:00:00Z", "2028-01-01T00:00:00Z"}},
		{name: "annually", expr: "@annually", want: []string{"2027-01-01T00:00:00Z"}},
		{name: "macro any case with spaces", expr: "  @DAILY ", want: []string{"2026-01-02T00:00:00Z"}},
		{name: "extra whitespace", expr: " 0\t0  * *   * ", want: []string{"2026-01-02T00:00:00Z"}},

		{name: "dom or dow when both restricted", expr: "0 0 13 * fri", want: []string{"2026-01-02T00:00:00Z", "2026-01-09T00:00:00Z", "2026-01-13T00:00:00Z", "2026-01-16T00:00:00Z"}},
		{name: "dom range or dow", expr: "0 0 1-7 * mon", want: []string{"2026-01-02T00:00:00Z", "2026-01-03T00:00:00Z", "2026-01-04T00:00:00Z", "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", "2026-01-07T00:00:00Z", "2026-01-12T00:00:00Z"}},
		{name: "dom only", expr: "0 0 13 * *", want: []string{"2026-01-13T00:00:00Z", "2026-02-13T00:00:00Z"}},
		{name: "dow only", expr: "0 0 * * 5", want: []string{"2026-01-02T00:00:00Z", "2026-01-09T00:00:00Z"}},
		{name: "dom and month", expr: "0 0 13 3 *", want: []string{"2026-03-13T00:00:00Z", "2027-03-13T00:00:00Z"}},

		{name: "feb 29", expr: "0 0 29 2 *", want: []string{"2028-02-29T00:00:00Z", "2032-02-29T00:00:00Z"}},
		{name: "day 31 skips short months", expr: "0 0 31 * *", want: []string{"2026-01-31T00:00:00Z", "2026-03-31T00:00:00Z", "2026-05-31T00:00:00Z", "2026-07-31T00:00:00Z", "2026-08-31T00:00:00Z", "2026-10-31T00:00:00Z", "2026-12-31T00:00:00Z"}},
		{name: "day 30 skips february", expr: "0 0 30 * *", want: []string{"2026-01-30T00:00:00Z", "2026-03-30T00:00:00Z"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.zone, tc.start = "UTC", start
			runNext(t, tc)
		})
	}
}

func TestCronFeb29AcrossCentury(t *testing.T) {
	// 2100 is not a leap year, so this is the longest gap the search must span.
	runNext(t, nextCase{
		zone:  "UTC",
		expr:  "0 0 29 2 *",
		start: "2096-03-01T00:00:00Z",
		want:  []string{"2104-02-29T00:00:00Z"},
	})
}

func TestCronSearchIsBounded(t *testing.T) {
	// ParseCron rejects this combination, so build it directly to reach the
	// end of the search.
	c := &cron{minute: 1, hour: 1, dom: 1 << 31, month: 1 << 2, dow: 1<<7 - 1, zone: fixedZone(time.UTC)}
	if got := c.Next(mustTime(t, "2026-01-01T00:00:00Z")); !got.IsZero() {
		t.Fatalf("Next = %s, want the zero time", got)
	}
}

func TestCronDST(t *testing.T) {
	cases := []nextCase{
		// Europe/Vilnius 2026: 03:00 jumps to 04:00 on 29 March; 04:00 falls
		// back to 03:00 on 25 October.
		{name: "eu gap single time", zone: "Europe/Vilnius", expr: "30 3 * * *", start: "2026-03-28T12:00:00+02:00",
			want: []string{"2026-03-29T04:00:00+03:00", "2026-03-30T03:30:00+03:00"}},
		{name: "eu gap several times fire once", zone: "Europe/Vilnius", expr: "*/30 3 * * *", start: "2026-03-28T12:00:00+02:00",
			want: []string{"2026-03-29T04:00:00+03:00", "2026-03-30T03:00:00+03:00"}},
		{name: "eu gap merges with first time after it", zone: "Europe/Vilnius", expr: "*/30 3-4 * * *", start: "2026-03-29T00:00:00+02:00",
			want: []string{"2026-03-29T04:00:00+03:00", "2026-03-29T04:30:00+03:00", "2026-03-30T03:00:00+03:00"}},
		{name: "eu gap every quarter hour", zone: "Europe/Vilnius", expr: "*/15 * * * *", start: "2026-03-29T02:45:00+02:00",
			want: []string{"2026-03-29T04:00:00+03:00", "2026-03-29T04:15:00+03:00"}},
		{name: "eu repeated hour fires on first pass", zone: "Europe/Vilnius", expr: "30 3 * * *", start: "2026-10-24T12:00:00+03:00",
			want: []string{"2026-10-25T03:30:00+03:00", "2026-10-26T03:30:00+02:00"}},
		{name: "eu repeated hour skips second pass", zone: "Europe/Vilnius", expr: "*/15 * * * *", start: "2026-10-25T03:30:00+03:00",
			want: []string{"2026-10-25T03:45:00+03:00", "2026-10-25T04:00:00+02:00", "2026-10-25T04:15:00+02:00"}},
		{name: "eu after inside second pass before the time", zone: "Europe/Vilnius", expr: "30 3 * * *", start: "2026-10-25T03:15:00+02:00",
			want: []string{"2026-10-26T03:30:00+02:00"}},
		{name: "eu after inside second pass past the time", zone: "Europe/Vilnius", expr: "30 3 * * *", start: "2026-10-25T03:45:00+02:00",
			want: []string{"2026-10-26T03:30:00+02:00"}},
		{name: "eu after at start of second pass", zone: "Europe/Vilnius", expr: "*/15 * * * *", start: "2026-10-25T03:00:00+02:00",
			want: []string{"2026-10-25T04:00:00+02:00"}},
		{name: "eu after at end of first pass", zone: "Europe/Vilnius", expr: "*/15 * * * *", start: "2026-10-25T03:59:59+03:00",
			want: []string{"2026-10-25T04:00:00+02:00"}},
		{name: "eu after inside first pass", zone: "Europe/Vilnius", expr: "0 3 * * *", start: "2026-10-25T03:00:00+03:00",
			want: []string{"2026-10-26T03:00:00+02:00"}},

		// America/New_York 2026: 02:00 jumps to 03:00 on 8 March; 02:00 falls
		// back to 01:00 on 1 November.
		{name: "us gap single time", zone: "America/New_York", expr: "30 2 * * *", start: "2026-03-07T12:00:00-05:00",
			want: []string{"2026-03-08T03:00:00-04:00", "2026-03-09T02:30:00-04:00"}},
		{name: "us gap several times fire once", zone: "America/New_York", expr: "*/30 2 * * *", start: "2026-03-07T12:00:00-05:00",
			want: []string{"2026-03-08T03:00:00-04:00", "2026-03-09T02:00:00-04:00"}},
		{name: "us gap every quarter hour", zone: "America/New_York", expr: "*/15 * * * *", start: "2026-03-08T01:45:00-05:00",
			want: []string{"2026-03-08T03:00:00-04:00", "2026-03-08T03:15:00-04:00"}},
		{name: "us repeated hour fires on first pass", zone: "America/New_York", expr: "30 1 * * *", start: "2026-10-31T12:00:00-04:00",
			want: []string{"2026-11-01T01:30:00-04:00", "2026-11-02T01:30:00-05:00"}},
		{name: "us repeated hour skips second pass", zone: "America/New_York", expr: "*/15 * * * *", start: "2026-11-01T01:30:00-04:00",
			want: []string{"2026-11-01T01:45:00-04:00", "2026-11-01T02:00:00-05:00", "2026-11-01T02:15:00-05:00"}},
		{name: "us after inside second pass before the time", zone: "America/New_York", expr: "30 1 * * *", start: "2026-11-01T01:10:00-05:00",
			want: []string{"2026-11-02T01:30:00-05:00"}},
		{name: "us after inside second pass every quarter hour", zone: "America/New_York", expr: "*/15 * * * *", start: "2026-11-01T01:20:00-05:00",
			want: []string{"2026-11-01T02:00:00-05:00"}},
		{name: "us after at end of first pass", zone: "America/New_York", expr: "*/15 * * * *", start: "2026-11-01T01:45:00-04:00",
			want: []string{"2026-11-01T02:00:00-05:00"}},

		// America/Santiago 2026: midnight jumps to 01:00 on 6 September;
		// midnight falls back to 23:00 on 4 April.
		{name: "skipped midnight still fires", zone: "America/Santiago", expr: "0 0 * * *", start: "2026-09-05T00:00:00-04:00",
			want: []string{"2026-09-06T01:00:00-03:00", "2026-09-07T00:00:00-03:00"}},
		{name: "midnight after fall back", zone: "America/Santiago", expr: "@daily", start: "2026-04-04T00:00:00-03:00",
			want: []string{"2026-04-05T00:00:00-04:00", "2026-04-06T00:00:00-04:00"}},
		{name: "repeated hour before midnight", zone: "America/Santiago", expr: "30 23 * * *", start: "2026-04-04T12:00:00-03:00",
			want: []string{"2026-04-04T23:30:00-03:00", "2026-04-05T23:30:00-04:00"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runNext(t, tc) })
	}
}

func TestCronZoneConsultedOnEveryCall(t *testing.T) {
	ny := loadZone(t, "America/New_York")
	zone := time.UTC
	s, err := ParseCron("0 12 * * *", func() *time.Location { return zone })
	if err != nil {
		t.Fatal(err)
	}
	after := mustTime(t, "2026-06-01T00:00:00Z")
	if got, want := s.Next(after), mustTime(t, "2026-06-01T12:00:00Z"); !got.Equal(want) {
		t.Fatalf("UTC: got %s, want %s", got, want)
	}
	zone = ny
	if got, want := s.Next(after), mustTime(t, "2026-06-01T12:00:00-04:00"); !got.Equal(want) {
		t.Fatalf("New York: got %s, want %s", got, want)
	}
}

func TestCronNilZoneIsLocal(t *testing.T) {
	s, err := ParseCron("0 12 * * *", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Next(time.Now()); got.Location() != time.Local {
		t.Fatalf("location %v, want Local", got.Location())
	}
}

func TestCronNoMonotonic(t *testing.T) {
	s, err := ParseCron("* * * * *", fixedZone(time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Next(time.Now()); strings.Contains(got.String(), "m=") {
		t.Fatalf("result carries a monotonic reading: %s", got)
	}
}

func TestCronErrors(t *testing.T) {
	cases := []struct {
		expr string
		want string
	}{
		{"61 * * * *", `minute: 61 out of range 0-59`},
		{"* 24 * * *", `hour: 24 out of range 0-23`},
		{"* * 0 * *", `day-of-month: 0 out of range 1-31`},
		{"* * 32 * *", `day-of-month: 32 out of range 1-31`},
		{"* * * 0 *", `month: 0 out of range 1-12`},
		{"* * * 13 *", `month: 13 out of range 1-12`},
		{"* * * * 8", `day-of-week: 8 out of range 0-7`},
		{"99999999999999999999 * * * *", `minute: 99999999999999999999 out of range 0-59`},
		{"0 * * * * *", `got 6 fields, want 5 (minute hour day-of-month month day-of-week); a seconds field is not supported`},
		{"* * * *", `got 4 fields, want 5 (minute hour day-of-month month day-of-week)`},
		{"", `got 0 fields, want 5 (minute hour day-of-month month day-of-week)`},
		{"0 0 L * *", `day-of-month: "L": L and W are not supported`},
		{"0 0 15W * *", `day-of-month: "15W": L and W are not supported`},
		{"0 0 LW * *", `day-of-month: "LW": L and W are not supported`},
		{"0 0 * * 5L", `day-of-week: "5L": L and W are not supported`},
		{"0 0 * * 5#3", `day-of-week: "5#3": ? and # are not supported`},
		{"0 0 ? * *", `day-of-month: "?": ? and # are not supported`},
		{"@reboot", `@reboot is not supported`},
		{"@every 5m", `@every is not supported; use an interval schedule instead`},
		{"@every", `@every is not supported; use an interval schedule instead`},
		{"@fortnightly", `unknown macro "@fortnightly"`},
		{"@daily 5", `@daily takes no arguments`},
		{"0 0 31 2 *", `day-of-month: "31" never occurs in month "2"`},
		{"0 0 30,31 feb *", `day-of-month: "30,31" never occurs in month "feb"`},
		{"0 12 31 4,6,9,11 *", `day-of-month: "31" never occurs in month "4,6,9,11"`},
		{"*/0 * * * *", `minute: "*/0": step must be at least 1`},
		{"*/x * * * *", `minute: "*/x": invalid step "x"`},
		{"*/ * * * *", `minute: "*/": invalid step ""`},
		{"*/-1 * * * *", `minute: "*/-1": invalid step "-1"`},
		{"5/10 * * * *", `minute: "5/10": a step needs * or a range before it`},
		{"10-5 * * * *", `minute: "10-5": range start is after its end`},
		{"* * * * sat-sun", `day-of-week: "sat-sun": range start is after its end`},
		{"1,,2 * * * *", `minute: "1,,2": empty list element`},
		{"foo * * * *", `minute: invalid value "foo"`},
		{"-5 * * * *", `minute: invalid value ""`},
		{"* * * mon *", `month: invalid value "mon"`},
		{"* * * * jan", `day-of-week: invalid value "jan"`},
		{"* * * 1-foo *", `month: invalid value "foo"`},
	}
	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			s, err := ParseCron(tc.expr, nil)
			if err == nil {
				t.Fatalf("ParseCron(%q) = %v, want error", tc.expr, s.Signature())
			}
			want := `cron "` + tc.expr + `": ` + tc.want
			if err.Error() != want {
				t.Fatalf("error\n got: %s\nwant: %s", err, want)
			}
		})
	}
}

func TestCronSignature(t *testing.T) {
	cases := []struct{ expr, want string }{
		{"  */5   *\t*  *  MON-fri ", "*/5 * * * mon-fri"},
		{"0 0 1 JAN *", "0 0 1 jan *"},
		{"@hourly", "0 * * * *"},
		{"@daily", "0 0 * * *"},
		{"@midnight", "0 0 * * *"},
		{"@weekly", "0 0 * * 0"},
		{"@monthly", "0 0 1 * *"},
		{"@yearly", "0 0 1 1 *"},
		{" @ANNUALLY ", "0 0 1 1 *"},
	}
	for _, tc := range cases {
		s, err := ParseCron(tc.expr, nil)
		if err != nil {
			t.Fatalf("ParseCron(%q): %v", tc.expr, err)
		}
		if got := s.Signature(); got != tc.want {
			t.Errorf("Signature(%q) = %q, want %q", tc.expr, got, tc.want)
		}
	}
}

// TestCronProperties walks a year minute by minute and checks that Next is
// strictly after its argument, never decreases, and agrees with itself:
// while t is still before the last answer, the answer must not change.
func TestCronProperties(t *testing.T) {
	exprs := []string{"*/15 * * * *", "30 2 * * *", "0 0 * * *", "*/7 0-3 * * sun", "0,30 1-3 * * *"}
	zones := []string{"UTC", "Europe/Vilnius", "America/New_York", "America/Santiago"}
	for _, zoneName := range zones {
		for _, expr := range exprs {
			t.Run(zoneName+"/"+expr, func(t *testing.T) {
				t.Parallel()
				loc := loadZone(t, zoneName)
				s, err := ParseCron(expr, fixedZone(loc))
				if err != nil {
					t.Fatal(err)
				}
				start := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
				end := start.AddDate(1, 0, 0)
				var prev time.Time
				for ts := start; ts.Before(end); ts = ts.Add(time.Minute) {
					got := s.Next(ts)
					if !got.After(ts) {
						t.Fatalf("Next(%s) = %s, not after its argument", ts, got)
					}
					if got.Before(prev) {
						t.Fatalf("Next(%s) = %s, before the previous answer %s", ts, got, prev)
					}
					if ts.Before(prev) && !got.Equal(prev) {
						t.Fatalf("Next(%s) = %s, want %s as for the previous minute", ts, got, prev)
					}
					prev = got
				}
			})
		}
	}
}

func FuzzParseCron(f *testing.F) {
	for _, seed := range []string{
		"* * * * *", "*/5 1-10/3 * jan-mar mon-fri", "0 0 29 2 *", "0 0 13 * 5",
		"@weekly", "0 0 31 2 *", "61 * * * *", "1,,2 * * * *", "*/9223372036854775807 * * * *",
	} {
		f.Add(seed)
	}
	base := time.Date(2026, 3, 29, 2, 30, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, expr string) {
		s, err := ParseCron(expr, fixedZone(time.UTC))
		if err != nil {
			return
		}
		again, err := ParseCron(s.Signature(), fixedZone(time.UTC))
		if err != nil {
			t.Fatalf("signature %q of %q does not parse: %v", s.Signature(), expr, err)
		}
		if again.Signature() != s.Signature() {
			t.Fatalf("signature not stable: %q then %q", s.Signature(), again.Signature())
		}
		next := s.Next(base)
		if next.IsZero() || !next.After(base) {
			t.Fatalf("%q: Next(%s) = %s", expr, base, next)
		}
	})
}

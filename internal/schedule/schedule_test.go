package schedule

import (
	"strings"
	"testing"
	"time"
)

func TestEvery(t *testing.T) {
	for _, d := range []time.Duration{-time.Minute, 0, time.Second, 9*time.Second + 999*time.Millisecond} {
		if _, err := Every(d); err == nil {
			t.Errorf("Every(%s) succeeded, want error", d)
		}
	}

	s, err := Every(90 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.Signature(), "every:1h30m0s"; got != want {
		t.Errorf("Signature() = %q, want %q", got, want)
	}
	after := mustTime(t, "2026-03-29T02:45:00+02:00")
	if got, want := s.Next(after), after.Add(90*time.Minute); !got.Equal(want) {
		t.Errorf("Next(%s) = %s, want %s", after, got, want)
	}

	min, err := Every(10 * time.Second)
	if err != nil {
		t.Fatalf("Every(10s): %v", err)
	}
	if got := min.Next(time.Now()); strings.Contains(got.String(), "m=") {
		t.Errorf("result carries a monotonic reading: %s", got)
	}
}

func TestParseDuration(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"1d", 24 * time.Hour},
		{"1d12h", 36 * time.Hour},
		{"12h1d", 36 * time.Hour},
		{"1.5d", 36 * time.Hour},
		{"2d30m15s", 48*time.Hour + 30*time.Minute + 15*time.Second},
		{"+1d", 24 * time.Hour},
		{"0d", 0},
		{"0", 0},
		{"90m", 90 * time.Minute},
		{"1h30m", 90 * time.Minute},
		{"250ms", 250 * time.Millisecond},
	}
	for _, tc := range cases {
		got, err := ParseDuration(tc.in)
		if err != nil {
			t.Errorf("ParseDuration(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseDuration(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}

	for _, in := range []string{"", "d", "1", "-1d", "-1h", "-0", "1x", "1d-1h", "1dd", "d1", "1.d.5", "abc", "106752d", "106751d24h"} {
		if got, err := ParseDuration(in); err == nil {
			t.Errorf("ParseDuration(%q) = %s, want error", in, got)
		}
	}
}

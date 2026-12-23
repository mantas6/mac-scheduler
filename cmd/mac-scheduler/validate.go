package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mantas6/mac-scheduler/internal/config"
)

func runValidate(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("validate", "validate [--config PATH]",
		"Check the config file and list the units it defines.\nProblems go to stderr and the exit status is 1.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	cfg, ok := loadConfig("validate", configPath, stderr)
	if !ok {
		return 1
	}
	printUnits(stdout, cfg, time.Now())
	return 0
}

func printUnits(w io.Writer, cfg *config.Config, now time.Time) {
	nt, ns := len(cfg.Timers), len(cfg.Services)
	fmt.Fprintf(w, "%s: OK, %d %s and %d %s\n", cfg.Path,
		nt, plural(nt, "timer", "timers"), ns, plural(ns, "service", "services"))
	if nt+ns == 0 {
		return
	}

	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tSTATE\tSCHEDULE\tNEXT RUN")
	for _, t := range cfg.Timers {
		var sched string
		if t.Cron != "" {
			sched = "cron " + t.Cron
			if t.Timezone != "" {
				sched += " (" + t.Timezone + ")"
			}
		} else {
			sched = "every " + shortDuration(t.Every)
		}
		next := "-"
		if t.Enabled {
			next = nextRun(t, now)
		}
		fmt.Fprintf(tw, "%s\ttimer\t%s\t%s\t%s\n", t.Name, state(t.Enabled), sched, next)
	}
	for _, s := range cfg.Services {
		fmt.Fprintf(tw, "%s\tservice\t%s\trestart %s\t-\n", s.Name, state(s.Enabled), s.Restart)
	}
	tw.Flush()
}

func nextRun(t config.Timer, now time.Time) string {
	sched, err := t.Schedule(nil)
	if err != nil {
		return "error: " + err.Error()
	}
	next := sched.Next(now)
	if next.IsZero() {
		return "never"
	}
	return next.Local().Format("2006-01-02 15:04 MST")
}

func state(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

// shortDuration drops the zero units time.Duration.String keeps, so 15m0s
// prints as 15m.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

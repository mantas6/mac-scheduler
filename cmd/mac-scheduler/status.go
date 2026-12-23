package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mantas6/mac-scheduler/internal/daemon"
	"github.com/mantas6/mac-scheduler/internal/lock"
	"github.com/mantas6/mac-scheduler/internal/status"
)

func runStatus(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("status", "status [--json]",
		"Show whether the daemon is running and the state of every unit.\nThe exit status is 0 when the daemon is running and 1 when it is not.", stderr)
	asJSON := flags.Bool("json", false, "print the status snapshot as JSON, with a \"running\" field")
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	dir, ok := stateDir("status", stderr)
	if !ok {
		return 1
	}
	pid, running, err := lock.Holder(daemon.LockPath(dir))
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler status: %v\n", err)
		return 1
	}
	snap, err := status.Read(daemon.StatusPath(dir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "mac-scheduler status: %v\n", err)
	}

	if *asJSON {
		if err := printStatusJSON(stdout, snap, running); err != nil {
			fmt.Fprintf(stderr, "mac-scheduler status: %v\n", err)
			return 1
		}
	} else {
		printStatus(stdout, snap, running, pid, time.Now())
	}
	if !running {
		return 1
	}
	return 0
}

func printStatusJSON(w io.Writer, snap *status.Snapshot, running bool) error {
	out := struct {
		Running bool `json:"running"`
		*status.Snapshot
	}{running, snap}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// printStatus renders snap for a terminal. running and pid come from the
// lock, which is the only reliable sign of life; snap may be nil, or stale
// when the daemon died without cleaning up. Times are shown in now's zone.
func printStatus(w io.Writer, snap *status.Snapshot, running bool, pid int, now time.Time) {
	loc := now.Location()
	// The snapshot describes live processes only if it was written by the
	// daemon that holds the lock now.
	live := running && snap != nil && (pid == 0 || snap.Daemon.Pid == pid)

	switch {
	case live:
		state := fmt.Sprintf("running (pid %d, up %s)", snap.Daemon.Pid, humanDuration(now.Sub(snap.Daemon.Started)))
		if snap.Daemon.Stopping {
			state = fmt.Sprintf("stopping (pid %d)", snap.Daemon.Pid)
		}
		fmt.Fprintf(w, "mac-scheduler %s is %s\n", snap.Daemon.Version, state)
	case running:
		fmt.Fprintf(w, "mac-scheduler is running (pid %d)\n", pid)
	default:
		fmt.Fprintln(w, "mac-scheduler is not running")
	}
	if snap == nil {
		if running {
			fmt.Fprintln(w, "No status has been written yet.")
		} else {
			fmt.Fprintln(w, "No status has been recorded.")
		}
		return
	}
	if !live {
		fmt.Fprintf(w, "Last known status, written %s (%s) by pid %d; none of it is running now.\n",
			snap.Updated.In(loc).Format(time.DateTime), relative(now, snap.Updated), snap.Daemon.Pid)
	}

	d := snap.Daemon
	if d.ConfigLoaded.IsZero() {
		fmt.Fprintf(w, "Config: %s (never loaded)\n", d.ConfigPath)
	} else {
		fmt.Fprintf(w, "Config: %s (loaded %s)\n", d.ConfigPath, d.ConfigLoaded.In(loc).Format(time.DateTime))
	}
	if d.Shell != "" {
		fmt.Fprintf(w, "Shell:  %s (%s)\n", d.Shell, d.ShellSource)
	}
	if d.ConfigError != "" {
		fmt.Fprintln(w)
		if d.ConfigLoaded.IsZero() {
			fmt.Fprintln(w, "CONFIG ERROR: no units run until it is fixed and the daemon reloaded:")
		} else {
			fmt.Fprintln(w, "CONFIG ERROR: the last reload failed; units keep running with the previous config:")
		}
		for line := range strings.SplitSeq(d.ConfigError, "\n") {
			fmt.Fprintln(w, "  "+line)
		}
	}

	if len(snap.Services) > 0 {
		fmt.Fprintln(w)
		printServices(w, snap.Services, live, now)
	}
	if len(snap.Timers) > 0 {
		fmt.Fprintln(w)
		printTimers(w, snap.Timers, live, now)
	}
	if len(snap.Disabled) > 0 {
		fmt.Fprintf(w, "\nDisabled: %s\n", strings.Join(snap.Disabled, ", "))
	}
}

func printServices(w io.Writer, services []status.Service, live bool, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if live {
		fmt.Fprintln(tw, "SERVICE\tSTATE\tPID\tSINCE\tRESTARTS\tLAST RESULT")
	} else {
		fmt.Fprintln(tw, "SERVICE\tSTATE\tSINCE\tRESTARTS\tLAST RESULT")
	}
	var notes []string
	for _, s := range services {
		state := s.State
		if live && !s.NextAttempt.IsZero() {
			state += " (retry " + relative(now, s.NextAttempt) + ")"
		}
		since := "-"
		if !s.Since.IsZero() {
			since = relative(now, s.Since)
		}
		last := orDash(s.LastResult)
		if live {
			pid := "-"
			if s.Pid != 0 {
				pid = fmt.Sprint(s.Pid)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n", s.Name, state, pid, since, s.Restarts, last)
		} else {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", s.Name, state, since, s.Restarts, last)
		}
		if s.LastError != "" {
			notes = append(notes, fmt.Sprintf("%s: last start error: %s", s.Name, s.LastError))
		}
	}
	tw.Flush()
	for _, n := range notes {
		fmt.Fprintln(w, n)
	}
}

func printTimers(w io.Writer, timers []status.Timer, live bool, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if live {
		fmt.Fprintln(tw, "TIMER\tSCHEDULE\tNEXT RUN\tLAST RESULT\tLAST RUN")
	} else {
		fmt.Fprintln(tw, "TIMER\tSCHEDULE\tLAST RESULT\tLAST RUN")
	}
	for _, t := range timers {
		last := timerResult(t)
		if live && t.Running {
			last = fmt.Sprintf("running (pid %d)", t.Pid)
		}
		lastRun := "-"
		if !t.LastStart.IsZero() {
			lastRun = fmt.Sprintf("%s (%s)", t.LastStart.In(now.Location()).Format("2006-01-02 15:04"), relative(now, t.LastStart))
		}
		if !live {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.Name, t.Schedule, last, lastRun)
			continue
		}
		next := "never"
		if !t.NextRun.IsZero() {
			next = fmt.Sprintf("%s (%s)", t.NextRun.In(now.Location()).Format("2006-01-02 15:04"), relative(now, t.NextRun))
			if t.PendingCatchup {
				next += " catch-up"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", t.Name, t.Schedule, next, last, lastRun)
	}
	tw.Flush()
}

func timerResult(t status.Timer) string {
	switch t.LastResult {
	case "":
		return "never run"
	case "failed":
		if t.LastExit != nil && *t.LastExit >= 0 {
			return fmt.Sprintf("failed (exit %d)", *t.LastExit)
		}
		return "failed"
	case "skipped-overlap":
		return "skipped (previous run still going)"
	default:
		return t.LastResult
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// relative gives t as "in 5m" or "3h12m ago".
func relative(now, t time.Time) string {
	if d := t.Sub(now); d > 0 {
		return "in " + humanDuration(d)
	}
	return humanDuration(now.Sub(t)) + " ago"
}

// humanDuration keeps the two largest units, truncating: 2d3h, 3h12m, 5m3s.
func humanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	two := func(a int64, au string, b int64, bu string) string {
		if b == 0 {
			return fmt.Sprintf("%d%s", a, au)
		}
		return fmt.Sprintf("%d%s%d%s", a, au, b, bu)
	}
	s := int64(d / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return two(s/60, "m", s%60, "s")
	case s < 86400:
		return two(s/3600, "h", s%3600/60, "m")
	default:
		return two(s/86400, "d", s%86400/3600, "h")
	}
}

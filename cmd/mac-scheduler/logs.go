package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/mantas6/mac-scheduler/internal/config"
	"github.com/mantas6/mac-scheduler/internal/daemon"
	"github.com/mantas6/mac-scheduler/internal/logfile"
	"github.com/mantas6/mac-scheduler/internal/paths"
)

func runLogs(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return logs(ctx, args, stdout, stderr)
}

// logs is runLogs with the context that ends -f passed in, for tests.
func logs(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("logs", "logs [-f] [-n N] [UNIT]",
		"Print the last lines of a unit's log, or of the daemon's own log when no\nunit is given. With -f, keep printing new output until interrupted.", stderr)
	follow := flags.Bool("f", false, "keep printing lines as they are written")
	n := flags.Int("n", 50, "print the last `N` lines")
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() > 1 || *n < 0 {
		flags.Usage()
		return 2
	}
	dir, ok := stateDir("logs", stderr)
	if !ok {
		return 1
	}
	logDir := daemon.LogDir(dir)

	unit := daemon.DaemonLog
	if flags.NArg() == 1 {
		unit = flags.Arg(0)
	}
	// The name becomes part of a path.
	valid := unit != "" && !strings.HasPrefix(unit, ".") && !strings.ContainsRune(unit, filepath.Separator)
	path := logfile.Path(logDir, unit)
	if _, err := os.Stat(path); !valid || errors.Is(err, fs.ErrNotExist) {
		if !valid || (unit != daemon.DaemonLog && !configured(unit)) {
			units := loggedUnits(logDir)
			if len(units) == 0 {
				fmt.Fprintf(stderr, "mac-scheduler logs: no log for unit %q, and no unit has a log yet\n", unit)
			} else {
				fmt.Fprintf(stderr, "mac-scheduler logs: no log for unit %q; units with logs: %s\n", unit, strings.Join(units, ", "))
			}
			return 1
		}
		if !*follow {
			fmt.Fprintf(stderr, "mac-scheduler logs: %s has not written a log yet\n", unit)
			return 0
		}
	}

	data, err := logfile.Tail(path, *n)
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler logs: %v\n", err)
		return 1
	}
	stdout.Write(data)
	if *follow {
		if err := logfile.Follow(ctx, path, stdout); err != nil {
			fmt.Fprintf(stderr, "mac-scheduler logs: %v\n", err)
			return 1
		}
	}
	return 0
}

// configured reports whether the default config defines unit, so that a
// unit which has not run yet is not reported as unknown.
func configured(unit string) bool {
	path, err := paths.ConfigFile()
	if err != nil {
		return false
	}
	cfg, err := config.Load(path)
	if err != nil {
		return false
	}
	_, ok := daemon.RunSpec(cfg, unit)
	return ok
}

func loggedUnits(logDir string) []string {
	matches, _ := filepath.Glob(filepath.Join(logDir, "*.log"))
	var units []string
	for _, m := range matches {
		if name := strings.TrimSuffix(filepath.Base(m), ".log"); name != daemon.DaemonLog {
			units = append(units, name)
		}
	}
	slices.Sort(units)
	return units
}

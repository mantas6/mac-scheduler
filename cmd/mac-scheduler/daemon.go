package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mantas6/mac-scheduler/internal/daemon"
	"github.com/mantas6/mac-scheduler/internal/paths"
)

func runDaemon(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("daemon", "daemon [--config PATH]",
		"Run the daemon in the foreground; this is what the launchd agent starts.\n"+
			"SIGHUP reloads the config. SIGTERM or SIGINT stops every unit and exits;\n"+
			"a second one exits at once.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	path, err := configPath()
	if err == nil {
		// The daemon rereads the file on SIGHUP and shows it in status.
		path, err = filepath.Abs(path)
	}
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler daemon: locating config file: %v\n", err)
		return 1
	}
	stateDir, ok := stateDir("daemon", stderr)
	if !ok {
		return 1
	}
	var mirror io.Writer
	if f, ok := stderr.(*os.File); ok && isTerminal(f) {
		mirror = f
	}
	// Run handles SIGINT and SIGTERM itself, so the context is not tied to
	// them: one signal must not count as both the first and the second.
	err = daemon.Run(context.Background(), daemon.Options{
		ConfigPath: path,
		StateDir:   stateDir,
		Version:    resolveVersion(),
		Stderr:     mirror,
	})
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler daemon: %v\n", err)
		return 1
	}
	return 0
}

// isTerminal is a character-device test with /dev/null excluded, which is
// what launchd connects stderr to unless told otherwise. It avoids a
// dependency for the isatty ioctl, whose request number differs per OS.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(fi, null)
}

func stateDir(cmd string, stderr io.Writer) (string, bool) {
	dir, err := paths.StateDir()
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler %s: locating state directory: %v\n", cmd, err)
		return "", false
	}
	return dir, true
}

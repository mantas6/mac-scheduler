package main

import (
	"fmt"
	"io"
	"path/filepath"
	"syscall"

	"github.com/mantas6/mac-scheduler/internal/daemon"
	"github.com/mantas6/mac-scheduler/internal/lock"
	"github.com/mantas6/mac-scheduler/internal/status"
)

func runReload(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("reload", "reload [--config PATH]",
		"Check the config file and, if it is valid, tell the running daemon to reload.\n"+
			"The daemon rereads the file it was started with; --config only chooses which\n"+
			"file is checked here.", stderr)
	configPath := configFlag(flags)
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	cfg, ok := loadConfig("reload", configPath, stderr)
	if !ok {
		return 1
	}
	dir, ok := stateDir("reload", stderr)
	if !ok {
		return 1
	}
	pid, running, err := lock.Holder(daemon.LockPath(dir))
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "mac-scheduler reload: %v\n", err)
		return 1
	case !running:
		fmt.Fprintln(stderr, "mac-scheduler reload: the daemon is not running")
		return 1
	case pid <= 0:
		fmt.Fprintln(stderr, "mac-scheduler reload: the daemon is starting; try again in a moment")
		return 1
	}

	if snap, err := status.Read(daemon.StatusPath(dir)); err == nil && snap.Daemon.Pid == pid {
		if abs, err := filepath.Abs(cfg.Path); err == nil && abs != snap.Daemon.ConfigPath {
			fmt.Fprintf(stderr, "mac-scheduler reload: warning: the daemon reads %s, not %s\n", snap.Daemon.ConfigPath, abs)
		}
	}
	if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
		fmt.Fprintf(stderr, "mac-scheduler reload: signalling pid %d: %v\n", pid, err)
		return 1
	}
	fmt.Fprintf(stdout, "Asked the daemon (pid %d) to reload; run \"mac-scheduler status\" to see the result.\n", pid)
	return 0
}

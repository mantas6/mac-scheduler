package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/mantas6/mac-scheduler/internal/install"
)

func runInstall(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("install", "install [--print] [--bin PATH] [--config PATH]",
		"Set up mac-scheduler as a login service for the current user. This writes a\n"+
			"LaunchAgent to ~/Library/LaunchAgents and loads it, so the daemon starts now\n"+
			"and at every login. No root is needed. A starter config is created when none\n"+
			"exists. Running install again updates the service in place.", stderr)
	configPath := configFlag(flags)
	printOnly := flags.Bool("print", false, "print the LaunchAgent plist and change nothing")
	bin := flags.String("bin", "", "`PATH` of the mac-scheduler binary the service starts (default: this binary)")
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}

	opts, ok := installOptions("install", stdout, stderr)
	if !ok {
		return 1
	}
	path, err := configPath()
	if err == nil {
		opts.ConfigPath, err = filepath.Abs(path)
	}
	if err == nil && *bin != "" {
		opts.Bin, err = filepath.Abs(*bin)
	}
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler install: %v\n", err)
		return 1
	}

	if *printOnly {
		plist, err := install.Plist(opts)
		if err != nil {
			fmt.Fprintf(stderr, "mac-scheduler install: %v\n", err)
			return 1
		}
		stdout.Write(plist)
		return 0
	}
	return launchd("install", install.Install, opts, stderr)
}

func runUninstall(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("uninstall", "uninstall",
		"Stop the login service and remove its LaunchAgent. The config file, the logs\n"+
			"and the timer state are left in place.", stderr)
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	opts, ok := installOptions("uninstall", stdout, stderr)
	if !ok {
		return 1
	}
	return launchd("uninstall", install.Uninstall, opts, stderr)
}

func runRestart(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("restart", "restart",
		"Restart the daemon through launchd. Every service is stopped and started\n"+
			"again. Needed after changing the [daemon] table; for anything else, reload\n"+
			"is enough and leaves unchanged units running.", stderr)
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	opts, ok := installOptions("restart", stdout, stderr)
	if !ok {
		return 1
	}
	return launchd("restart", install.Restart, opts, stderr)
}

func installOptions(cmd string, stdout, stderr io.Writer) (install.Options, bool) {
	opts, err := install.DefaultOptions()
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler %s: %v\n", cmd, err)
		return opts, false
	}
	opts.Out = stdout
	return opts, true
}

func launchd(cmd string, action func(context.Context, install.Options) error, opts install.Options, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := action(ctx, opts); err != nil {
		fmt.Fprintf(stderr, "mac-scheduler %s: %v\n", cmd, err)
		return 1
	}
	return 0
}

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/mantas6/mac-scheduler/internal/config"
	"github.com/mantas6/mac-scheduler/internal/daemon"
	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/shell"
)

// launchdEnv lists the variables kept from the terminal. launchd gives the
// daemon little more than these, and the runner fills in the rest (PATH
// included) the same way for both, so a command that only works because of
// the terminal's environment fails here too.
var launchdEnv = []string{"HOME", "USER", "LOGNAME", "TMPDIR"}

func runExec(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("exec", "exec [--config PATH] UNIT",
		"Run one unit's command once in the foreground, the way the daemon runs it:\n"+
			"through the login shell, with the unit's working directory, env and\n"+
			"interactive setting, and an environment as small as launchd's. Output goes\n"+
			"to the terminal; logs and timer state are not touched, and the daemon need\n"+
			"not be running. The exit status is the command's own.", stderr)
	configPath := configFlag(flags)
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() != 1 {
		flags.Usage()
		return 2
	}
	cfg, ok := loadConfig("exec", configPath, stderr)
	if !ok {
		return 1
	}
	name := flags.Arg(0)
	spec, ok := daemon.RunSpec(cfg, name)
	if !ok {
		fmt.Fprintf(stderr, "mac-scheduler exec: no unit named %q in %s%s\n", name, cfg.Path, unitList(cfg))
		return 1
	}
	sh, err := shell.Discover(context.Background(), cfg.Daemon.Shell)
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler exec: %v\n", err)
		return 1
	}

	// Registered before the start so an early Ctrl-C cannot kill this
	// process and orphan the command, which runs in its own session.
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)

	spec.Stdout, spec.Stderr = stdout, stderr
	r := &runner.ShellRunner{Shell: sh, BaseEnv: baseEnv()}
	p, err := r.Start(spec)
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler exec: failed to start: %v\n", err)
		return 1
	}
	for waiting := true; waiting; {
		select {
		case <-p.Done():
			waiting = false
		case <-sigs:
			p.Stop()
		}
	}

	res := p.Result()
	if hint := daemon.ExitHint(res); hint != "" {
		fmt.Fprintf(stderr, "mac-scheduler exec: %s\n", hint)
	}
	switch {
	case res.Signal != 0:
		return 128 + int(res.Signal)
	case res.ExitCode < 0:
		return 1
	default:
		return res.ExitCode
	}
}

func baseEnv() []string {
	env := []string{}
	for _, k := range launchdEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func unitList(cfg *config.Config) string {
	var names []string
	for _, t := range cfg.Timers {
		names = append(names, t.Name)
	}
	for _, s := range cfg.Services {
		names = append(names, s.Name)
	}
	if len(names) == 0 {
		return ", which defines no units"
	}
	return "; units: " + strings.Join(names, ", ")
}

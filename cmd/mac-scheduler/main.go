// Command mac-scheduler runs timers and services defined in a single TOML file.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

type command struct {
	name    string
	summary string
	run     func(args []string, stdout, stderr io.Writer) int
}

// commands is filled in init because the help command refers back to it.
var commands []command

func init() {
	commands = []command{
		{"help", "Show help for mac-scheduler or a command", runHelp},
		{"version", "Print the version", runVersion},
		{"validate", "Check the config file and list its units", runValidate},
		{"daemon", "Run the daemon in the foreground (started by launchd)", runDaemon},
		{"status", "Show the daemon and the state of every unit", runStatus},
		{"logs", "Print or follow a unit's log, or the daemon's", runLogs},
		{"exec", "Run one unit's command now, as the daemon would", runExec},
		{"reload", "Check the config and tell the daemon to reload it", runReload},
		{"restart", "Restart the daemon through launchd", runRestart},
		{"install", "Set up the daemon as a login service (no root needed)", runInstall},
		{"uninstall", "Stop the login service and remove it", runUninstall},
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mac-scheduler", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(stdout)
			return 0
		}
		usage(stderr)
		return 2
	}
	if fs.NArg() == 0 {
		usage(stdout)
		return 0
	}
	name := fs.Arg(0)
	cmd, ok := lookup(name)
	if !ok {
		fmt.Fprintf(stderr, "mac-scheduler: unknown command %q\n\n", name)
		usage(stderr)
		return 2
	}
	return cmd.run(fs.Args()[1:], stdout, stderr)
}

func lookup(name string) (command, bool) {
	for _, c := range commands {
		if c.name == name {
			return c, true
		}
	}
	return command{}, false
}

func usage(w io.Writer) {
	width := 0
	for _, c := range commands {
		width = max(width, len(c.name))
	}
	fmt.Fprintf(w, "Usage: mac-scheduler <command> [arguments]\n\nCommands:\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-*s  %s\n", width, c.name, c.summary)
	}
	fmt.Fprintf(w, "\nRun \"mac-scheduler help <command>\" for details on a command.\n")
}

// newFlagSet returns a flag set for a subcommand whose -h output and parse
// errors go to stderr.
func newFlagSet(name, synopsis, summary string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: mac-scheduler %s\n\n%s\n", synopsis, summary)
		hasFlags := false
		fs.VisitAll(func(*flag.Flag) { hasFlags = true })
		if hasFlags {
			fmt.Fprintf(stderr, "\nFlags:\n")
			fs.PrintDefaults()
		}
	}
	return fs
}

// parseFlags parses args and maps the outcome to an exit code; ok is false
// when the caller should return code immediately.
func parseFlags(fs *flag.FlagSet, args []string) (code int, ok bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, false
		}
		return 2, false
	}
	return 0, true
}

func runHelp(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("help", "help [command]", "Show help for mac-scheduler or a command.", stderr)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	switch fs.NArg() {
	case 0:
		usage(stdout)
		return 0
	case 1:
		cmd, ok := lookup(fs.Arg(0))
		if !ok {
			fmt.Fprintf(stderr, "mac-scheduler help: unknown command %q\n\n", fs.Arg(0))
			usage(stderr)
			return 2
		}
		// Each command prints its own detailed usage on -h.
		return cmd.run([]string{"-h"}, stdout, stdout)
	default:
		fs.Usage()
		return 2
	}
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("version", "version", "Print the version.", stderr)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	fmt.Fprintf(stdout, "mac-scheduler %s\n", resolveVersion())
	return 0
}

func resolveVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

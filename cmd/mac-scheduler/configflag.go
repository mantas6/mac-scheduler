package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"

	"github.com/mantas6/mac-scheduler/internal/config"
	"github.com/mantas6/mac-scheduler/internal/paths"
)

// configFlag registers --config on flags. The returned function yields the
// path given on the command line, or the default location when none was.
func configFlag(flags *flag.FlagSet) func() (string, error) {
	path := flags.String("config", "", "config file `PATH` (default $XDG_CONFIG_HOME/mac-scheduler/config.toml or ~/.config/mac-scheduler/config.toml)")
	return func() (string, error) {
		if *path != "" {
			return *path, nil
		}
		return paths.ConfigFile()
	}
}

// loadConfig resolves and loads the config file, reporting any failure on
// stderr prefixed with the command name. ok is false when the caller should
// exit with status 1.
func loadConfig(cmd string, configPath func() (string, error), stderr io.Writer) (cfg *config.Config, ok bool) {
	path, err := configPath()
	if err != nil {
		fmt.Fprintf(stderr, "mac-scheduler %s: locating config file: %v\n", cmd, err)
		return nil, false
	}
	cfg, err = config.Load(path)
	var cerr *config.Error
	switch {
	case err == nil:
		return cfg, true
	case errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(stderr, "mac-scheduler %s: config file %s does not exist\n", cmd, path)
	case errors.As(err, &cerr):
		for _, p := range cerr.Problems {
			fmt.Fprintln(stderr, p.String())
		}
		n := len(cerr.Problems)
		fmt.Fprintf(stderr, "mac-scheduler %s: %s has %d %s\n", cmd, path, n, plural(n, "problem", "problems"))
	default:
		fmt.Fprintf(stderr, "mac-scheduler %s: %v\n", cmd, err)
	}
	return nil, false
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Package paths resolves the XDG-style locations used by mac-scheduler.
//
// The same layout is used on macOS and Linux on purpose, so os.UserConfigDir
// (which points at ~/Library/Application Support on darwin) is not used.
package paths

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// AppName is the directory name used under the XDG base directories.
const AppName = "mac-scheduler"

// ConfigFile returns $XDG_CONFIG_HOME/mac-scheduler/config.toml, falling back
// to ~/.config/mac-scheduler/config.toml.
func ConfigFile() (string, error) {
	base, err := xdgDir("XDG_CONFIG_HOME", ".config")
	if err != nil {
		return "", err
	}
	return filepath.Join(base, AppName, "config.toml"), nil
}

// StateDir returns $XDG_STATE_HOME/mac-scheduler, falling back to
// ~/.local/state/mac-scheduler.
func StateDir() (string, error) {
	base, err := xdgDir("XDG_STATE_HOME", filepath.Join(".local", "state"))
	if err != nil {
		return "", err
	}
	return filepath.Join(base, AppName), nil
}

// ExpandHome expands a leading "~" or "~/" to the user's home directory.
// "~user" forms are rejected; any other path is returned unchanged.
func ExpandHome(p string) (string, error) {
	if !strings.HasPrefix(p, "~") {
		return p, nil
	}
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return "", errors.New("paths: ~user expansion is not supported: " + p)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if p == "~" {
		return home, nil
	}
	return filepath.Join(home, p[2:]), nil
}

func xdgDir(env, fallback string) (string, error) {
	// The XDG spec says relative values must be ignored.
	if v := os.Getenv(env); v != "" && filepath.IsAbs(v) {
		return v, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, fallback), nil
}

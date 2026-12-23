// Package shell finds the user's login shell and builds the command line that
// runs a script through it, so units see the environment the user's profile
// sets up rather than launchd's minimal one.
package shell

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
)

// Family groups shells by the syntax used to set environment variables.
type Family int

const (
	FamilyPOSIX Family = iota // sh, bash, zsh, dash, ksh
	FamilyFish
	FamilyOther
)

// String returns a lower-case name for logs.
func (f Family) String() string {
	switch f {
	case FamilyPOSIX:
		return "posix"
	case FamilyFish:
		return "fish"
	default:
		return "other"
	}
}

// FamilyOf classifies a shell by the base name of its path.
func FamilyOf(path string) Family {
	switch filepath.Base(path) {
	case "sh", "bash", "zsh", "dash", "ksh":
		return FamilyPOSIX
	case "fish":
		return FamilyFish
	default:
		return FamilyOther
	}
}

// Shell is a login shell that commands are run through.
type Shell struct {
	Path   string // absolute, executable
	Family Family
	Source string // "config", "dscl", "$SHELL" or "default"
}

// Discover finds the user's login shell. A non-empty override comes from the
// config and must be valid; otherwise the Directory Service record (darwin),
// then $SHELL, then a platform default are tried in turn.
func Discover(ctx context.Context, override string) (Shell, error) {
	if override != "" {
		if err := checkExecutable(override); err != nil {
			return Shell{}, fmt.Errorf("configured shell: %w", err)
		}
		return newShell(override, "config"), nil
	}
	// $SHELL is unreliable under launchd, so the directory record wins.
	if dsclOutput != nil {
		if u, err := user.Current(); err == nil {
			if out, err := dsclOutput(ctx, u.Username); err == nil {
				if p, ok := parseDSCL(out); ok && checkExecutable(p) == nil {
					return newShell(p, "dscl"), nil
				}
			}
		}
	}
	if p := os.Getenv("SHELL"); checkExecutable(p) == nil {
		return newShell(p, "$SHELL"), nil
	}
	if err := checkExecutable(defaultPath); err != nil {
		return Shell{}, fmt.Errorf("no usable login shell: %w", err)
	}
	return newShell(defaultPath, "default"), nil
}

func newShell(path, source string) Shell {
	return Shell{Path: path, Family: FamilyOf(path), Source: source}
}

func checkExecutable(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%q is not an absolute path", path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not executable", path)
	}
	return nil
}

// parseDSCL extracts the path from output such as "UserShell: /bin/zsh".
func parseDSCL(out []byte) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "UserShell:")
	if !ok {
		return "", false
	}
	p := strings.TrimSpace(rest)
	if p == "" || strings.ContainsAny(p, "\r\n") {
		return "", false
	}
	return p, true
}

// InlineEnv reports whether Command applies env inside the script. When it is
// false the caller must put env into the process environment instead.
func (s Shell) InlineEnv() bool {
	return s.Family == FamilyPOSIX || s.Family == FamilyFish
}

// Command returns the executable path and argv (argv[0] included) that run
// command under a login shell, interactive if requested, with env applied
// after the profile has run.
func (s Shell) Command(command string, env map[string]string, interactive bool) (path string, argv []string) {
	// The leading dash in argv[0] is the login convention every shell
	// understands, but bash only honours it for interactive shells unless
	// it was built with NON_INTERACTIVE_LOGIN_SHELLS, which the macOS
	// /bin/bash is not. -l covers that; csh-style shells reject it next to
	// other arguments, so unknown shells get the dash alone.
	argv = []string{"-" + filepath.Base(s.Path)}
	if s.Family != FamilyOther {
		argv = append(argv, "-l")
	}
	if interactive {
		argv = append(argv, "-i")
	}
	return s.Path, append(argv, "-c", s.script(command, env))
}

// script prepends env assignments. They run after the profile because macOS
// /etc/zprofile runs path_helper, which would reorder a PATH passed in the
// process environment. $ is deliberately not escaped so values can refer to
// variables the profile set, such as "$HOME/bin:$PATH".
func (s Shell) script(command string, env map[string]string) string {
	if len(env) == 0 || !s.InlineEnv() {
		return command
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if s.Family == FamilyFish {
			fmt.Fprintf(&b, "set -gx %s \"%s\"\n", k, fishEscaper.Replace(env[k]))
		} else {
			fmt.Fprintf(&b, "export %s=\"%s\"\n", k, posixEscaper.Replace(env[k]))
		}
	}
	b.WriteString(command)
	return b.String()
}

var (
	posixEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`")
	fishEscaper  = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
)

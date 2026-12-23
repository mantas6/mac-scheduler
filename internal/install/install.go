// Package install sets mac-scheduler up as a per-user LaunchAgent, so that
// the daemon starts at login without root.
package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/mantas6/mac-scheduler/internal/config"
	"github.com/mantas6/mac-scheduler/internal/paths"
)

// Label is the launchd job label. It carries no personal or domain data.
const Label = "local.mac-scheduler"

const launchctl = "/bin/launchctl"

// bootstrapRetries, at one pause each, has to outlast the old daemon's
// shutdown, which launchd allows ExitTimeOut (30s) for.
const bootstrapRetries = 35

// bootstrapPause is a variable so that tests do not have to wait.
var bootstrapPause = time.Second

// Options describes what to install and where. DefaultOptions fills it from
// the running process.
type Options struct {
	Bin        string            // absolute path of the mac-scheduler binary
	ConfigPath string            // absolute
	StateDir   string            // absolute
	Home       string            // user's home directory
	UID        int               // selects the gui/<uid> launchd domain
	Env        map[string]string // copied into the plist's EnvironmentVariables
	Out        io.Writer         // progress messages for the user; nil discards them
	GOOS       string            // "" means runtime.GOOS
	// Run executes a command and returns its combined output; nil means
	// os/exec.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// DefaultOptions returns Options for the current user and binary, with Out
// set to os.Stdout.
func DefaultOptions() (Options, error) {
	// Symlinks are deliberately not resolved: a package manager's stable
	// symlink keeps pointing at the right binary across upgrades.
	bin, err := os.Executable()
	if err != nil {
		return Options{}, fmt.Errorf("locating the mac-scheduler binary: %w", err)
	}
	cfg, err := paths.ConfigFile()
	if err != nil {
		return Options{}, fmt.Errorf("locating the config file: %w", err)
	}
	state, err := paths.StateDir()
	if err != nil {
		return Options{}, fmt.Errorf("locating the state directory: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Options{}, fmt.Errorf("locating the home directory: %w", err)
	}
	// launchd does not pass the shell's environment on, so the daemon only
	// finds the same files as this process if these are handed over.
	env := map[string]string{}
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME"} {
		if v := os.Getenv(k); v != "" && filepath.IsAbs(v) {
			env[k] = v
		}
	}
	return Options{
		Bin:        filepath.Clean(bin),
		ConfigPath: cfg,
		StateDir:   state,
		Home:       home,
		UID:        os.Getuid(),
		Env:        env,
		Out:        os.Stdout,
	}, nil
}

// PlistPath returns the LaunchAgent path inside home.
func PlistPath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", Label+".plist")
}

// Install writes the starter config if there is none, writes the LaunchAgent
// and (re)loads it, so that the daemon runs now and at every login. Running
// it again upgrades in place. Warnings from CheckBin are printed to o.Out.
func Install(ctx context.Context, o Options) error {
	if err := o.checkDarwin("install"); err != nil {
		return err
	}
	plist, err := Plist(o)
	if err != nil {
		return err
	}
	if err := o.checkHome(); err != nil {
		return err
	}
	out := o.out()
	for _, w := range CheckBin(o.Bin) {
		fmt.Fprintf(out, "Warning: %s\n", w)
	}

	if err := os.MkdirAll(filepath.Dir(o.ConfigPath), 0o700); err != nil {
		return fmt.Errorf("creating the config directory: %w", err)
	}
	switch err := writeNew(o.ConfigPath, []byte(config.Example), 0o600); {
	case err == nil:
		fmt.Fprintf(out, "Wrote a starter config to %s\n", o.ConfigPath)
	case errors.Is(err, fs.ErrExist):
		fmt.Fprintf(out, "Keeping the existing config at %s\n", o.ConfigPath)
	default:
		return fmt.Errorf("writing the starter config: %w", err)
	}

	// launchd does not create the directory of StandardOutPath.
	if err := os.MkdirAll(filepath.Join(o.StateDir, "logs"), 0o700); err != nil {
		return fmt.Errorf("creating the log directory: %w", err)
	}

	path := PlistPath(o.Home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	if err := writeAtomic(path, plist, 0o644); err != nil {
		return fmt.Errorf("writing the LaunchAgent: %w", err)
	}
	fmt.Fprintf(out, "Wrote the LaunchAgent to %s\n", path)

	// Both usually fail harmlessly: the job is not loaded, or not disabled.
	_, _ = o.launchctl(ctx, "bootout", o.target())
	_, _ = o.launchctl(ctx, "enable", o.target())

	if err := o.bootstrap(ctx, path); err != nil {
		return err
	}
	fmt.Fprintf(out, "Loaded %s into %s: the daemon is running now and starts at every login.\n", Label, o.domain())
	fmt.Fprintf(out, "\nNext steps:\n")
	fmt.Fprintf(out, "  Edit the config:        %s\n", o.ConfigPath)
	fmt.Fprintf(out, "  Check it:               mac-scheduler validate\n")
	fmt.Fprintf(out, "  Apply the changes:      mac-scheduler reload\n")
	fmt.Fprintf(out, "  See what is running:    mac-scheduler status\n")
	return nil
}

// bootstrap retries because right after a bootout the old job may still be
// exiting, and launchctl then fails with "Bootstrap failed: 5: Input/output
// error".
func (o Options) bootstrap(ctx context.Context, path string) error {
	var (
		output []byte
		err    error
	)
	for attempt := 0; attempt <= bootstrapRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("loading the LaunchAgent: %w", ctx.Err())
			case <-time.After(bootstrapPause):
			}
		}
		if output, err = o.launchctl(ctx, "bootstrap", o.domain(), path); err == nil {
			return nil
		}
	}
	return fmt.Errorf("launchctl bootstrap %s %s failed after %d attempts: %v%s",
		o.domain(), path, bootstrapRetries+1, err, formatOutput(output))
}

// Uninstall unloads the LaunchAgent and removes its plist. The config, state
// and logs are left in place. A missing plist is not an error.
func Uninstall(ctx context.Context, o Options) error {
	if err := o.checkDarwin("uninstall"); err != nil {
		return err
	}
	if err := o.checkHome(); err != nil {
		return err
	}
	out := o.out()

	output, err := o.launchctl(ctx, "bootout", o.target())
	switch {
	case err == nil:
		fmt.Fprintf(out, "Stopped and unloaded %s\n", Label)
	case !notLoaded(output):
		// The plist is removed anyway, so the job will not come back at the
		// next login; the user only needs to know it may still be running.
		fmt.Fprintf(out, "Warning: launchctl bootout %s: %v%s\n", o.target(), err, formatOutput(output))
	}

	path := PlistPath(o.Home)
	switch err := os.Remove(path); {
	case err == nil:
		fmt.Fprintf(out, "Removed %s\n", path)
	case errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(out, "No LaunchAgent at %s, nothing to remove\n", path)
	default:
		return err
	}
	fmt.Fprintf(out, "Left in place: the config at %s and the state and logs in %s\n", o.ConfigPath, o.StateDir)
	return nil
}

// Restart asks launchd to kill and restart the running daemon.
func Restart(ctx context.Context, o Options) error {
	if err := o.checkDarwin("restart"); err != nil {
		return err
	}
	output, err := o.launchctl(ctx, "kickstart", "-k", o.target())
	if err != nil {
		return fmt.Errorf("launchctl kickstart -k %s failed: %v%s (if the agent is not loaded, run \"mac-scheduler install\")",
			o.target(), err, formatOutput(output))
	}
	fmt.Fprintf(o.out(), "Restarted %s\n", Label)
	return nil
}

func (o Options) checkDarwin(cmd string) error {
	goos := o.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos != "darwin" {
		return fmt.Errorf("%s only works on macOS, where launchd runs the daemon (this is %s)", cmd, goos)
	}
	return nil
}

func (o Options) checkHome() error {
	if o.Home == "" || !filepath.IsAbs(o.Home) {
		return fmt.Errorf("home directory %q is not an absolute path", o.Home)
	}
	return nil
}

func (o Options) out() io.Writer {
	if o.Out == nil {
		return io.Discard
	}
	return o.Out
}

func (o Options) domain() string { return "gui/" + strconv.Itoa(o.UID) }
func (o Options) target() string { return o.domain() + "/" + Label }

func (o Options) launchctl(ctx context.Context, args ...string) ([]byte, error) {
	if o.Run != nil {
		return o.Run(ctx, launchctl, args...)
	}
	return exec.CommandContext(ctx, launchctl, args...).CombinedOutput()
}

// notLoaded recognises launchctl's answers for a job that is not loaded:
// "Boot-out failed: 3: No such process" and "Could not find specified
// service".
func notLoaded(output []byte) bool {
	return bytes.Contains(output, []byte("No such process")) ||
		bytes.Contains(output, []byte("Could not find"))
}

func formatOutput(output []byte) string {
	s := strings.TrimSpace(string(output))
	if s == "" {
		return ""
	}
	return ": " + s
}

// writeNew creates path with data, failing with fs.ErrExist if it exists.
func writeNew(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// writeAtomic replaces path so that launchd never reads a half-written plist.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

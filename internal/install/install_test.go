package install

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/config"
)

func TestMain(m *testing.M) {
	bootstrapPause = 0
	os.Exit(m.Run())
}

// recorder stands in for launchctl. respond gets the subcommand and how many
// times it has been called, counting from 1; nil means every call succeeds.
type recorder struct {
	calls   []string
	counts  map[string]int
	respond func(sub string, n int) (string, error)
}

func (r *recorder) run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[args[0]]++
	if r.respond == nil {
		return nil, nil
	}
	out, err := r.respond(args[0], r.counts[args[0]])
	return []byte(out), err
}

var errExit = errors.New("exit status 5")

// notLoadedBootout behaves like launchctl on a machine where the job is not
// loaded yet.
func notLoadedBootout(sub string, _ int) (string, error) {
	if sub == "bootout" {
		return "Boot-out failed: 3: No such process\n", errors.New("exit status 3")
	}
	return "", nil
}

func tempOptions(t *testing.T, rec *recorder) (Options, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	var out bytes.Buffer
	return Options{
		Bin:        "/Users/example/go/bin/mac-scheduler",
		ConfigPath: filepath.Join(home, ".config", "mac-scheduler", "config.toml"),
		StateDir:   filepath.Join(home, ".local", "state", "mac-scheduler"),
		Home:       home,
		UID:        501,
		Env:        map[string]string{},
		Out:        &out,
		GOOS:       "darwin",
		Run:        rec.run,
	}, &out
}

func installCalls(o Options) []string {
	return []string{
		"/bin/launchctl bootout gui/501/local.mac-scheduler",
		"/bin/launchctl enable gui/501/local.mac-scheduler",
		"/bin/launchctl bootstrap gui/501 " + PlistPath(o.Home),
	}
}

func assertMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("%s has mode %o, want %o", path, got, want)
	}
}

func TestInstall(t *testing.T) {
	rec := &recorder{respond: notLoadedBootout}
	o, out := tempOptions(t, rec)
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(rec.calls, installCalls(o)) {
		t.Errorf("launchctl calls:\n%s\nwant:\n%s", strings.Join(rec.calls, "\n"), strings.Join(installCalls(o), "\n"))
	}

	cfg, err := os.ReadFile(o.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg) != config.Example {
		t.Errorf("config file is not config.Example")
	}
	assertMode(t, o.ConfigPath, 0o600)
	assertMode(t, filepath.Join(o.StateDir, "logs"), 0o700)
	assertMode(t, PlistPath(o.Home), 0o644)

	want, err := Plist(o)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(PlistPath(o.Home)); err != nil || !bytes.Equal(got, want) {
		t.Errorf("installed plist = %s, %v; want %s", got, err, want)
	}
	assertNoTempFiles(t, filepath.Dir(PlistPath(o.Home)))

	for _, s := range []string{"Wrote a starter config to " + o.ConfigPath, o.ConfigPath, "mac-scheduler status", "mac-scheduler reload"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output does not mention %q:\n%s", s, out)
		}
	}
	if strings.Contains(out.String(), "Warning") {
		t.Errorf("unexpected warning:\n%s", out)
	}
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("%s holds %v, want only the plist", dir, names)
	}
}

func TestInstallKeepsExistingConfig(t *testing.T) {
	rec := &recorder{}
	o, out := tempOptions(t, rec)
	if err := os.MkdirAll(filepath.Dir(o.ConfigPath), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := "[timer.mine]\nevery = \"1h\"\ncommand = \"true\"\n"
	if err := os.WriteFile(o.ConfigPath, []byte(mine), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(o.ConfigPath); string(got) != mine {
		t.Errorf("existing config was changed to:\n%s", got)
	}
	assertMode(t, o.ConfigPath, 0o640)
	if !strings.Contains(out.String(), "Keeping the existing config at "+o.ConfigPath) {
		t.Errorf("output does not say the config was kept:\n%s", out)
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	rec := &recorder{}
	o, out := tempOptions(t, rec)
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.ConfigPath, []byte("# edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(PlistPath(o.Home))
	rec.calls = nil
	out.Reset()

	o.Bin = "/Users/example/bin/mac-scheduler" // an upgrade from a new location
	if err := Install(context.Background(), o); err != nil {
		t.Fatalf("second Install: %v", err)
	}
	if !reflect.DeepEqual(rec.calls, installCalls(o)) {
		t.Errorf("second launchctl calls:\n%s", strings.Join(rec.calls, "\n"))
	}
	if got, _ := os.ReadFile(o.ConfigPath); string(got) != "# edited\n" {
		t.Errorf("second Install changed the config to %q", got)
	}
	second, _ := os.ReadFile(PlistPath(o.Home))
	if bytes.Equal(first, second) || !bytes.Contains(second, []byte(o.Bin)) {
		t.Errorf("second Install did not rewrite the plist:\n%s", second)
	}
	assertMode(t, PlistPath(o.Home), 0o644)
	assertNoTempFiles(t, filepath.Dir(PlistPath(o.Home)))
}

func TestInstallRetriesBootstrap(t *testing.T) {
	rec := &recorder{respond: func(sub string, n int) (string, error) {
		if sub == "bootstrap" && n <= 3 {
			return "Bootstrap failed: 5: Input/output error\n", errExit
		}
		return "", nil
	}}
	o, _ := tempOptions(t, rec)
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if n := rec.counts["bootstrap"]; n != 4 {
		t.Errorf("bootstrap called %d times, want 4", n)
	}
}

func TestInstallBootstrapGivesUp(t *testing.T) {
	rec := &recorder{respond: func(sub string, n int) (string, error) {
		if sub == "bootstrap" {
			return "Bootstrap failed: 5: Input/output error\n", errExit
		}
		return "", nil
	}}
	o, _ := tempOptions(t, rec)
	err := Install(context.Background(), o)
	if err == nil {
		t.Fatal("Install succeeded, want error")
	}
	if n := rec.counts["bootstrap"]; n != 1+bootstrapRetries {
		t.Errorf("bootstrap called %d times, want %d", n, 1+bootstrapRetries)
	}
	for _, s := range []string{"Bootstrap failed: 5: Input/output error", "gui/501", PlistPath(o.Home)} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not contain %q", err, s)
		}
	}
}

func TestInstallBootstrapRetryStopsOnCancel(t *testing.T) {
	bootstrapPause = time.Hour
	t.Cleanup(func() { bootstrapPause = 0 })
	ctx, cancel := context.WithCancel(context.Background())
	rec := &recorder{respond: func(sub string, n int) (string, error) {
		if sub == "bootstrap" {
			cancel()
			return "Bootstrap failed: 5: Input/output error\n", errExit
		}
		return "", nil
	}}
	o, _ := tempOptions(t, rec)
	if err := Install(ctx, o); !errors.Is(err, context.Canceled) {
		t.Errorf("Install() = %v, want context.Canceled", err)
	}
	if n := rec.counts["bootstrap"]; n != 1 {
		t.Errorf("bootstrap called %d times, want 1", n)
	}
}

func TestInstallRefusesOtherOS(t *testing.T) {
	rec := &recorder{}
	o, out := tempOptions(t, rec)
	o.GOOS = "linux"
	err := Install(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "macOS") {
		t.Fatalf("Install() = %v, want an error mentioning macOS", err)
	}
	if entries, _ := os.ReadDir(o.Home); len(entries) != 0 {
		t.Errorf("home was touched: %v", entries)
	}
	if len(rec.calls) != 0 || out.Len() != 0 {
		t.Errorf("calls %v, output %q; want none", rec.calls, out)
	}
}

func TestInstallInvalidOptionsTouchNothing(t *testing.T) {
	rec := &recorder{}
	o, _ := tempOptions(t, rec)
	o.Bin = "mac-scheduler"
	if err := Install(context.Background(), o); err == nil {
		t.Fatal("Install succeeded with a relative Bin")
	}
	if entries, _ := os.ReadDir(o.Home); len(entries) != 0 || len(rec.calls) != 0 {
		t.Errorf("home %v, calls %v; want both empty", entries, rec.calls)
	}
}

func TestInstallPrintsBinWarnings(t *testing.T) {
	rec := &recorder{}
	o, out := tempOptions(t, rec)
	o.Bin = "/opt/homebrew/Cellar/mac-scheduler/1.2.0/bin/mac-scheduler"
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Warning: ") || !strings.Contains(out.String(), "/opt/homebrew/bin/mac-scheduler") {
		t.Errorf("output lacks the Cellar warning:\n%s", out)
	}
}

func TestUninstall(t *testing.T) {
	rec := &recorder{}
	o, out := tempOptions(t, rec)
	path := PlistPath(o.Home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("plist"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Uninstall(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/bin/launchctl bootout gui/501/local.mac-scheduler"}; !reflect.DeepEqual(rec.calls, want) {
		t.Errorf("calls %v, want %v", rec.calls, want)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("plist still exists: %v", err)
	}
	for _, s := range []string{"Removed " + path, o.ConfigPath, o.StateDir} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output does not mention %q:\n%s", s, out)
		}
	}
}

func TestUninstallWithoutPlist(t *testing.T) {
	rec := &recorder{respond: notLoadedBootout}
	o, out := tempOptions(t, rec)
	if err := Uninstall(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 1 {
		t.Errorf("calls %v, want one bootout", rec.calls)
	}
	if strings.Contains(out.String(), "Warning") {
		t.Errorf("a job that is not loaded should not warn:\n%s", out)
	}
	if !strings.Contains(out.String(), "nothing to remove") || !strings.Contains(out.String(), o.ConfigPath) {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestUninstallWarnsOnUnexpectedBootoutFailure(t *testing.T) {
	rec := &recorder{respond: func(string, int) (string, error) {
		return "Boot-out failed: 1: Operation not permitted\n", errors.New("exit status 1")
	}}
	o, out := tempOptions(t, rec)
	if err := Uninstall(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Warning") || !strings.Contains(out.String(), "Operation not permitted") {
		t.Errorf("output lacks the bootout warning:\n%s", out)
	}
}

func TestUninstallRefusesOtherOS(t *testing.T) {
	rec := &recorder{}
	o, _ := tempOptions(t, rec)
	o.GOOS = "linux"
	if err := Uninstall(context.Background(), o); err == nil || len(rec.calls) != 0 {
		t.Errorf("Uninstall() = %v with calls %v, want an error and no calls", err, rec.calls)
	}
}

func TestRestart(t *testing.T) {
	rec := &recorder{}
	o, _ := tempOptions(t, rec)
	if err := Restart(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/bin/launchctl kickstart -k gui/501/local.mac-scheduler"}; !reflect.DeepEqual(rec.calls, want) {
		t.Errorf("calls %v, want %v", rec.calls, want)
	}
}

func TestRestartFailure(t *testing.T) {
	rec := &recorder{respond: func(string, int) (string, error) {
		return "Could not find service \"local.mac-scheduler\" in domain for user gui: 501\n", errors.New("exit status 113")
	}}
	o, _ := tempOptions(t, rec)
	err := Restart(context.Background(), o)
	if err == nil {
		t.Fatal("Restart succeeded, want error")
	}
	for _, s := range []string{"Could not find service", "mac-scheduler install"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not contain %q", err, s)
		}
	}
}

func TestRestartRefusesOtherOS(t *testing.T) {
	rec := &recorder{}
	o, _ := tempOptions(t, rec)
	o.GOOS = "linux"
	if err := Restart(context.Background(), o); err == nil || len(rec.calls) != 0 {
		t.Errorf("Restart() = %v with calls %v, want an error and no calls", err, rec.calls)
	}
}

func TestDefaultOptions(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name                string
		xdgConfig, xdgState string
		config, state       string
		env                 map[string]string
	}{
		{
			name:   "unset",
			config: "/Users/example/.config/mac-scheduler/config.toml",
			state:  "/Users/example/.local/state/mac-scheduler",
			env:    map[string]string{},
		},
		{
			name:      "absolute",
			xdgConfig: "/srv/cfg", xdgState: "/srv/state",
			config: "/srv/cfg/mac-scheduler/config.toml",
			state:  "/srv/state/mac-scheduler",
			env:    map[string]string{"XDG_CONFIG_HOME": "/srv/cfg", "XDG_STATE_HOME": "/srv/state"},
		},
		{
			name:      "relative ignored",
			xdgConfig: "cfg", xdgState: "/srv/state",
			config: "/Users/example/.config/mac-scheduler/config.toml",
			state:  "/srv/state/mac-scheduler",
			env:    map[string]string{"XDG_STATE_HOME": "/srv/state"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", "/Users/example")
			t.Setenv("XDG_CONFIG_HOME", tc.xdgConfig)
			t.Setenv("XDG_STATE_HOME", tc.xdgState)
			o, err := DefaultOptions()
			if err != nil {
				t.Fatal(err)
			}
			want := Options{
				Bin:        filepath.Clean(exe),
				ConfigPath: tc.config,
				StateDir:   tc.state,
				Home:       "/Users/example",
				UID:        os.Getuid(),
				Env:        tc.env,
			}
			if o.Out != os.Stdout {
				t.Errorf("Out = %v, want os.Stdout", o.Out)
			}
			if o.GOOS != "" || o.Run != nil {
				t.Errorf("GOOS %q, Run set %v; want defaults", o.GOOS, o.Run != nil)
			}
			o.Out = nil
			if !reflect.DeepEqual(o, want) {
				t.Errorf("DefaultOptions() = %+v\nwant %+v", o, want)
			}
		})
	}
}

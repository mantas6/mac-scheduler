package shell

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFamilyOf(t *testing.T) {
	for path, want := range map[string]Family{
		"/bin/sh":                  FamilyPOSIX,
		"/bin/bash":                FamilyPOSIX,
		"/bin/zsh":                 FamilyPOSIX,
		"/bin/dash":                FamilyPOSIX,
		"/bin/ksh":                 FamilyPOSIX,
		"/opt/homebrew/bin/fish":   FamilyFish,
		"/opt/homebrew/bin/nu":     FamilyOther,
		"/usr/local/bin/xonsh":     FamilyOther,
		"/opt/homebrew/bin/bash-5": FamilyOther,
	} {
		if got := FamilyOf(path); got != want {
			t.Errorf("FamilyOf(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestParseDSCL(t *testing.T) {
	tests := []struct {
		out  string
		want string
		ok   bool
	}{
		{"UserShell: /bin/zsh\n", "/bin/zsh", true},
		{"UserShell: /opt/homebrew/bin/fish  \t\n\n", "/opt/homebrew/bin/fish", true},
		{"UserShell:\n /bin/bash\n", "/bin/bash", true},
		{"UserShell:\n", "", false},
		{"", "", false},
		{"No such key: UserShell\n", "", false},
		{"<dscl_cmd> DS Error: -14136 (eDSRecordNotFound)\n", "", false},
		{"UserShell: /bin/zsh\nUserShell: /bin/bash\n", "", false},
	}
	for _, tt := range tests {
		got, ok := parseDSCL([]byte(tt.out))
		if got != tt.want || ok != tt.ok {
			t.Errorf("parseDSCL(%q) = %q, %v; want %q, %v", tt.out, got, ok, tt.want, tt.ok)
		}
	}
}

// fakeEnv replaces the platform hooks and $SHELL for one test.
func fakeEnv(t *testing.T, dscl func(context.Context, string) ([]byte, error), def, shellEnv string) {
	t.Helper()
	oldDSCL, oldDef := dsclOutput, defaultPath
	t.Cleanup(func() { dsclOutput, defaultPath = oldDSCL, oldDef })
	dsclOutput, defaultPath = dscl, def
	t.Setenv("SHELL", shellEnv)
}

func dsclReturns(out string, err error) func(context.Context, string) ([]byte, error) {
	return func(context.Context, string) ([]byte, error) { return []byte(out), err }
}

func TestDiscover(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	zsh := mk("zsh", 0o755)
	fish := mk("fish", 0o755)
	bash := mk("bash", 0o755)
	sh := mk("sh", 0o755)
	noexec := mk("noexec", 0o644)
	subdir := filepath.Join(dir, "dir")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")

	tests := []struct {
		name     string
		override string
		dscl     func(context.Context, string) ([]byte, error)
		shellEnv string
		def      string
		want     Shell
		wantErr  bool
	}{
		{name: "override wins", override: fish, dscl: dsclReturns("UserShell: "+zsh, nil), shellEnv: bash, def: sh,
			want: Shell{fish, FamilyFish, "config"}},
		{name: "relative override", override: "zsh", dscl: dsclReturns("UserShell: "+zsh, nil), shellEnv: bash, def: sh, wantErr: true},
		{name: "missing override", override: missing, shellEnv: bash, def: sh, wantErr: true},
		{name: "non-executable override", override: noexec, shellEnv: bash, def: sh, wantErr: true},
		{name: "directory override", override: subdir, shellEnv: bash, def: sh, wantErr: true},
		{name: "dscl", dscl: dsclReturns("UserShell: "+zsh+"  \n", nil), shellEnv: bash, def: sh,
			want: Shell{zsh, FamilyPOSIX, "dscl"}},
		{name: "dscl error", dscl: dsclReturns("UserShell: "+zsh, errors.New("exit status 56")), shellEnv: bash, def: sh,
			want: Shell{bash, FamilyPOSIX, "$SHELL"}},
		{name: "dscl unexpected output", dscl: dsclReturns("DS Error: -14136\n", nil), shellEnv: bash, def: sh,
			want: Shell{bash, FamilyPOSIX, "$SHELL"}},
		{name: "dscl non-executable", dscl: dsclReturns("UserShell: "+noexec, nil), shellEnv: bash, def: sh,
			want: Shell{bash, FamilyPOSIX, "$SHELL"}},
		{name: "dscl relative", dscl: dsclReturns("UserShell: zsh", nil), shellEnv: bash, def: sh,
			want: Shell{bash, FamilyPOSIX, "$SHELL"}},
		{name: "no dscl", shellEnv: bash, def: sh,
			want: Shell{bash, FamilyPOSIX, "$SHELL"}},
		{name: "relative $SHELL", shellEnv: "bash", def: sh,
			want: Shell{sh, FamilyPOSIX, "default"}},
		{name: "non-executable $SHELL", shellEnv: noexec, def: sh,
			want: Shell{sh, FamilyPOSIX, "default"}},
		{name: "empty $SHELL", shellEnv: "", def: sh,
			want: Shell{sh, FamilyPOSIX, "default"}},
		{name: "unusable default", dscl: dsclReturns("", nil), shellEnv: missing, def: missing, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeEnv(t, tt.dscl, tt.def, tt.shellEnv)
			got, err := Discover(context.Background(), tt.override)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Discover = %+v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("Discover = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDiscoverPassesUsername(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	var got string
	fakeEnv(t, func(_ context.Context, name string) ([]byte, error) {
		got = name
		return nil, errors.New("fake")
	}, "/bin/sh", "")
	if _, err := Discover(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if got != u.Username {
		t.Fatalf("dscl asked for %q, want %q", got, u.Username)
	}
}

func TestCommandArgv(t *testing.T) {
	env := map[string]string{"B": "2", "A": `x"y`}
	tests := []struct {
		name        string
		sh          Shell
		env         map[string]string
		interactive bool
		want        []string
	}{
		{"zsh login", Shell{Path: "/bin/zsh", Family: FamilyPOSIX}, nil, false,
			[]string{"-zsh", "-l", "-c", "run"}},
		{"zsh interactive", Shell{Path: "/bin/zsh", Family: FamilyPOSIX}, nil, true,
			[]string{"-zsh", "-l", "-i", "-c", "run"}},
		{"posix env", Shell{Path: "/bin/bash", Family: FamilyPOSIX}, env, false,
			[]string{"-bash", "-l", "-c", "export A=\"x\\\"y\"\nexport B=\"2\"\nrun"}},
		{"fish env interactive", Shell{Path: "/opt/homebrew/bin/fish", Family: FamilyFish}, env, true,
			[]string{"-fish", "-l", "-i", "-c", "set -gx A \"x\\\"y\"\nset -gx B \"2\"\nrun"}},
		{"other ignores env", Shell{Path: "/opt/homebrew/bin/nu", Family: FamilyOther}, env, false,
			[]string{"-nu", "-c", "run"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, argv := tt.sh.Command("run", tt.env, tt.interactive)
			if path != tt.sh.Path {
				t.Errorf("path = %q, want %q", path, tt.sh.Path)
			}
			if !reflect.DeepEqual(argv, tt.want) {
				t.Errorf("argv = %q, want %q", argv, tt.want)
			}
		})
	}
}

func TestInlineEnv(t *testing.T) {
	for f, want := range map[Family]bool{FamilyPOSIX: true, FamilyFish: true, FamilyOther: false} {
		if got := (Shell{Family: f}).InlineEnv(); got != want {
			t.Errorf("%v: InlineEnv = %v, want %v", f, got, want)
		}
	}
}

func TestFishEscaping(t *testing.T) {
	_, argv := Shell{Path: "/usr/bin/fish", Family: FamilyFish}.Command("x", map[string]string{"K": "a\\b\"c`d$HOME"}, false)
	want := "set -gx K \"a\\\\b\\\"c`d$HOME\"\nx"
	if got := argv[len(argv)-1]; got != want {
		t.Fatalf("script = %q, want %q", got, want)
	}
}

// trickyValues must survive a round trip through the shell unchanged.
var trickyValues = []string{
	"",
	"plain",
	"with  spaces ",
	`double "quotes"`,
	"single 'quotes'",
	`back\slash`,
	`trailing\`,
	`\"`,
	"back`tick`",
	"new\nline\n",
	"tab\tand !bang ~tilde *glob ;semi &amp |pipe",
	"ünïcödé",
}

// run executes a shell's Command with a clean environment rooted at home.
func run(t *testing.T, sh Shell, home, command string, env map[string]string, interactive bool) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	path, argv := sh.Command(command, env, interactive)
	cmd := exec.CommandContext(ctx, path)
	cmd.Args = argv
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "TERM=dumb"}
	// Without a session of its own an interactive shell would compete for
	// the test's terminal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %q: %v\nstderr:\n%s", path, argv, err, stderr.String())
	}
	return string(out)
}

// TestEnvRoundTrip runs each available shell and checks every value arrives
// unchanged, except that $HOME expands.
func TestEnvRoundTrip(t *testing.T) {
	for _, name := range []string{"/bin/sh", "bash", "zsh", "dash", "ksh", "fish"} {
		t.Run(name, func(t *testing.T) {
			path, err := exec.LookPath(name)
			if err != nil {
				t.Skipf("%s not installed", name)
			}
			home := t.TempDir()
			env := map[string]string{"REF": "$HOME/bin"}
			var keys []string
			for i, v := range trickyValues {
				k := "V" + string(rune('A'+i))
				env[k] = v
				keys = append(keys, k)
			}
			var cmd strings.Builder
			for _, k := range append(keys, "REF") {
				cmd.WriteString(`printf '%s\0' "$` + k + `"; `)
			}
			out := run(t, Shell{Path: path, Family: FamilyOf(path)}, home, cmd.String(), env, false)
			got := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
			want := append(slices.Clone(trickyValues), home+"/bin")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("round trip:\n got %q\nwant %q", got, want)
			}
		})
	}
}

// writeStartupFiles makes each file append its own name to $HOME/marker.
func writeStartupFiles(t *testing.T, home string, names ...string) {
	t.Helper()
	for _, name := range names {
		body := "echo " + name + ` >> "$HOME/marker"` + "\n"
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readMarker(t *testing.T, home string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, "marker"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

func TestStartupFiles(t *testing.T) {
	tests := []struct {
		shell       string
		interactive bool
		read        []string
		notRead     []string
	}{
		{"zsh", false, []string{".zprofile"}, []string{".zshrc"}},
		{"zsh", true, []string{".zprofile", ".zshrc"}, nil},
		{"bash", false, []string{".bash_profile"}, []string{".bashrc"}},
		// A login bash never reads .bashrc itself, interactive or not.
		{"bash", true, []string{".bash_profile"}, nil},
	}
	for _, tt := range tests {
		name := tt.shell + "/login"
		if tt.interactive {
			name = tt.shell + "/interactive"
		}
		t.Run(name, func(t *testing.T) {
			path, err := exec.LookPath(tt.shell)
			if err != nil {
				t.Skipf("%s not installed", tt.shell)
			}
			home := t.TempDir()
			writeStartupFiles(t, home, ".zprofile", ".zshrc", ".bash_profile", ".bashrc")
			run(t, Shell{Path: path, Family: FamilyPOSIX}, home, "echo ran >> \"$HOME/marker\"", nil, tt.interactive)
			got := readMarker(t, home)
			if len(got) == 0 || got[len(got)-1] != "ran" {
				t.Fatalf("marker = %q, want the command to run last", got)
			}
			for _, f := range tt.read {
				if !slices.Contains(got, f) {
					t.Errorf("%s was not read; marker = %q", f, got)
				}
			}
			for _, f := range tt.notRead {
				if slices.Contains(got, f) {
					t.Errorf("%s was read; marker = %q", f, got)
				}
			}
		})
	}
}

// TestEnvAfterProfile checks that env is applied after the profile, so a PATH
// built by the profile can be extended and a profile value overridden.
func TestEnvAfterProfile(t *testing.T) {
	tests := []struct{ shell, profile string }{
		{"/bin/sh", ".profile"},
		{"zsh", ".zprofile"},
		{"bash", ".bash_profile"},
		{"dash", ".profile"},
		{"ksh", ".profile"},
	}
	for _, tt := range tests {
		t.Run(tt.shell, func(t *testing.T) {
			path, err := exec.LookPath(tt.shell)
			if err != nil {
				t.Skipf("%s not installed", tt.shell)
			}
			home := t.TempDir()
			profile := "export FOO=profile\nexport PATH=\"/from-profile:$PATH\"\n"
			if err := os.WriteFile(filepath.Join(home, tt.profile), []byte(profile), 0o644); err != nil {
				t.Fatal(err)
			}
			env := map[string]string{"FOO": "config", "PATH": "$HOME/bin:$PATH"}
			out := run(t, Shell{Path: path, Family: FamilyPOSIX}, home, `printf '%s|%s' "$FOO" "$PATH"`, env, false)
			foo, gotPath, _ := strings.Cut(out, "|")
			if foo != "config" {
				t.Errorf("FOO = %q, want config", foo)
			}
			if want := home + "/bin:/from-profile:"; !strings.HasPrefix(gotPath, want) {
				t.Errorf("PATH = %q, want prefix %q", gotPath, want)
			}
		})
	}
}

package config

import (
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

const home = "/Users/example"

func mustParse(t *testing.T, src string) *Config {
	t.Helper()
	cfg, err := Parse([]byte(src), "config.toml")
	if err != nil {
		t.Fatalf("Parse:\n%v", err)
	}
	return cfg
}

func problemStrings(t *testing.T, err error) []string {
	t.Helper()
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("error is %T (%v), want *Error", err, err)
	}
	out := make([]string, len(cerr.Problems))
	for i, p := range cerr.Problems {
		out[i] = p.String()
	}
	return out
}

func TestEmptyConfigIsValid(t *testing.T) {
	t.Setenv("HOME", home)
	for _, src := range []string{"", "# nothing here\n", "[daemon]\n", "[timer]\n[service]\n"} {
		cfg := mustParse(t, src)
		if len(cfg.Timers) != 0 || len(cfg.Services) != 0 {
			t.Errorf("%q: got units %v %v", src, cfg.Timers, cfg.Services)
		}
		if cfg.Path != "config.toml" {
			t.Errorf("%q: Path = %q", src, cfg.Path)
		}
	}
}

func TestDefaults(t *testing.T) {
	t.Setenv("HOME", home)
	cfg := mustParse(t, `
[timer.a]
command = "true"
cron = "@daily"

[timer.b]
command = "true"
every = "1m"

[service.c]
command = "sleep 100"
`)
	wantDaemon := Daemon{
		LogMaxBytes:    10 << 20,
		LogKeep:        3,
		CatchupDelay:   time.Minute,
		CatchupStagger: 10 * time.Second,
	}
	if cfg.Daemon != wantDaemon {
		t.Errorf("Daemon = %+v, want %+v", cfg.Daemon, wantDaemon)
	}
	unit := func(name, cmd string) Unit {
		return Unit{
			Name: name, Command: cmd, WorkingDir: home, Env: map[string]string{},
			Enabled: true, StopTimeout: 10 * time.Second,
		}
	}
	wantTimers := []Timer{
		{Unit: unit("a", "true"), Cron: "@daily"},
		{Unit: unit("b", "true"), Every: time.Minute},
	}
	if !reflect.DeepEqual(cfg.Timers, wantTimers) {
		t.Errorf("Timers =\n%+v\nwant\n%+v", cfg.Timers, wantTimers)
	}
	wantServices := []Service{{
		Unit: unit("c", "sleep 100"), Restart: RestartAlways,
		RestartDelay: time.Second, RestartMaxDelay: time.Minute,
	}}
	if !reflect.DeepEqual(cfg.Services, wantServices) {
		t.Errorf("Services =\n%+v\nwant\n%+v", cfg.Services, wantServices)
	}
}

func TestExplicitValuesHonoured(t *testing.T) {
	t.Setenv("HOME", home)
	cfg, err := Load(filepath.Join("testdata", "full.toml"))
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		Path: filepath.Join("testdata", "full.toml"),
		Daemon: Daemon{
			Shell: "/bin/zsh", Interactive: true, LogMaxBytes: 5 << 20, LogKeep: 0,
			CatchupDelay: 2 * time.Minute, CatchupStagger: 0,
		},
		Timers: []Timer{
			{
				Unit: Unit{
					Name: "backup", Description: "Nightly backup", Command: "restic backup ~/Documents",
					WorkingDir: home + "/backups",
					Env:        map[string]string{"RESTIC_REPOSITORY": "$HOME/backup", "_X1": ""},
					Enabled:    false, Interactive: false, StopTimeout: 20 * time.Second,
				},
				Cron: "0 3 * * *", Timezone: "Europe/Vilnius", Persistent: true,
				RandomDelay: 15 * time.Minute, Timeout: 24 * time.Hour,
			},
			{
				Unit: Unit{
					Name: "mail-sync", Command: "mbsync -a", WorkingDir: home, Env: map[string]string{},
					Enabled: true, Interactive: true, StopTimeout: 10 * time.Second,
				},
				Every: 15 * time.Minute,
			},
		},
		Services: []Service{{
			Unit: Unit{
				Name: "syncthing", Description: "File sync", Command: "syncthing serve --no-browser",
				WorkingDir: "/opt/sync", Env: map[string]string{},
				Enabled: true, Interactive: false, StopTimeout: time.Second,
			},
			Restart: RestartOnFailure, RestartDelay: 2 * time.Second, RestartMaxDelay: 2 * time.Second,
		}},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("Load =\n%+v\nwant\n%+v", cfg, want)
	}
}

func TestUnitsSortedByName(t *testing.T) {
	t.Setenv("HOME", home)
	cfg := mustParse(t, `
[service.zz]
command = "x"
[timer.m]
command = "x"
every = "1h"
[service.aa]
command = "x"
[timer.b]
command = "x"
every = "1h"
`)
	var names []string
	for _, tm := range cfg.Timers {
		names = append(names, tm.Name)
	}
	for _, s := range cfg.Services {
		names = append(names, s.Name)
	}
	if want := []string{"b", "m", "aa", "zz"}; !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
}

func TestValues(t *testing.T) {
	t.Setenv("HOME", home)
	cases := []struct {
		name  string
		src   string
		check func(*Config) bool
	}{
		{"day durations", "[timer.a]\ncommand = \"x\"\nevery = \"1d12h\"\n",
			func(c *Config) bool { return c.Timers[0].Every == 36*time.Hour }},
		{"minimum interval", "[timer.a]\ncommand = \"x\"\nevery = \"10s\"\n",
			func(c *Config) bool { return c.Timers[0].Every == 10*time.Second }},
		{"empty timezone means system zone", "[timer.a]\ncommand = \"x\"\ncron = \"@hourly\"\ntimezone = \"\"\n",
			func(c *Config) bool { return c.Timers[0].Timezone == "" }},
		{"unit inherits daemon interactive", "[daemon]\ninteractive = true\n[service.a]\ncommand = \"x\"\n",
			func(c *Config) bool { return c.Services[0].Interactive }},
		{"unit overrides daemon interactive", "[daemon]\ninteractive = true\n[service.a]\ncommand = \"x\"\ninteractive = false\n",
			func(c *Config) bool { return !c.Services[0].Interactive }},
		{"explicit enabled false", "[service.a]\ncommand = \"x\"\nenabled = false\n",
			func(c *Config) bool { return !c.Services[0].Enabled }},
		{"log_keep zero", "[daemon]\nlog_keep = 0\n",
			func(c *Config) bool { return c.Daemon.LogKeep == 0 }},
		{"log_max_mb one", "[daemon]\nlog_max_mb = 1\n",
			func(c *Config) bool { return c.Daemon.LogMaxBytes == 1<<20 }},
		{"explicit zero durations", "[daemon]\ncatchup_delay = \"0s\"\ncatchup_stagger = \"0\"\n",
			func(c *Config) bool { return c.Daemon.CatchupDelay == 0 && c.Daemon.CatchupStagger == 0 }},
		{"restart_delay above default cap raises the cap", "[service.a]\ncommand = \"x\"\nrestart_delay = \"2m\"\n",
			func(c *Config) bool { return c.Services[0].RestartMaxDelay == 2*time.Minute }},
		{"stop_timeout at maximum", "[service.a]\ncommand = \"x\"\nstop_timeout = \"20s\"\n",
			func(c *Config) bool { return c.Services[0].StopTimeout == 20*time.Second }},
		{"working_dir cleaned", "[service.a]\ncommand = \"x\"\nworking_dir = \"~/a/../b/\"\n",
			func(c *Config) bool { return c.Services[0].WorkingDir == home+"/b" }},
		{"command kept verbatim", "[service.a]\ncommand = \"  echo hi  \"\n",
			func(c *Config) bool { return c.Services[0].Command == "  echo hi  " }},
		{"64-character name", "[service." + strings.Repeat("a", 64) + "]\ncommand = \"x\"\n",
			func(c *Config) bool { return len(c.Services[0].Name) == 64 }},
		{"name with digits, dash and underscore", "[service.0a_b-c]\ncommand = \"x\"\n",
			func(c *Config) bool { return c.Services[0].Name == "0a_b-c" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if cfg := mustParse(t, tc.src); !tc.check(cfg) {
				t.Errorf("unexpected config: %+v", cfg)
			}
		})
	}
}

func TestProblems(t *testing.T) {
	t.Setenv("HOME", home)
	cases := []struct {
		name string
		src  string
		want []string
	}{
		// Syntax and structure.
		{"syntax error", "[daemon]\nlog_keep = \n",
			[]string{"config.toml:2:12: unexpected character U+000A at start of value"}},
		{"unterminated table header", "[timer.a\n",
			[]string{"config.toml:1:9: expected ']' to close table name"}},
		{"duplicate table", "[service.a]\ncommand = \"x\"\n[service.a]\n",
			[]string{"config.toml:3:2: table a already exists"}},
		{"timer is not a table", "timer = 1\n",
			[]string{"config.toml:1:9: timers must be tables named [timer.NAME]"}},
		{"timer without a name", "[timer]\ncommand = \"x\"\n",
			[]string{"config.toml:2:11: timers must be tables named [timer.NAME]"}},
		{"service array", "[[service]]\ncommand = \"x\"\n",
			[]string{"config.toml:1:3: units must be tables named [timer.NAME] or [service.NAME], not [[arrays]]"}},
		{"daemon is not a table", "daemon = \"x\"\n",
			[]string{"config.toml:1:10: daemon must be a table, [daemon]"}},

		// Unknown keys.
		{"unknown key with suggestion",
			"# leading comment\n" + strings.Repeat("\n", 9) +
				"[service.syncthing]\ncommand = \"x\"\nrestart = \"always\"\nrestat = \"always\"\n",
			[]string{`config.toml:14:1: unknown key "restat" in [service.syncthing] (did you mean "restart"?)`}},
		{"unknown key without suggestion", "[timer.a]\ncommand = \"x\"\nevery = \"1h\"\ncolour = \"red\"\n",
			[]string{`config.toml:4:1: unknown key "colour" in [timer.a]`}},
		{"unknown key in daemon", "[daemon]\n  shel = \"/bin/zsh\"\n",
			[]string{`config.toml:2:3: unknown key "shel" in [daemon] (did you mean "shell"?)`}},
		{"unknown top-level table", "[timers.a]\ncommand = \"x\"\n",
			[]string{`config.toml:1:2: unknown key "timers" at the top level (did you mean "timer"?)`}},
		{"unknown top-level key", "verbose = true\n",
			[]string{`config.toml:1:1: unknown key "verbose" at the top level`}},
		{"unknown subtable of a unit", "[timer.a]\ncommand = \"x\"\nevery = \"1h\"\n[timer.a.evry]\nx = 1\n",
			[]string{`config.toml:4:2: unknown key "evry" in [timer.a] (did you mean "every"?)`}},
		{"timer-only key on a service", "[service.a]\ncommand = \"x\"\ncron = \"@daily\"\n",
			[]string{`config.toml:3:1: unknown key "cron" in [service.a]`}},
		{"keys are case-sensitive", "[service.a]\nCommand = \"x\"\nENV = {}\n",
			[]string{`service.a: unknown key "Command" (did you mean "command"?)`, `service.a: unknown key "ENV" (did you mean "env"?)`}},
		{"table names are case-sensitive", "[Daemon]\nlog_keep = 1\n[Timer.a]\ncommand = \"x\"\nevery = \"1h\"\n",
			[]string{`top level: unknown key "Daemon" (did you mean "daemon"?)`, `top level: unknown key "Timer" (did you mean "timer"?)`}},
		{"case mismatch next to a misspelling", "[service.a]\nCommand = \"x\"\nrestat = \"always\"\n",
			[]string{`config.toml:3:1: unknown key "restat" in [service.a] (did you mean "restart"?)`, `service.a: unknown key "Command" (did you mean "command"?)`}},

		// Names.
		{"uppercase name", "[service.Web]\ncommand = \"x\"\n",
			[]string{`service.Web: invalid name "Web": use 1 to 64 characters from a-z, 0-9, "-" and "_", starting with a letter or digit`}},
		{"leading dash", "[timer.-a]\ncommand = \"x\"\nevery = \"1h\"\n",
			[]string{`timer.-a: invalid name "-a": use 1 to 64 characters from a-z, 0-9, "-" and "_", starting with a letter or digit`}},
		{"name too long", "[service." + strings.Repeat("a", 65) + "]\ncommand = \"x\"\n",
			[]string{"service." + strings.Repeat("a", 65) + `: invalid name "` + strings.Repeat("a", 65) + `": use 1 to 64 characters from a-z, 0-9, "-" and "_", starting with a letter or digit`}},
		{"quoted name with a dot", "[service.\"a.b\"]\ncommand = \"x\"\n",
			[]string{`service.a.b: invalid name "a.b": use 1 to 64 characters from a-z, 0-9, "-" and "_", starting with a letter or digit`}},
		{"same name as timer and service",
			"[timer.sync]\ncommand = \"x\"\nevery = \"1h\"\n[service.sync]\ncommand = \"y\"\n",
			[]string{`service.sync: name "sync" is also used by timer.sync; timers and services share one namespace`}},
		{"reserved name", "[service.daemon]\ncommand = \"x\"\n",
			[]string{`service.daemon: name "daemon" is reserved: its log file would be the daemon's own log`}},
		{"reserved launchd name", "[timer.launchd]\ncommand = \"x\"\nevery = \"1m\"\n",
			[]string{`timer.launchd: name "launchd" is reserved: its log file would be the log launchd writes for the daemon`}},

		// Command.
		{"command missing", "[service.a]\n",
			[]string{"service.a.command: is required"}},
		{"command blank", "[service.a]\ncommand = \" \\t\\n \"\n",
			[]string{"service.a.command: must not be empty"}},
		{"command not a string", "[service.a]\ncommand = [\"ls\", \"-l\"]\n",
			[]string{"service.a.command: must be a string, not an array"}},

		// Timer schedules.
		{"neither cron nor every", "[timer.a]\ncommand = \"x\"\n",
			[]string{"timer.a: one of cron and every is required"}},
		{"both cron and every", "[timer.a]\ncommand = \"x\"\ncron = \"@daily\"\nevery = \"1h\"\n",
			[]string{"timer.a: cron and every are mutually exclusive; set only one"}},
		{"bad cron", "[timer.backup]\ncommand = \"x\"\ncron = \"0 25 * * *\"\n",
			[]string{`timer.backup.cron: cron "0 25 * * *": hour: 25 out of range 0-23`}},
		{"bad every", "[timer.a]\ncommand = \"x\"\nevery = \"soon\"\n",
			[]string{`timer.a.every: invalid duration "soon"`}},
		{"every below minimum", "[timer.a]\ncommand = \"x\"\nevery = \"5s\"\n",
			[]string{"timer.a.every: interval 5s is shorter than the minimum of 10s"}},
		{"every not a string", "[timer.a]\ncommand = \"x\"\nevery = 60\n",
			[]string{`timer.a.every: must be a duration string such as "15m", not an integer`}},
		{"timezone with every", "[timer.a]\ncommand = \"x\"\nevery = \"1h\"\ntimezone = \"UTC\"\n",
			[]string{"timer.a.timezone: is only valid together with cron"}},
		{"unknown timezone", "[timer.a]\ncommand = \"x\"\ncron = \"@daily\"\ntimezone = \"Mars/Olympus\"\n",
			[]string{`timer.a.timezone: unknown time zone "Mars/Olympus"`}},

		// Durations.
		{"negative duration", "[timer.a]\ncommand = \"x\"\nevery = \"1h\"\ntimeout = \"-1s\"\n",
			[]string{`timer.a.timeout: invalid duration "-1s": negative durations are not allowed`}},
		{"invalid duration", "[timer.a]\ncommand = \"x\"\nevery = \"1h\"\nrandom_delay = \"5 minutes\"\n",
			[]string{`timer.a.random_delay: invalid duration "5 minutes"`}},
		{"duration not a string", "[daemon]\ncatchup_delay = 60\ncatchup_stagger = 1.5\n",
			[]string{
				`daemon.catchup_delay: must be a duration string such as "10s", not an integer`,
				`daemon.catchup_stagger: must be a duration string such as "10s", not a float`,
			}},
		{"negative catch-up", "[daemon]\ncatchup_stagger = \"-10s\"\n",
			[]string{`daemon.catchup_stagger: invalid duration "-10s": negative durations are not allowed`}},
		{"stop_timeout zero", "[service.a]\ncommand = \"x\"\nstop_timeout = \"0s\"\n",
			[]string{"service.a.stop_timeout: must be more than 0"}},
		{"stop_timeout too long", "[timer.a]\ncommand = \"x\"\nevery = \"1h\"\nstop_timeout = \"21s\"\n",
			[]string{"timer.a.stop_timeout: 21s is more than the maximum of 20s, which keeps shutdown within launchd's 30s exit timeout"}},
		{"restart_delay zero", "[service.a]\ncommand = \"x\"\nrestart_delay = \"0s\"\n",
			[]string{"service.a.restart_delay: must be more than 0"}},
		{"restart_max_delay below restart_delay", "[service.a]\ncommand = \"x\"\nrestart_delay = \"10s\"\nrestart_max_delay = \"5s\"\n",
			[]string{"service.a.restart_max_delay: 5s is below restart_delay 10s"}},
		{"restart_max_delay below default restart_delay", "[service.a]\ncommand = \"x\"\nrestart_max_delay = \"500ms\"\n",
			[]string{"service.a.restart_max_delay: 500ms is below restart_delay 1s"}},

		// Restart policy.
		{"bad restart", "[service.web]\ncommand = \"x\"\nrestart = \"sometimes\"\n",
			[]string{`service.web.restart: "sometimes" is not one of "always", "on-failure"`}},
		{"restart not a string", "[service.web]\ncommand = \"x\"\nrestart = true\n",
			[]string{"service.web.restart: must be a string, not a boolean"}},

		// Environment.
		{"bad env names", "[service.a]\ncommand = \"x\"\nenv = { 1X = \"a\", \"A-B\" = \"b\", OK_1 = \"c\" }\n",
			[]string{`service.a.env: invalid variable name "1X"`, `service.a.env: invalid variable name "A-B"`}},
		{"env not a table", "[service.a]\ncommand = \"x\"\nenv = \"A=1\"\n",
			[]string{"service.a.env: must be a table, not a string"}},
		{"env value not a string", "[service.a]\ncommand = \"x\"\n[service.a.env]\nPORT = 8080\n",
			[]string{"service.a.env.PORT: must be a string, not an integer"}},

		// Paths.
		{"relative working_dir", "[service.a]\ncommand = \"x\"\nworking_dir = \"src/app\"\n",
			[]string{`service.a.working_dir: "src/app" is not an absolute path`}},
		{"other user's home", "[service.a]\ncommand = \"x\"\nworking_dir = \"~other/src\"\n",
			[]string{"service.a.working_dir: paths: ~user expansion is not supported: ~other/src"}},
		{"relative shell", "[daemon]\nshell = \"zsh\"\n",
			[]string{`daemon.shell: "zsh" is not an absolute path`}},

		// Daemon numbers and other types.
		{"log_max_mb zero", "[daemon]\nlog_max_mb = 0\n",
			[]string{"daemon.log_max_mb: must be at least 1, got 0"}},
		{"log_max_mb too large", "[daemon]\nlog_max_mb = 9223372036854775807\n",
			[]string{"daemon.log_max_mb: 9223372036854775807 is too large"}},
		{"log_max_mb float", "[daemon]\nlog_max_mb = 1.5\n",
			[]string{"daemon.log_max_mb: must be an integer, not a float"}},
		{"log_keep negative", "[daemon]\nlog_keep = -1\n",
			[]string{"daemon.log_keep: must be at least 0, got -1"}},
		{"boolean as string", "[daemon]\ninteractive = \"yes\"\n[timer.a]\ncommand = \"x\"\nevery = \"1h\"\npersistent = 1\nenabled = 2024-01-01\n",
			[]string{
				"daemon.interactive: must be true or false, not a string",
				"timer.a.enabled: must be true or false, not a date or time",
				"timer.a.persistent: must be true or false, not an integer",
			}},
		{"description not a string", "[service.a]\ncommand = \"x\"\ndescription = { a = 1 }\n",
			[]string{"service.a.description: must be a string, not a table"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte(tc.src), "config.toml")
			if err == nil {
				t.Fatalf("Parse succeeded: %+v", cfg)
			}
			if cfg != nil {
				t.Errorf("Parse returned a config alongside an error")
			}
			if got := problemStrings(t, err); !slices.Equal(got, tc.want) {
				t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestProblemsReportedTogether(t *testing.T) {
	t.Setenv("HOME", home)
	src := `[daemon]
log_keep = -1
shel = "/bin/zsh"

[timer.backup]
command = "restic backup"
cron = "0 3 * * *"
every = "1h"
timezone = "Nowhere/City"
stop_timeout = "1m"

[timer.Bad]
cron = "* * *"

[service.backup]
command = "  "
restart = "never"
restat = "always"
env = { "BAD-NAME" = "1" }
working_dir = "relative"
`
	_, err := Parse([]byte(src), "/Users/example/.config/mac-scheduler/config.toml")
	want := []string{
		`/Users/example/.config/mac-scheduler/config.toml:3:1: unknown key "shel" in [daemon] (did you mean "shell"?)`,
		`/Users/example/.config/mac-scheduler/config.toml:18:1: unknown key "restat" in [service.backup] (did you mean "restart"?)`,
		"daemon.log_keep: must be at least 0, got -1",
		`timer.Bad: invalid name "Bad": use 1 to 64 characters from a-z, 0-9, "-" and "_", starting with a letter or digit`,
		"timer.Bad.command: is required",
		`timer.Bad.cron: cron "* * *": got 3 fields, want 5 (minute hour day-of-month month day-of-week)`,
		"timer.backup.stop_timeout: 1m0s is more than the maximum of 20s, which keeps shutdown within launchd's 30s exit timeout",
		"timer.backup: cron and every are mutually exclusive; set only one",
		`timer.backup.timezone: unknown time zone "Nowhere/City"`,
		"service.backup.command: must not be empty",
		`service.backup.env: invalid variable name "BAD-NAME"`,
		`service.backup.working_dir: "relative" is not an absolute path`,
		`service.backup.restart: "never" is not one of "always", "on-failure"`,
		`service.backup: name "backup" is also used by timer.backup; timers and services share one namespace`,
	}
	got := problemStrings(t, err)
	if !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if err.Error() != strings.Join(want, "\n") {
		t.Errorf("Error() =\n%s", err.Error())
	}
}

func TestProblemString(t *testing.T) {
	cases := []struct {
		p    Problem
		want string
	}{
		{Problem{File: "c.toml", Line: 2, Column: 3, Message: "m"}, "c.toml:2:3: m"},
		{Problem{Line: 2, Column: 3, Message: "m"}, "2:3: m"},
		{Problem{Field: "timer.a", Message: "m"}, "timer.a: m"},
		{Problem{Message: "m"}, "m"},
	}
	for _, tc := range cases {
		if got := tc.p.String(); got != tc.want {
			t.Errorf("%+v.String() = %q, want %q", tc.p, got, tc.want)
		}
	}
}

func TestSuggest(t *testing.T) {
	cases := []struct{ key, want string }{
		{"restat", "restart"},
		{"comand", "command"},
		{"evry", "every"},
		{"enabeld", "enabled"},
		{"cmd", ""},
		{"xyz", ""},
		{"workdir", ""},
		{"stop_timout", "stop_timeout"},
	}
	valid := append(slices.Clone(timerKeys), serviceKeys...)
	for _, tc := range cases {
		if got := suggest(tc.key, valid); got != tc.want {
			t.Errorf("suggest(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
}

func TestTimerSchedule(t *testing.T) {
	vilnius, err := time.LoadLocation("Europe/Vilnius")
	if err != nil {
		t.Fatal(err)
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	tokyoZone := func() *time.Location { return tokyo }
	after := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name  string
		timer Timer
		zone  func() *time.Location
		want  time.Time
	}{
		{"cron in its own timezone", Timer{Cron: "0 3 * * *", Timezone: "Europe/Vilnius"}, nil,
			time.Date(2026, 6, 2, 3, 0, 0, 0, vilnius)},
		{"timezone overrides zone argument", Timer{Cron: "0 3 * * *", Timezone: "Europe/Vilnius"}, tokyoZone,
			time.Date(2026, 6, 2, 3, 0, 0, 0, vilnius)},
		{"cron follows zone argument", Timer{Cron: "0 3 * * *"}, tokyoZone,
			time.Date(2026, 6, 2, 3, 0, 0, 0, tokyo)},
		{"every", Timer{Every: 15 * time.Minute}, tokyoZone,
			after.Add(15 * time.Minute)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := tc.timer.Schedule(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Next(after); !got.Equal(tc.want) {
				t.Errorf("Next(%v) = %v, want %v", after, got, tc.want)
			}
		})
	}

	t.Run("cron with nil zone uses time.Local", func(t *testing.T) {
		s, err := Timer{Cron: "0 3 * * *"}.Schedule(nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Next(after).In(time.Local); got.Hour() != 3 || got.Minute() != 0 {
			t.Errorf("Next = %v, want 03:00 local", got)
		}
	})

	for _, bad := range []Timer{{}, {Cron: "0 3 * * *", Timezone: "Nowhere/City"}, {Cron: "bad"}, {Every: time.Second}} {
		if _, err := bad.Schedule(nil); err == nil {
			t.Errorf("%+v.Schedule: want error", bad)
		}
	}
}

func TestScheduleOfParsedTimer(t *testing.T) {
	t.Setenv("HOME", home)
	cfg := mustParse(t, "[timer.a]\ncommand = \"x\"\ncron = \"30 4 * * *\"\ntimezone = \"UTC\"\n")
	s, err := cfg.Timers[0].Schedule(nil)
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got, want := s.Next(after), time.Date(2026, 1, 1, 4, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("Next = %v, want %v", got, want)
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Load error = %v, want fs.ErrNotExist", err)
	}
}

// exampleUnitLine matches the commented-out lines of the example units:
// "#key = value" with no space after the marker, unlike prose comments.
var exampleUnitLine = regexp.MustCompile(`(?m)^#([^\s#])`)

func TestExample(t *testing.T) {
	t.Setenv("HOME", home)

	cfg := mustParse(t, Example)
	if len(cfg.Timers) != 0 || len(cfg.Services) != 0 {
		t.Errorf("example must define no active units, got %d timers and %d services", len(cfg.Timers), len(cfg.Services))
	}
	if !strings.Contains(Example, "[daemon]") {
		t.Error("example lacks a [daemon] section")
	}

	enabled := exampleUnitLine.ReplaceAllString(Example, "$1")
	cfg = mustParse(t, enabled)
	if len(cfg.Timers) < 2 || len(cfg.Services) < 1 {
		t.Fatalf("uncommented example has %d timers and %d services, want a cron and an every timer and a service", len(cfg.Timers), len(cfg.Services))
	}
	var haveCron, haveEvery bool
	for _, tm := range cfg.Timers {
		haveCron = haveCron || tm.Cron != ""
		haveEvery = haveEvery || tm.Every != 0
	}
	if !haveCron || !haveEvery {
		t.Errorf("uncommented example needs both a cron and an every timer")
	}

	// Every option must appear in the example so that it documents them all.
	var doc map[string]map[string]any
	if err := toml.Unmarshal([]byte(enabled), &doc); err != nil {
		t.Fatal(err)
	}
	used := func(table string) map[string]bool {
		seen := map[string]bool{}
		for _, v := range doc[table] {
			for k := range v.(map[string]any) {
				seen[k] = true
			}
		}
		return seen
	}
	daemon := map[string]bool{}
	for k := range doc["daemon"] {
		daemon[k] = true
	}
	for _, check := range []struct {
		kind string
		seen map[string]bool
		keys []string
	}{
		{"daemon", daemon, daemonKeys},
		{"timer", used("timer"), timerKeys},
		{"service", used("service"), serviceKeys},
	} {
		for _, k := range check.keys {
			if !check.seen[k] {
				t.Errorf("example does not show %s key %q", check.kind, k)
			}
		}
	}

	// Each option line carries a comment, either trailing or on the line before.
	lines := strings.Split(enabled, "\n")
	for i, line := range lines {
		if !strings.Contains(line, " = ") || strings.HasPrefix(line, "#") {
			continue
		}
		prevIsComment := i > 0 && strings.HasPrefix(lines[i-1], "#")
		if !strings.Contains(line, " # ") && !prevIsComment {
			t.Errorf("example line %d has no comment: %q", i+1, line)
		}
	}
}

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mantas6/mac-scheduler/internal/config"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const validConfig = `
[timer.backup]
command = "restic backup ~/Documents"
cron = "0 3 * * *"
timezone = "Europe/Vilnius"

[timer.mail-sync]
command = "mbsync -a"
every = "15m"

[timer.old]
command = "true"
every = "1h"
enabled = false

[service.syncthing]
command = "syncthing serve --no-browser"
restart = "on-failure"
`

func TestValidateValid(t *testing.T) {
	t.Setenv("HOME", "/Users/example")
	path := writeConfig(t, validConfig)
	code, stdout, stderr := runCapture("validate", "--config", path)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if !strings.HasPrefix(stdout, path+": OK, 3 timers and 1 service\n") {
		t.Errorf("missing summary line:\n%s", stdout)
	}
	next := `\d{4}-\d\d-\d\d \d\d:\d\d \S+`
	for _, row := range []string{
		`NAME +KIND +STATE +SCHEDULE +NEXT RUN`,
		`backup +timer +enabled +cron 0 3 \* \* \* \(Europe/Vilnius\) +` + next,
		`mail-sync +timer +enabled +every 15m +` + next,
		`old +timer +disabled +every 1h +-`,
		`syncthing +service +enabled +restart on-failure +-`,
	} {
		if !regexp.MustCompile(`(?m)^` + row + `$`).MatchString(stdout) {
			t.Errorf("no row matching %q in:\n%s", row, stdout)
		}
	}
}

func TestValidateEmpty(t *testing.T) {
	path := writeConfig(t, config.Example)
	code, stdout, stderr := runCapture("validate", "-config", path)
	if code != 0 || stderr != "" || stdout != path+": OK, 0 timers and 0 services\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestValidateInvalid(t *testing.T) {
	t.Setenv("HOME", "/Users/example")
	path := writeConfig(t, "[service.web]\ncommand = \"x\"\nrestat = \"always\"\nrestart = \"sometimes\"\n")
	code, stdout, stderr := runCapture("validate", "--config", path)
	if code != 1 || stdout != "" {
		t.Errorf("exit %d, stdout %q", code, stdout)
	}
	want := path + `:3:1: unknown key "restat" in [service.web] (did you mean "restart"?)` + "\n" +
		`service.web.restart: "sometimes" is not one of "always", "on-failure"` + "\n" +
		"mac-scheduler validate: " + path + " has 2 problems\n"
	if stderr != want {
		t.Errorf("stderr:\n%s\nwant:\n%s", stderr, want)
	}
}

func TestValidateMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nope.toml")
	code, stdout, stderr := runCapture("validate", "--config", path)
	if code != 1 || stdout != "" {
		t.Errorf("exit %d, stdout %q", code, stdout)
	}
	if want := "mac-scheduler validate: config file " + path + " does not exist\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestValidateDefaultPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	code, _, stderr := runCapture("validate")
	want := filepath.Join(dir, "mac-scheduler", "config.toml")
	if code != 1 || !strings.Contains(stderr, "config file "+want+" does not exist") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}

	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte(config.Example), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCapture("validate")
	if code != 0 || !strings.HasPrefix(stdout, want+": OK") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestValidateUsage(t *testing.T) {
	if code, _, _ := runCapture("validate", "extra"); code != 2 {
		t.Errorf("extra argument: exit %d, want 2", code)
	}
	if code, _, _ := runCapture("validate", "--bogus"); code != 2 {
		t.Errorf("unknown flag: exit %d, want 2", code)
	}
	code, stdout, _ := runCapture("help", "validate")
	if code != 0 || !strings.Contains(stdout, "Usage: mac-scheduler validate [--config PATH]") || !strings.Contains(stdout, "-config PATH") {
		t.Errorf("help validate = (%d, %q)", code, stdout)
	}
}

func TestPrintUnitsNextRunIsLocal(t *testing.T) {
	cfg := &config.Config{
		Path: "config.toml",
		Timers: []config.Timer{{
			Unit: config.Unit{Name: "a", Enabled: true},
			Cron: "30 4 * * *", Timezone: "UTC",
		}},
	}
	var out strings.Builder
	printUnits(&out, cfg, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	want := time.Date(2026, 1, 1, 4, 30, 0, 0, time.UTC).Local().Format("2006-01-02 15:04 MST")
	if !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
}

func TestShortDuration(t *testing.T) {
	cases := map[time.Duration]string{
		10 * time.Second:              "10s",
		15 * time.Minute:              "15m",
		90 * time.Second:              "1m30s",
		time.Hour:                     "1h",
		90 * time.Minute:              "1h30m",
		24*time.Hour + 30*time.Second: "24h0m30s",
		1500 * time.Millisecond:       "1.5s",
	}
	for d, want := range cases {
		if got := shortDuration(d); got != want {
			t.Errorf("shortDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

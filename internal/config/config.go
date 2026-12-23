// Package config loads and validates the mac-scheduler TOML file.
package config

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/mantas6/mac-scheduler/internal/schedule"
)

// RestartPolicy says when a service is restarted after it exits.
type RestartPolicy string

// Restart policies accepted in the restart key of a service.
const (
	RestartAlways    RestartPolicy = "always"
	RestartOnFailure RestartPolicy = "on-failure"
)

const (
	defaultLogMaxMB        = 10
	defaultLogKeep         = 3
	defaultCatchupDelay    = time.Minute
	defaultCatchupStagger  = 10 * time.Second
	defaultWorkingDir      = "~"
	defaultStopTimeout     = 10 * time.Second
	defaultRestartDelay    = time.Second
	defaultRestartMaxDelay = time.Minute
)

// maxStopTimeout keeps the whole daemon within launchd's 30s exit timeout.
const maxStopTimeout = 20 * time.Second

// Example is a commented starter config that runs nothing until edited.
//
//go:embed example.toml
var Example string

// Config is a parsed and validated config file.
type Config struct {
	Path     string
	Daemon   Daemon
	Timers   []Timer   // sorted by name; disabled units are included, with Enabled false
	Services []Service // sorted by name
}

// Daemon holds the settings of the [daemon] table.
type Daemon struct {
	Shell          string // "" or an absolute path
	Interactive    bool
	LogMaxBytes    int64
	LogKeep        int
	CatchupDelay   time.Duration
	CatchupStagger time.Duration
}

// Unit holds the settings shared by timers and services.
type Unit struct {
	Name, Description, Command string
	WorkingDir                 string // absolute, ~ expanded
	Env                        map[string]string
	Enabled                    bool
	Interactive                bool // already resolved against the daemon default
	StopTimeout                time.Duration
}

// Timer is a [timer.NAME] table.
type Timer struct {
	Unit
	Cron        string // "" for interval timers
	Timezone    string
	Every       time.Duration // 0 for cron timers
	Persistent  bool
	RandomDelay time.Duration
	Timeout     time.Duration
}

// Service is a [service.NAME] table.
type Service struct {
	Unit
	Restart         RestartPolicy
	RestartDelay    time.Duration
	RestartMaxDelay time.Duration
}

// Load reads the file at path and parses it with Parse. A missing file gives
// an error matching fs.ErrNotExist.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data, path)
}

// Parse decodes and validates a config file. path is only used in messages
// and stored in Config.Path. Any problems are returned together as *Error.
func Parse(data []byte, path string) (*Config, error) {
	raw, problems, err := decode(data, path)
	if err != nil {
		return nil, err
	}
	v := &validator{}
	cfg := v.build(raw)
	problems = append(problems, v.problems...)
	if len(problems) > 0 {
		return nil, &Error{Problems: problems}
	}
	cfg.Path = path
	return cfg, nil
}

// Schedule builds the timer's schedule. For a cron timer a non-empty Timezone
// gives a fixed zone and takes precedence over zone; a nil zone means
// time.Local.
func (t Timer) Schedule(zone schedule.ZoneFunc) (schedule.Schedule, error) {
	switch {
	case t.Cron != "":
		if t.Timezone != "" {
			loc, err := time.LoadLocation(t.Timezone)
			if err != nil {
				return nil, fmt.Errorf("timezone %q: %w", t.Timezone, err)
			}
			zone = func() *time.Location { return loc }
		}
		return schedule.ParseCron(t.Cron, zone)
	case t.Every != 0:
		return schedule.Every(t.Every)
	default:
		return nil, errors.New("timer " + t.Name + " has neither cron nor every")
	}
}

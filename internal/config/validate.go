package config

import (
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mantas6/mac-scheduler/internal/paths"
	"github.com/mantas6/mac-scheduler/internal/schedule"
)

var (
	// Names become log file names and CLI arguments.
	unitNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	envKeyRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// reservedNames are log files the daemon and launchd already write next to
// the unit logs, which are named <unit>.log.
var reservedNames = map[string]string{
	"daemon":  "the daemon's own log",
	"launchd": "the log launchd writes for the daemon",
}

// validator turns a rawFile into a Config, collecting problems instead of
// stopping at the first.
type validator struct {
	problems []Problem
}

func (v *validator) addf(field, format string, args ...any) {
	v.problems = append(v.problems, Problem{Field: field, Message: fmt.Sprintf(format, args...)})
}

func (v *validator) build(raw *rawFile) *Config {
	cfg := &Config{Daemon: v.daemon(raw.Daemon)}

	for _, name := range slices.Sorted(maps.Keys(raw.Timer)) {
		cfg.Timers = append(cfg.Timers, v.timer(name, raw.Timer[name], cfg.Daemon))
	}
	for _, name := range slices.Sorted(maps.Keys(raw.Service)) {
		cfg.Services = append(cfg.Services, v.service(name, raw.Service[name], cfg.Daemon))
		if _, ok := raw.Timer[name]; ok {
			v.addf("service."+name, "name %q is also used by timer.%s; timers and services share one namespace", name, name)
		}
	}
	return cfg
}

func (v *validator) daemon(r *rawDaemon) Daemon {
	if r == nil {
		r = &rawDaemon{}
	}
	d := Daemon{
		Shell:          v.str("daemon.shell", r.Shell, ""),
		Interactive:    v.boolean("daemon.interactive", r.Interactive, false),
		LogKeep:        defaultLogKeep,
		CatchupDelay:   v.duration("daemon.catchup_delay", r.CatchupDelay, defaultCatchupDelay),
		CatchupStagger: v.duration("daemon.catchup_stagger", r.CatchupStagger, defaultCatchupStagger),
	}
	if d.Shell != "" && !filepath.IsAbs(d.Shell) {
		v.addf("daemon.shell", "%q is not an absolute path", d.Shell)
	}

	mb := v.integer("daemon.log_max_mb", r.LogMaxMB, defaultLogMaxMB)
	switch {
	case mb < 1:
		v.addf("daemon.log_max_mb", "must be at least 1, got %d", mb)
	case mb > math.MaxInt64>>20:
		v.addf("daemon.log_max_mb", "%d is too large", mb)
	default:
		d.LogMaxBytes = mb << 20
	}

	keep := v.integer("daemon.log_keep", r.LogKeep, defaultLogKeep)
	switch {
	case keep < 0:
		v.addf("daemon.log_keep", "must be at least 0, got %d", keep)
	case keep > math.MaxInt32:
		v.addf("daemon.log_keep", "%d is too large", keep)
	default:
		d.LogKeep = int(keep)
	}
	return d
}

func (v *validator) unit(prefix, name string, r *rawUnit, d Daemon) Unit {
	if !unitNameRE.MatchString(name) {
		v.addf(prefix, "invalid name %q: use 1 to 64 characters from a-z, 0-9, \"-\" and \"_\", starting with a letter or digit", name)
	}
	if what, ok := reservedNames[name]; ok {
		v.addf(prefix, "name %q is reserved: its log file would be %s", name, what)
	}
	u := Unit{Name: name}
	if r.Command == nil {
		v.addf(prefix+".command", "is required")
	} else {
		u.Command = v.str(prefix+".command", r.Command, "")
		if _, isString := r.Command.(string); isString && strings.TrimSpace(u.Command) == "" {
			v.addf(prefix+".command", "must not be empty")
		}
	}
	u.Description = v.str(prefix+".description", r.Description, "")
	u.Enabled = v.boolean(prefix+".enabled", r.Enabled, true)
	u.Interactive = v.boolean(prefix+".interactive", r.Interactive, d.Interactive)
	u.StopTimeout = v.duration(prefix+".stop_timeout", r.StopTimeout, defaultStopTimeout)
	u.Env = v.env(prefix+".env", r.Env)

	dir := v.str(prefix+".working_dir", r.WorkingDir, defaultWorkingDir)
	if expanded, err := paths.ExpandHome(dir); err != nil {
		v.addf(prefix+".working_dir", "%v", err)
	} else if !filepath.IsAbs(expanded) {
		v.addf(prefix+".working_dir", "%q is not an absolute path", dir)
	} else {
		u.WorkingDir = filepath.Clean(expanded)
	}

	if r.StopTimeout != nil {
		switch {
		case u.StopTimeout <= 0:
			v.addf(prefix+".stop_timeout", "must be more than 0")
		case u.StopTimeout > maxStopTimeout:
			v.addf(prefix+".stop_timeout", "%s is more than the maximum of %s, which keeps shutdown within launchd's 30s exit timeout", u.StopTimeout, maxStopTimeout)
		}
	}
	return u
}

func (v *validator) env(field string, raw any) map[string]string {
	env := map[string]string{}
	if raw == nil {
		return env
	}
	table, ok := raw.(map[string]any)
	if !ok {
		v.addf(field, "must be a table, not %s", typeName(raw))
		return env
	}
	for _, k := range slices.Sorted(maps.Keys(table)) {
		if !envKeyRE.MatchString(k) {
			v.addf(field, "invalid variable name %q", k)
		}
		s, ok := table[k].(string)
		if !ok {
			v.addf(field+"."+k, "must be a string, not %s", typeName(table[k]))
			continue
		}
		env[k] = s
	}
	return env
}

func (v *validator) timer(name string, r *rawTimer, d Daemon) Timer {
	prefix := "timer." + name
	if r == nil {
		r = &rawTimer{}
	}
	t := Timer{
		Unit:        v.unit(prefix, name, &r.rawUnit, d),
		Persistent:  v.boolean(prefix+".persistent", r.Persistent, false),
		RandomDelay: v.duration(prefix+".random_delay", r.RandomDelay, 0),
		Timeout:     v.duration(prefix+".timeout", r.Timeout, 0),
	}

	switch {
	case r.Cron == nil && r.Every == nil:
		v.addf(prefix, "one of cron and every is required")
	case r.Cron != nil && r.Every != nil:
		v.addf(prefix, "cron and every are mutually exclusive; set only one")
	}
	if r.Cron != nil {
		t.Cron = v.str(prefix+".cron", r.Cron, "")
		if _, isString := r.Cron.(string); isString {
			if _, err := schedule.ParseCron(t.Cron, nil); err != nil {
				v.addf(prefix+".cron", "%v", err)
			}
		}
	}
	if r.Every != nil {
		t.Every = v.every(prefix+".every", r.Every)
	}

	if r.Timezone != nil {
		t.Timezone = v.str(prefix+".timezone", r.Timezone, "")
		switch {
		case r.Cron == nil:
			v.addf(prefix+".timezone", "is only valid together with cron")
		case t.Timezone == "":
			// An empty zone means the system zone, as when the key is absent;
			// time.LoadLocation would turn it into UTC instead.
		default:
			if _, err := time.LoadLocation(t.Timezone); err != nil {
				v.addf(prefix+".timezone", "unknown time zone %q", t.Timezone)
			}
		}
	}
	return t
}

func (v *validator) every(field string, raw any) time.Duration {
	s, ok := raw.(string)
	if !ok {
		v.addf(field, "must be a duration string such as \"15m\", not %s", typeName(raw))
		return 0
	}
	d, err := schedule.ParseDuration(s)
	if err != nil {
		v.addf(field, "%v", err)
		return 0
	}
	if _, err := schedule.Every(d); err != nil {
		v.addf(field, "%v", err)
		return 0
	}
	return d
}

func (v *validator) service(name string, r *rawService, d Daemon) Service {
	prefix := "service." + name
	if r == nil {
		r = &rawService{}
	}
	s := Service{
		Unit:         v.unit(prefix, name, &r.rawUnit, d),
		Restart:      RestartAlways,
		RestartDelay: v.duration(prefix+".restart_delay", r.RestartDelay, defaultRestartDelay),
	}

	if r.Restart != nil {
		policy := RestartPolicy(v.str(prefix+".restart", r.Restart, string(RestartAlways)))
		switch policy {
		case RestartAlways, RestartOnFailure:
			s.Restart = policy
		default:
			if _, isString := r.Restart.(string); isString {
				v.addf(prefix+".restart", "%q is not one of %q, %q", policy, RestartAlways, RestartOnFailure)
			}
		}
	}

	if r.RestartDelay != nil && s.RestartDelay <= 0 {
		v.addf(prefix+".restart_delay", "must be more than 0")
	}
	// Raising only the first step should not trip over the default cap.
	s.RestartMaxDelay = v.duration(prefix+".restart_max_delay", r.RestartMaxDelay, max(defaultRestartMaxDelay, s.RestartDelay))
	if r.RestartMaxDelay != nil && s.RestartMaxDelay < s.RestartDelay {
		v.addf(prefix+".restart_max_delay", "%s is below restart_delay %s", s.RestartMaxDelay, s.RestartDelay)
	}
	return s
}

// The typed getters return def when the key is absent, and also after
// reporting a value of the wrong type, so that validation can carry on.

func (v *validator) str(field string, raw any, def string) string {
	if raw == nil {
		return def
	}
	s, ok := raw.(string)
	if !ok {
		v.addf(field, "must be a string, not %s", typeName(raw))
		return def
	}
	return s
}

func (v *validator) boolean(field string, raw any, def bool) bool {
	if raw == nil {
		return def
	}
	b, ok := raw.(bool)
	if !ok {
		v.addf(field, "must be true or false, not %s", typeName(raw))
		return def
	}
	return b
}

func (v *validator) integer(field string, raw any, def int64) int64 {
	if raw == nil {
		return def
	}
	n, ok := raw.(int64)
	if !ok {
		v.addf(field, "must be an integer, not %s", typeName(raw))
		return def
	}
	return n
}

func (v *validator) duration(field string, raw any, def time.Duration) time.Duration {
	if raw == nil {
		return def
	}
	s, ok := raw.(string)
	if !ok {
		v.addf(field, "must be a duration string such as \"10s\", not %s", typeName(raw))
		return def
	}
	d, err := schedule.ParseDuration(s)
	if err != nil {
		v.addf(field, "%v", err)
		return def
	}
	return d
}

func typeName(v any) string {
	switch v.(type) {
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case int64:
		return "an integer"
	case float64:
		return "a float"
	case []any:
		return "an array"
	case map[string]any:
		return "a table"
	default:
		return "a date or time"
	}
}

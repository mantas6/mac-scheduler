package daemon

import (
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mantas6/mac-scheduler/internal/config"
	"github.com/mantas6/mac-scheduler/internal/status"
)

func (d *daemon) snapshot(now time.Time) status.Snapshot {
	snap := status.Snapshot{
		Updated: now.Round(0),
		Daemon: status.Daemon{
			Pid:          os.Getpid(),
			Version:      d.opts.Version,
			Started:      d.started.Round(0),
			ConfigPath:   d.opts.ConfigPath,
			ConfigLoaded: d.configLoad.Round(0),
			ConfigError:  d.configError,
			Shell:        d.shell.Path,
			ShellSource:  d.shell.Source,
			Stopping:     d.stopping,
		},
		Services: []status.Service{},
		Timers:   []status.Timer{},
	}

	services := map[string]config.Service{}
	timers := map[string]config.Timer{}
	if d.cfg != nil {
		for _, s := range d.cfg.Services {
			services[s.Name] = s
			if !s.Enabled {
				snap.Disabled = append(snap.Disabled, s.Name)
			}
		}
		for _, t := range d.cfg.Timers {
			timers[t.Name] = t
			if !t.Enabled {
				snap.Disabled = append(snap.Disabled, t.Name)
			}
		}
		slices.Sort(snap.Disabled)
	}

	if d.sup != nil {
		for _, st := range d.sup.Status() {
			// A service removed by a reload is listed until it has stopped,
			// with no config entry left to describe it.
			cfg := services[st.Unit]
			s := status.Service{
				Name:        st.Unit,
				Description: cfg.Description,
				Command:     cfg.Command,
				State:       st.State.String(),
				Pid:         st.Pid,
				Since:       st.Since.Round(0),
				Restarts:    st.Restarts,
				NextAttempt: st.NextAttempt.Round(0),
				LastError:   st.LastError,
			}
			if st.Last != nil {
				s.LastResult = st.Last.String()
				code := st.Last.ExitCode
				s.LastExit = &code
			}
			snap.Services = append(snap.Services, s)
		}
	}

	if d.timers != nil {
		for _, st := range d.timers.Status() {
			cfg := timers[st.Name]
			t := status.Timer{
				Name:           st.Name,
				Description:    cfg.Description,
				Command:        cfg.Command,
				Schedule:       scheduleText(cfg),
				Persistent:     cfg.Persistent,
				Running:        st.Running,
				Pid:            st.Pid,
				NextRun:        st.NextRun,
				PendingCatchup: st.PendingCatchup,
				LastStart:      st.State.LastStart,
				LastFinish:     st.State.LastFinish,
				LastResult:     st.State.LastResult,
				LastMissed:     st.State.LastMissed,
			}
			if !st.State.LastFinish.IsZero() {
				code := st.State.LastExit
				t.LastExit = &code
			}
			snap.Timers = append(snap.Timers, t)
		}
	}
	return snap
}

// scheduleText is the cron expression, with its zone if one is fixed, or
// "every <interval>".
func scheduleText(t config.Timer) string {
	switch {
	case t.Cron != "":
		if t.Timezone != "" {
			return t.Cron + " (" + t.Timezone + ")"
		}
		return t.Cron
	case t.Every != 0:
		return "every " + shortDuration(t.Every)
	default:
		return ""
	}
}

// shortDuration drops the zero units time.Duration.String keeps, so 15m0s
// prints as 15m.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

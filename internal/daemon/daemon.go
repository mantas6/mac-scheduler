// Package daemon wires configuration, shell discovery, the runner, the
// service supervisor and the timers into the long-running daemon process.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mantas6/mac-scheduler/internal/clock"
	"github.com/mantas6/mac-scheduler/internal/config"
	"github.com/mantas6/mac-scheduler/internal/lock"
	"github.com/mantas6/mac-scheduler/internal/logfile"
	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/shell"
	"github.com/mantas6/mac-scheduler/internal/state"
	"github.com/mantas6/mac-scheduler/internal/status"
	"github.com/mantas6/mac-scheduler/internal/supervisor"
	"github.com/mantas6/mac-scheduler/internal/timer"
)

const (
	// shutdownTimeout leaves a margin below launchd's 30s exit timeout.
	shutdownTimeout = 25 * time.Second
	snapshotDelay   = 200 * time.Millisecond
	rotateInterval  = 5 * time.Minute
)

// LockPath returns the instance lock file inside stateDir.
func LockPath(stateDir string) string { return filepath.Join(stateDir, "daemon.lock") }

// StatusPath returns the status snapshot file inside stateDir.
func StatusPath(stateDir string) string { return filepath.Join(stateDir, "status.json") }

// LogDir returns the directory holding daemon.log and the unit logs.
func LogDir(stateDir string) string { return filepath.Join(stateDir, "logs") }

// DaemonLog is the name under LogDir of the daemon's own log, without ".log".
const DaemonLog = "daemon"

// Options configures Run.
type Options struct {
	ConfigPath string
	StateDir   string
	Version    string
	Stderr     io.Writer // daemon log is mirrored here when non-nil
}

// Run runs the daemon until ctx is cancelled or SIGTERM or SIGINT arrives,
// then stops every unit and returns nil. SIGHUP reloads the config. It
// returns an error only when startup fails, for example because another
// daemon holds the lock, or when a second stop signal cuts shutdown short.
func Run(ctx context.Context, opts Options) error {
	// Notify rather than Ignore: an ignored signal stays ignored in every
	// child the daemon starts.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	return run(ctx, opts, sigs)
}

// run is Run with the signal source injected, so tests can reload and stop
// the daemon without signalling the test process.
func run(ctx context.Context, opts Options, sigs <-chan os.Signal) error {
	if opts.ConfigPath == "" || opts.StateDir == "" {
		return errors.New("daemon: ConfigPath and StateDir are required")
	}
	logDir := LogDir(opts.StateDir)
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return err
	}
	lk, err := lock.Acquire(LockPath(opts.StateDir))
	if err != nil {
		if errors.Is(err, lock.ErrLocked) {
			if pid, held, _ := lock.Holder(LockPath(opts.StateDir)); held && pid > 0 {
				return fmt.Errorf("already running (pid %d)", pid)
			}
			return errors.New("already running")
		}
		return err
	}
	defer lk.Release()

	logFile, err := logfile.Open(logDir, DaemonLog)
	if err != nil {
		return fmt.Errorf("opening daemon log: %w", err)
	}
	defer logFile.Close()
	var w io.Writer = logFile
	if opts.Stderr != nil {
		w = io.MultiWriter(logFile, opts.Stderr)
	}

	d := &daemon{
		opts:     opts,
		log:      slog.New(slog.NewTextHandler(w, nil)),
		logDir:   logDir,
		zone:     timer.SystemZone(),
		changed:  make(chan struct{}, 1),
		started:  time.Now(),
		settings: defaultSettings(),
	}
	return d.serve(ctx, sigs)
}

// defaultSettings is the [daemon] table of an empty config, which governs
// daemon.log rotation until a config has loaded.
func defaultSettings() config.Daemon {
	cfg, err := config.Parse(nil, "")
	if err != nil {
		panic("empty config is invalid: " + err.Error())
	}
	return cfg.Daemon
}

// daemon is owned by the serve goroutine. Supervisor and timer callbacks
// only signal changed.
type daemon struct {
	opts     Options
	log      *slog.Logger
	logDir   string
	zone     func() *time.Location
	changed  chan struct{}
	started  time.Time
	tracker  *runner.Tracker
	rotateMu sync.Mutex

	// Set once the first valid config has been put into effect; until then
	// the daemon runs no units.
	active      bool
	settings    config.Daemon // the [daemon] table in effect
	shell       shell.Shell
	sup         *supervisor.Supervisor
	timers      *timer.Timers
	stopTimers  context.CancelFunc
	timersDone  chan struct{}
	cfg         *config.Config // last config applied
	configLoad  time.Time
	configError string
	stopping    bool
}

func (d *daemon) serve(ctx context.Context, sigs <-chan os.Signal) error {
	d.log.Info("daemon starting", "version", d.opts.Version, "pid", os.Getpid(), "config", d.opts.ConfigPath)

	// Units run in their own sessions, so those of a daemon that was killed
	// are still alive and may hold ports the new ones need.
	d.tracker = runner.NewTracker(filepath.Join(d.opts.StateDir, "procs.json"))
	d.tracker.Log = d.log
	if err := d.tracker.ReapOrphans(ctx); err != nil {
		d.log.Warn("orphan cleanup incomplete", "err", err)
	}

	d.load(ctx)
	d.writeSnapshot()

	rotate := time.NewTicker(rotateInterval)
	defer rotate.Stop()
	var flush <-chan time.Time
	ctxDone := ctx.Done()
	var shutdownDone <-chan error
	for {
		select {
		case sig := <-sigs:
			if sig == syscall.SIGHUP {
				if d.stopping {
					d.log.Info("ignoring reload during shutdown")
					continue
				}
				d.log.Info("reloading config")
				d.load(ctx)
				d.writeSnapshot()
				continue
			}
			if d.stopping {
				d.log.Warn("second stop signal; exiting without waiting for units", "signal", sig.String())
				return fmt.Errorf("shutdown interrupted by a second %s", sig)
			}
			d.log.Info("stopping", "signal", sig.String())
			shutdownDone = d.beginShutdown()
		case <-ctxDone:
			ctxDone = nil
			if !d.stopping {
				d.log.Info("stopping", "reason", context.Cause(ctx).Error())
				shutdownDone = d.beginShutdown()
			}
		case <-d.changed:
			if flush == nil {
				flush = time.After(snapshotDelay)
			}
		case <-flush:
			flush = nil
			d.writeSnapshot()
		case <-rotate.C:
			rotateAll(&d.rotateMu, d.logDir, d.settings.LogMaxBytes, d.settings.LogKeep, d.log)
		case err := <-shutdownDone:
			if err != nil {
				d.log.Warn("units did not stop in time; the next start reaps them", "err", err)
			}
			d.writeSnapshot()
			d.log.Info("daemon stopped")
			return nil
		}
	}
}

// notify may be called from any goroutine and never blocks.
func (d *daemon) notify() {
	select {
	case d.changed <- struct{}{}:
	default:
	}
}

// load reads the config and puts it into effect. A config that cannot be
// used leaves the running units alone and is reported in the snapshot.
func (d *daemon) load(ctx context.Context) {
	cfg, err := config.Load(d.opts.ConfigPath)
	if err != nil {
		d.configFailed(err)
		return
	}
	if !d.active {
		if err := d.activate(ctx, cfg); err != nil {
			d.configError = err.Error()
			d.log.Error("cannot start units", "err", err)
			return
		}
	} else if keys := restartOnlyChanges(d.settings, cfg.Daemon); len(keys) > 0 {
		d.log.Warn("changes in [daemon] need a daemon restart to take effect", "keys", strings.Join(keys, ","))
	}
	d.apply(cfg)
	d.configError = ""
	d.configLoad = time.Now()
}

func (d *daemon) configFailed(err error) {
	var cerr *config.Error
	switch {
	case errors.Is(err, fs.ErrNotExist):
		d.configError = "config file " + d.opts.ConfigPath + " does not exist"
		d.log.Error(d.configError)
	case errors.As(err, &cerr):
		for _, p := range cerr.Problems {
			d.log.Error("config problem", "problem", p.String())
		}
		d.configError = cerr.Error()
	default:
		d.configError = err.Error()
		d.log.Error("cannot load config", "err", err)
	}
	if d.active {
		d.log.Warn("config not reloaded; units keep running as before")
	} else {
		d.log.Warn("no units will run until the config is fixed and the daemon reloaded")
	}
}

// restartOnlyChanges names the [daemon] keys whose new values cannot be
// applied to a running daemon. interactive is not among them: the config
// resolves it into each unit, so it takes effect through the unit specs.
func restartOnlyChanges(old, cur config.Daemon) []string {
	var keys []string
	if old.Shell != cur.Shell {
		keys = append(keys, "shell")
	}
	if old.LogMaxBytes != cur.LogMaxBytes {
		keys = append(keys, "log_max_mb")
	}
	if old.LogKeep != cur.LogKeep {
		keys = append(keys, "log_keep")
	}
	if old.CatchupDelay != cur.CatchupDelay {
		keys = append(keys, "catchup_delay")
	}
	if old.CatchupStagger != cur.CatchupStagger {
		keys = append(keys, "catchup_stagger")
	}
	return keys
}

// activate builds everything that depends on the [daemon] table. It runs
// once, for the first valid config, so that a daemon started with a broken
// config picks up the whole fixed file on reload.
func (d *daemon) activate(ctx context.Context, cfg *config.Config) error {
	sh, err := shell.Discover(ctx, cfg.Daemon.Shell)
	if err != nil {
		return err
	}
	d.log.Info("using login shell", "shell", sh.Path, "source", sh.Source)

	lr := &logRunner{
		inner:    &runner.ShellRunner{Shell: sh, Tracker: d.tracker, Log: d.log},
		dir:      d.logDir,
		maxBytes: cfg.Daemon.LogMaxBytes,
		keep:     cfg.Daemon.LogKeep,
		log:      d.log,
		now:      time.Now,
		rotateMu: &d.rotateMu,
	}
	store := state.NewFileStore(filepath.Join(d.opts.StateDir, "state.json"))
	timers, err := timer.New(timer.Options{
		Clock:          clock.Real(),
		Store:          store,
		Runner:         lr,
		Log:            d.log,
		CatchupDelay:   cfg.Daemon.CatchupDelay,
		CatchupStagger: cfg.Daemon.CatchupStagger,
		Zone:           d.zone,
		OnChange:       func(timer.Status) { d.notify() },
	})
	if err != nil {
		return err
	}
	if p := store.LastCorrupt(); p != "" {
		d.log.Warn("timer state file was corrupt; moved aside and starting fresh", "moved_to", p)
	}

	d.sup = supervisor.New(lr, supervisor.Options{
		Log:      d.log,
		OnChange: func(supervisor.Status) { d.notify() },
	})
	d.timers = timers
	tctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	d.stopTimers, d.timersDone = cancel, done
	go func() {
		defer close(done)
		if err := timers.Run(tctx); err != nil {
			d.log.Error("timers stopped", "err", err)
		}
	}()
	d.shell, d.settings, d.active = sh, cfg.Daemon, true
	return nil
}

// apply hands the enabled units to the supervisor and the timers, which
// leave units whose spec is unchanged alone.
func (d *daemon) apply(cfg *config.Config) {
	services := make(map[string]supervisor.Spec)
	for _, s := range cfg.Services {
		if s.Enabled {
			services[s.Name] = serviceSpec(s)
		}
	}
	var timers []timer.Spec
	for _, t := range cfg.Timers {
		if !t.Enabled {
			continue
		}
		spec, err := timerSpec(t, d.zone)
		if err != nil {
			d.log.Error("cannot schedule timer", "timer", t.Name, "err", err)
			continue
		}
		timers = append(timers, spec)
	}
	d.sup.Apply(services)
	d.timers.Apply(timers)
	d.cfg = cfg
	d.log.Info("config applied", "path", cfg.Path, "services", len(services), "timers", len(timers))
}

// RunSpec returns the runner spec the daemon uses for the unit called name,
// disabled or not, and false if cfg has no such unit.
func RunSpec(cfg *config.Config, name string) (runner.Spec, bool) {
	for _, t := range cfg.Timers {
		if t.Name == name {
			spec := unitSpec(t.Unit)
			spec.Timeout = t.Timeout
			return spec, true
		}
	}
	for _, s := range cfg.Services {
		if s.Name == name {
			return unitSpec(s.Unit), true
		}
	}
	return runner.Spec{}, false
}

// unitSpec leaves the writers nil: the supervisor compares specs with
// reflect.DeepEqual to find changed units, and the log runner sets them on
// each start.
func unitSpec(u config.Unit) runner.Spec {
	return runner.Spec{
		Unit:        u.Name,
		Command:     u.Command,
		Dir:         u.WorkingDir,
		Env:         u.Env,
		Interactive: u.Interactive,
		StopTimeout: u.StopTimeout,
	}
}

func serviceSpec(s config.Service) supervisor.Spec {
	policy := supervisor.Always
	if s.Restart == config.RestartOnFailure {
		policy = supervisor.OnFailure
	}
	return supervisor.Spec{
		Run:      unitSpec(s.Unit),
		Restart:  policy,
		Delay:    s.RestartDelay,
		MaxDelay: s.RestartMaxDelay,
	}
}

func timerSpec(t config.Timer, zone func() *time.Location) (timer.Spec, error) {
	sched, err := t.Schedule(zone)
	if err != nil {
		return timer.Spec{}, err
	}
	run := unitSpec(t.Unit)
	run.Timeout = t.Timeout
	return timer.Spec{
		Name:        t.Name,
		Schedule:    sched,
		Persistent:  t.Persistent,
		RandomDelay: t.RandomDelay,
		Run:         run,
	}, nil
}

// beginShutdown stops the timers and the services at the same time and
// reports on the returned channel once both are done or the deadline passed.
func (d *daemon) beginShutdown() <-chan error {
	d.stopping = true
	d.writeSnapshot()
	done := make(chan error, 1)
	if !d.active {
		done <- nil
		return done
	}
	sup, stopTimers, timersDone := d.sup, d.stopTimers, d.timersDone
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		supErr := make(chan error, 1)
		go func() { supErr <- sup.Shutdown(ctx) }()
		stopTimers()
		var errs []error
		select {
		case <-timersDone:
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("timers: %w", ctx.Err()))
		}
		if err := <-supErr; err != nil {
			errs = append(errs, fmt.Errorf("services: %w", err))
		}
		done <- errors.Join(errs...)
	}()
	return done
}

func (d *daemon) writeSnapshot() {
	if err := status.Write(StatusPath(d.opts.StateDir), d.snapshot(time.Now())); err != nil {
		d.log.Warn("cannot write status snapshot", "err", err)
	}
}

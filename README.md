<img src="assets/icon.svg" width="64" height="64" alt="">

# mac-scheduler

mac-scheduler is a small per-user daemon for macOS that runs timers (commands
on a schedule) and services (commands kept running) defined in one TOML file.
Every command runs under your login shell, so it sees the same environment as
your terminal. It is set up as a login item without root.

## Install

```sh
go install github.com/mantas6/mac-scheduler/cmd/mac-scheduler@latest
mac-scheduler install
```

`go install` puts the binary in `$(go env GOPATH)/bin`, usually `~/go/bin`.
Add that directory to your `PATH`, or run the binary by its full path. To build
from a checkout instead:

```sh
go build -o ~/.local/bin/mac-scheduler ./cmd/mac-scheduler
```

`mac-scheduler install`:

- writes a LaunchAgent to `~/Library/LaunchAgents/local.mac-scheduler.plist`,
  pointing at the binary you ran it with;
- writes a starter config, with every example commented out, if you have no
  config yet;
- loads the agent, so the daemon starts now and at every login, and launchd
  restarts it if it crashes.

It needs no root and never asks for a password. Run it again after moving or
upgrading the binary; it updates the agent in place and leaves your config
alone. macOS shows a "Background Items Added" notification the first time, and
the agent is listed under System Settings, General, Login Items.

To remove the agent, run `mac-scheduler uninstall`. Your config, state and logs
are left in place.

## Configuration

The config file is `~/.config/mac-scheduler/config.toml`, or
`$XDG_CONFIG_HOME/mac-scheduler/config.toml` when `XDG_CONFIG_HOME` is set to
an absolute path. After editing it, run `mac-scheduler validate` to check it
and `mac-scheduler reload` to apply it.

```toml
[service.syncthing]
description = "File sync"
command = "syncthing serve --no-browser"
restart = "on-failure"

[timer.backup]
description = "Nightly backup"
command = "restic backup ~/Projects"
cron = "30 2 * * *"
persistent = true
timeout = "2h"
env = { RESTIC_REPOSITORY = "$HOME/backup" }

[timer.mail-sync]
command = "mbsync -a"
every = "15m"
random_delay = "1m"
```

Unit names use 1 to 64 characters from `a-z`, `0-9`, `-` and `_`, starting
with a letter or digit. Timers and services share one namespace. Durations are
written like `"90s"`, `"15m"`, `"2h30m"` or `"1d"` (24 hours). Keys are
case-sensitive and unknown keys are errors, so a typo is reported instead of
ignored.

### `[daemon]`

| Option | Default | Meaning |
| --- | --- | --- |
| `shell` | `""` | Shell to run commands with, as an absolute path. Empty: your login shell from the user database, then `$SHELL`, then `/bin/zsh`. |
| `interactive` | `false` | Default for every unit's `interactive`. |
| `log_max_mb` | `10` | A log is rotated when it grows past this many megabytes. At least 1. |
| `log_keep` | `3` | Rotated copies kept per log. `0` keeps none. |
| `catchup_delay` | `"1m"` | Wait after start or wake before running missed persistent timers. |
| `catchup_stagger` | `"10s"` | Gap between catch-up runs when several timers missed a run. |

### `[timer.NAME]`

| Option | Default | Meaning |
| --- | --- | --- |
| `command` | required | Command line, run by your shell. |
| `cron` | | Cron schedule. Set exactly one of `cron` and `every`. |
| `every` | | Fixed interval, at least `"10s"`. Set exactly one of `cron` and `every`. |
| `timezone` | system time zone | IANA zone such as `"Europe/Berlin"` to evaluate `cron` in. Only with `cron`. |
| `persistent` | `false` | Run once after start or wake if a run was missed while asleep or off. |
| `random_delay` | `"0s"` | Random extra delay, drawn anew for each run, up to this long. |
| `timeout` | `"0s"` | Stop the run after this long. `0` means no limit. |
| `description` | `""` | Free text. |
| `enabled` | `true` | `false` keeps the timer defined but never runs it. |
| `working_dir` | `"~"` | Directory the command runs in: an absolute path, `~`, or a path starting with `~/`. |
| `env` | `{}` | Environment variables, set after your profile has run. Values are expanded by the shell. |
| `interactive` | `[daemon] interactive` | Also start the shell with `-i`, so `~/.zshrc` is read. |
| `stop_timeout` | `"10s"` | Time between SIGTERM and SIGKILL when the run is stopped. At most `"20s"`. |

### `[service.NAME]`

| Option | Default | Meaning |
| --- | --- | --- |
| `command` | required | Command line, run by your shell. It should stay in the foreground. |
| `restart` | `"always"` | `"always"` restarts after every exit; `"on-failure"` only after a non-zero exit or a signal. |
| `restart_delay` | `"1s"` | First step of the restart backoff. |
| `restart_max_delay` | `"1m"` | Cap on the restart backoff. Must not be below `restart_delay`; when only `restart_delay` is raised above `"1m"`, the cap follows it. |
| `description` | `""` | Free text. |
| `enabled` | `true` | `false` keeps the service defined but never starts it. |
| `working_dir` | `"~"` | Directory the command runs in: an absolute path, `~`, or a path starting with `~/`. |
| `env` | `{}` | Environment variables, set after your profile has run. Values are expanded by the shell. |
| `interactive` | `[daemon] interactive` | Also start the shell with `-i`, so `~/.zshrc` is read. |
| `stop_timeout` | `"10s"` | Time between SIGTERM and SIGKILL when the service is stopped. At most `"20s"`. |

## Commands

| Command | What it does |
| --- | --- |
| `mac-scheduler daemon` | Run the scheduler in the foreground. launchd runs this for you after `install`. |
| `mac-scheduler validate` | Check the config file and list its units. |
| `mac-scheduler status [--json]` | Show the state of every unit; `--json` prints it as JSON. |
| `mac-scheduler logs [-f] [-n N] [UNIT]` | Show a unit's log, or the daemon's own log when no unit is given; `-n` sets how many lines, `-f` keeps following. |
| `mac-scheduler exec UNIT` | Run one unit in the foreground the way the daemon would, for debugging. |
| `mac-scheduler reload` | Apply config changes. Units whose definition did not change are left running untouched. |
| `mac-scheduler restart` | Restart the whole daemon. Needed after changing the `[daemon]` table. |
| `mac-scheduler install` | Install or update the LaunchAgent and start the daemon. |
| `mac-scheduler uninstall` | Stop the daemon and remove the LaunchAgent. |
| `mac-scheduler version` | Print the version. |

## How it behaves

### Login shell

Each command runs as `<your shell> -l -c '<command>'`, in a fresh shell for
every run, so changes to your profile apply from the next run on.

A non-interactive login zsh reads `~/.zshenv` and `~/.zprofile`, but not
`~/.zshrc`. If your `PATH` or other settings live in `~/.zshrc`, set
`interactive = true` on the unit, or in `[daemon]` for all units. This starts
the shell with `-i` as well; it makes each start slower, and prompt or plugin
output can end up in the logs.

`env` values are applied after the profile has run and are expanded by the
shell, so `PATH = "$HOME/bin:$PATH"` extends the `PATH` your profile set.

Exit code 127 means the shell could not find the command, which usually means
`PATH` is not what you expect. `mac-scheduler exec UNIT` shows what happens.

### Services

A service is started with the daemon. When it exits, it is restarted after
every exit (`restart = "always"`) or only when it failed
(`restart = "on-failure"`). The wait before a restart starts at
`restart_delay` and doubles after each quick exit, up to `restart_max_delay`,
with up to 20% random variation. A run that lasts at least 30 seconds resets
the wait to `restart_delay`. There is no limit on the number of restarts.

Each unit runs in its own process group. Stopping it sends SIGTERM to the whole
group, then SIGKILL to whatever is left after `stop_timeout`.

### Timers

`cron` takes five fields: minute, hour, day of month, month and day of week.
Each field accepts `*`, numbers, lists (`1,15`), ranges (`1-5`) and steps
(`*/10`, `0-30/5`). Months and days of the week can be written as names
(`jan`, `mon`), and both `0` and `7` mean Sunday. When both day fields are
restricted, a day matching either one counts. The macros `@hourly`, `@daily`,
`@midnight`, `@weekly`, `@monthly`, `@yearly` and `@annually` are accepted.
There is no seconds field, and `@reboot`, `?` and `#` are not supported.

`every` runs the command at a fixed interval. The first run comes one interval
after the timer is first seen.

If the previous run of a timer is still going when the next one is due, the new
run is skipped. `random_delay` adds a random wait, drawn anew for each run, so
that timers on the same schedule do not all start at once. `timeout` stops a
run that takes too long, in the same way as stopping a service.

### Persistent timers and sleep

A timer that was due while the Mac was asleep or off has missed its run. With
`persistent = true` it runs once after the Mac wakes or the daemon starts,
after `catchup_delay`, no matter how many runs were missed. Without it, the
missed run is skipped and the timer waits for its next occurrence. A run that
starts up to two minutes late still counts as on time.

A newly added timer, or one whose schedule you changed, never runs straight
away; it waits for its next occurrence.

The daemon checks the wall clock at least every 30 seconds, so after wake a due
timer starts within about that time.

### Daylight saving time

Cron schedules follow the wall clock. A job scheduled in the hour that is
skipped when clocks go forward runs once, right after the gap. A job scheduled
in the hour that repeats when clocks go back runs once, on the first pass. Use
`every` if you need a strict cadence regardless of the clock.

### Logs and files

The output of each unit, stdout and stderr together, goes to its own log at
`~/.local/state/mac-scheduler/logs/UNIT.log` (or under `$XDG_STATE_HOME`).
Logs are rotated by size, controlled by `log_max_mb` and `log_keep`; rotated
copies are named `UNIT.log.1`, `UNIT.log.2` and so on.

The state directory `~/.local/state/mac-scheduler/` contains:

- `logs/`: the unit logs, the daemon's own log, and `launchd.log`, which
  catches anything the daemon prints before its own log is open, such as a
  crash at startup;
- the timer state, which records past runs so that missed runs can be
  detected across restarts;
- the list of running process groups, so that a daemon restarted after a crash
  can stop what the previous one left behind;
- the lock file that keeps a second daemon from starting, and the status
  snapshot that `mac-scheduler status` reads.

## Limitations

- It runs only while you are logged in. It is a LaunchAgent, and starting
  before login would need a system daemon installed with root.
- Commands that touch `~/Documents`, `~/Desktop`, `~/Downloads` or external
  volumes may be blocked by macOS privacy protection until you grant the
  `mac-scheduler` binary Full Disk Access in System Settings, Privacy &
  Security. Rebuilding an unsigned binary can lose that grant, so you may need
  to grant it again after an upgrade.
- macOS only. It builds and its tests run on Linux, but `install` and the
  launchd integration only work on macOS.

## Development

```sh
go test ./...
```

CI runs gofmt, `go vet` and the tests with the race detector on macOS and
Linux.

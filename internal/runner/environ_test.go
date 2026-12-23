package runner

import (
	"testing"

	"github.com/mantas6/mac-scheduler/internal/shell"
)

func TestEnviron(t *testing.T) {
	r := &ShellRunner{Shell: shell.Shell{Path: "/bin/zsh", Family: shell.FamilyPOSIX}}

	t.Run("fills missing", func(t *testing.T) {
		r.BaseEnv = []string{"HOME=/nonexistent/home", "USER=", "KEEP=1"}
		env := r.environ(map[string]string{"X": "inline"})
		for k, want := range map[string]string{"HOME": "/nonexistent/home", "SHELL": "/bin/zsh", "PATH": defaultPATH, "KEEP": "1", "X": ""} {
			if got := lookupEnv(env, k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		if u, err := currentUser(); err == nil {
			for _, k := range []string{"USER", "LOGNAME"} {
				if got := lookupEnv(env, k); got != u.Username {
					t.Errorf("%s = %q, want %q", k, got, u.Username)
				}
			}
		}
	})

	t.Run("keeps present", func(t *testing.T) {
		r.BaseEnv = []string{"HOME=/h", "USER=u", "LOGNAME=l", "SHELL=/bin/sh", "PATH=/p"}
		env := r.environ(nil)
		if len(env) != len(r.BaseEnv) {
			t.Errorf("env = %q, want it unchanged", env)
		}
	})

	t.Run("nil means os.Environ", func(t *testing.T) {
		t.Setenv("RUNNER_ENVIRON_PROBE", "yes")
		r.BaseEnv = nil
		if got := lookupEnv(r.environ(nil), "RUNNER_ENVIRON_PROBE"); got != "yes" {
			t.Errorf("probe = %q", got)
		}
	})

	t.Run("other family gets env in process", func(t *testing.T) {
		other := &ShellRunner{Shell: shell.Shell{Path: "/usr/bin/nu", Family: shell.FamilyOther}, BaseEnv: []string{"X=base"}}
		if got := lookupEnv(other.environ(map[string]string{"X": "spec"}), "X"); got != "spec" {
			t.Errorf("X = %q, want spec", got)
		}
	})

}

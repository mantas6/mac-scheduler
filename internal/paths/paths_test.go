package paths

import (
	"path/filepath"
	"testing"
)

const home = "/Users/example"

func TestConfigFile(t *testing.T) {
	t.Setenv("HOME", home)
	cases := []struct {
		name, xdg, want string
	}{
		{"unset", "", "/Users/example/.config/mac-scheduler/config.toml"},
		{"absolute", "/srv/cfg", "/srv/cfg/mac-scheduler/config.toml"},
		{"relative ignored", "rel/cfg", "/Users/example/.config/mac-scheduler/config.toml"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", tc.xdg)
			got, err := ConfigFile()
			if err != nil {
				t.Fatal(err)
			}
			if got != filepath.FromSlash(tc.want) {
				t.Errorf("ConfigFile() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStateDir(t *testing.T) {
	t.Setenv("HOME", home)
	cases := []struct {
		name, xdg, want string
	}{
		{"unset", "", "/Users/example/.local/state/mac-scheduler"},
		{"absolute", "/var/state", "/var/state/mac-scheduler"},
		{"relative ignored", "./state", "/Users/example/.local/state/mac-scheduler"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", tc.xdg)
			got, err := StateDir()
			if err != nil {
				t.Fatal(err)
			}
			if got != filepath.FromSlash(tc.want) {
				t.Errorf("StateDir() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExpandHome(t *testing.T) {
	t.Setenv("HOME", home)
	cases := []struct {
		in, want string
		wantErr  bool
	}{
		{in: "~", want: "/Users/example"},
		{in: "~/", want: "/Users/example"},
		{in: "~/bin/tool", want: "/Users/example/bin/tool"},
		{in: "~other/bin", wantErr: true},
		{in: "/abs/~/x", want: "/abs/~/x"},
		{in: "rel/path", want: "rel/path"},
		{in: "", want: ""},
	}
	for _, tc := range cases {
		got, err := ExpandHome(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ExpandHome(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ExpandHome(%q) error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ExpandHome(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

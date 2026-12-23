package install

import (
	"strings"
	"testing"
)

func TestCheckBin(t *testing.T) {
	t.Setenv("TMPDIR", "/var/folders/ab/cd1234/T/")
	cases := []struct {
		name string
		path string
		want []string // one substring per expected warning
	}{
		{"go install", "/Users/example/go/bin/mac-scheduler", nil},
		{"stable homebrew symlink", "/opt/homebrew/bin/mac-scheduler", nil},
		{"go run", "/var/folders/ab/cd1234/T/go-build2873641/b001/exe/mac-scheduler", []string{"go run"}},
		{"go run with GOTMPDIR", "/Users/example/tmp/go-build99/b001/exe/mac-scheduler", []string{"go run"}},
		{"TMPDIR", "/var/folders/ab/cd1234/T/mac-scheduler", []string{"temporary directory"}},
		{"tmp", "/tmp/mac-scheduler", []string{"temporary directory"}},
		{"private tmp", "/private/tmp/x/mac-scheduler", []string{"temporary directory"}},
		{"tmp lookalike", "/tmpfiles/mac-scheduler", nil},
		{"cellar", "/opt/homebrew/Cellar/mac-scheduler/1.2.0/bin/mac-scheduler", []string{"/opt/homebrew/bin/mac-scheduler"}},
		{"intel cellar", "/usr/local/Cellar/mac-scheduler/1.2.0/bin/mac-scheduler", []string{"/usr/local/bin/mac-scheduler"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckBin(tc.path)
			if len(got) != len(tc.want) {
				t.Fatalf("CheckBin(%q) = %q, want %d warnings", tc.path, got, len(tc.want))
			}
			for i, sub := range tc.want {
				if !strings.Contains(got[i], sub) || !strings.Contains(got[i], tc.path) {
					t.Errorf("warning %q does not mention %q and the path", got[i], sub)
				}
			}
		})
	}
}

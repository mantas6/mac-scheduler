package install

import (
	"bytes"
	"encoding/xml"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func fakeOptions() Options {
	return Options{
		Bin:        "/Users/example/go/bin/mac-scheduler",
		ConfigPath: "/Users/example/.config/mac-scheduler/config.toml",
		StateDir:   "/Users/example/.local/state/mac-scheduler",
		Home:       "/Users/example",
		UID:        501,
		Env: map[string]string{
			"XDG_STATE_HOME":  "/Users/example/.local/state",
			"XDG_CONFIG_HOME": "/Users/example/.config",
		},
	}
}

func TestPlistGolden(t *testing.T) {
	got, err := Plist(fakeOptions())
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", Label+".plist")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Plist() differs from %s (run with -update to rewrite):\n%s", golden, got)
	}
	wellFormed(t, got)
}

func TestPlistValues(t *testing.T) {
	o := fakeOptions()
	data, err := Plist(o)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"Label":             Label,
		"ProgramArguments":  []any{o.Bin, "daemon", "--config", o.ConfigPath},
		"RunAtLoad":         true,
		"KeepAlive":         map[string]any{"SuccessfulExit": false},
		"ProcessType":       "Standard",
		"ExitTimeOut":       "30",
		"StandardOutPath":   "/Users/example/.local/state/mac-scheduler/logs/launchd.log",
		"StandardErrorPath": "/Users/example/.local/state/mac-scheduler/logs/launchd.log",
		"EnvironmentVariables": map[string]any{
			"XDG_CONFIG_HOME": "/Users/example/.config",
			"XDG_STATE_HOME":  "/Users/example/.local/state",
		},
	}
	if got := parsePlist(t, data); !reflect.DeepEqual(got, want) {
		t.Errorf("parsed plist = %#v\nwant %#v", got, want)
	}
}

func TestPlistWithoutEnv(t *testing.T) {
	for _, env := range []map[string]string{nil, {}} {
		o := fakeOptions()
		o.Env = env
		data, err := Plist(o)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("EnvironmentVariables")) {
			t.Errorf("Env %#v: plist has EnvironmentVariables:\n%s", env, data)
		}
		wellFormed(t, data)
	}
}

func TestPlistEscapesAwkwardPaths(t *testing.T) {
	o := Options{
		Bin:        `/Users/ex&ample/<bin>/"quoted" 'single'/mac-scheduler`,
		ConfigPath: "/Users/ex&ample/conf]]>ig/config.toml",
		StateDir:   "/Users/ex&ample/state <dir>",
		Env:        map[string]string{"XDG_STATE_HOME": "/Users/ex&ample/a<b>&amp;c"},
	}
	data, err := Plist(o)
	if err != nil {
		t.Fatal(err)
	}
	wellFormed(t, data)
	got := parsePlist(t, data)
	if args := got["ProgramArguments"]; !reflect.DeepEqual(args, []any{o.Bin, "daemon", "--config", o.ConfigPath}) {
		t.Errorf("ProgramArguments = %#v", args)
	}
	if p := got["StandardOutPath"]; p != o.StateDir+"/logs/launchd.log" {
		t.Errorf("StandardOutPath = %q", p)
	}
	if env := got["EnvironmentVariables"]; !reflect.DeepEqual(env, map[string]any{"XDG_STATE_HOME": o.Env["XDG_STATE_HOME"]}) {
		t.Errorf("EnvironmentVariables = %#v", env)
	}
}

func TestPlistValidation(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*Options)
		field string
	}{
		{"empty bin", func(o *Options) { o.Bin = "" }, "Bin"},
		{"relative bin", func(o *Options) { o.Bin = "bin/mac-scheduler" }, "Bin"},
		{"empty config", func(o *Options) { o.ConfigPath = "" }, "ConfigPath"},
		{"relative config", func(o *Options) { o.ConfigPath = "config.toml" }, "ConfigPath"},
		{"empty state", func(o *Options) { o.StateDir = "" }, "StateDir"},
		{"relative state", func(o *Options) { o.StateDir = "~/.local/state/mac-scheduler" }, "StateDir"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := fakeOptions()
			tc.edit(&o)
			data, err := Plist(o)
			if err == nil {
				t.Fatalf("Plist() = %s, want error", data)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("error %q does not name %s", err, tc.field)
			}
		})
	}
}

func TestPlistPath(t *testing.T) {
	want := "/Users/example/Library/LaunchAgents/local.mac-scheduler.plist"
	if got := PlistPath("/Users/example"); got != want {
		t.Errorf("PlistPath() = %q, want %q", got, want)
	}
}

// wellFormed reads every token, so that trailing garbage after the root
// element is caught too.
func wellFormed(t *testing.T, data []byte) {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("plist is not well-formed XML: %v\n%s", err, data)
		}
	}
}

type xmlNode struct {
	XMLName xml.Name
	Content string    `xml:",chardata"`
	Nodes   []xmlNode `xml:",any"`
}

// parsePlist decodes the subset of the plist format that Plist writes:
// integers come back as their decimal text.
func parsePlist(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var root xmlNode
	if err := xml.Unmarshal(data, &root); err != nil {
		t.Fatalf("parsing plist: %v", err)
	}
	if root.XMLName.Local != "plist" || len(root.Nodes) != 1 {
		t.Fatalf("unexpected plist root %+v", root)
	}
	dict, ok := plistValue(t, root.Nodes[0]).(map[string]any)
	if !ok {
		t.Fatalf("plist root is not a dict")
	}
	return dict
}

func plistValue(t *testing.T, n xmlNode) any {
	t.Helper()
	switch n.XMLName.Local {
	case "string", "integer":
		return n.Content
	case "true":
		return true
	case "false":
		return false
	case "array":
		var a []any
		for _, c := range n.Nodes {
			a = append(a, plistValue(t, c))
		}
		return a
	case "dict":
		if len(n.Nodes)%2 != 0 {
			t.Fatalf("dict with an odd number of children")
		}
		m := map[string]any{}
		for i := 0; i < len(n.Nodes); i += 2 {
			if n.Nodes[i].XMLName.Local != "key" {
				t.Fatalf("dict child %d is <%s>, want <key>", i, n.Nodes[i].XMLName.Local)
			}
			m[n.Nodes[i].Content] = plistValue(t, n.Nodes[i+1])
		}
		return m
	}
	t.Fatalf("unexpected element <%s>", n.XMLName.Local)
	return nil
}

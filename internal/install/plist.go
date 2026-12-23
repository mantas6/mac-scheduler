package install

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
)

// exitTimeOut gives the daemon time to stop its units, whose stop_timeout is
// capped at 20s, before launchd sends SIGKILL.
const exitTimeOut = 30

// Plist renders the LaunchAgent property list for o. It only reads Bin,
// ConfigPath, StateDir and Env, and works on any OS.
func Plist(o Options) ([]byte, error) {
	for _, f := range []struct{ name, val string }{
		{"Bin", o.Bin},
		{"ConfigPath", o.ConfigPath},
		{"StateDir", o.StateDir},
	} {
		if f.val == "" {
			return nil, fmt.Errorf("plist: %s is empty", f.name)
		}
		if !filepath.IsAbs(f.val) {
			return nil, fmt.Errorf("plist: %s %q is not an absolute path", f.name, f.val)
		}
	}
	logPath := filepath.Join(o.StateDir, "logs", "launchd.log")

	var b bytes.Buffer
	b.WriteString(xml.Header)
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")

	key := func(indent, k string) {
		b.WriteString(indent + "<key>")
		escape(&b, k)
		b.WriteString("</key>\n")
	}
	str := func(indent, s string) {
		b.WriteString(indent + "<string>")
		escape(&b, s)
		b.WriteString("</string>\n")
	}

	key("\t", "Label")
	str("\t", Label)

	key("\t", "ProgramArguments")
	b.WriteString("\t<array>\n")
	for _, arg := range []string{o.Bin, "daemon", "--config", o.ConfigPath} {
		str("\t\t", arg)
	}
	b.WriteString("\t</array>\n")

	key("\t", "RunAtLoad")
	b.WriteString("\t<true/>\n")

	// Restart after a crash, but not after a clean stop.
	key("\t", "KeepAlive")
	b.WriteString("\t<dict>\n")
	key("\t\t", "SuccessfulExit")
	b.WriteString("\t\t<false/>\n")
	b.WriteString("\t</dict>\n")

	// Background would throttle the CPU and I/O of every unit the daemon runs.
	key("\t", "ProcessType")
	str("\t", "Standard")

	key("\t", "ExitTimeOut")
	b.WriteString("\t<integer>" + strconv.Itoa(exitTimeOut) + "</integer>\n")

	// Catches a panic or early failure before the daemon's own log is open.
	key("\t", "StandardOutPath")
	str("\t", logPath)
	key("\t", "StandardErrorPath")
	str("\t", logPath)

	if len(o.Env) > 0 {
		key("\t", "EnvironmentVariables")
		b.WriteString("\t<dict>\n")
		for _, k := range slices.Sorted(maps.Keys(o.Env)) {
			key("\t\t", k)
			str("\t\t", o.Env[k])
		}
		b.WriteString("\t</dict>\n")
	}

	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes(), nil
}

func escape(b *bytes.Buffer, s string) {
	// EscapeText only fails when the writer does; a bytes.Buffer never does.
	_ = xml.EscapeText(b, []byte(s))
}

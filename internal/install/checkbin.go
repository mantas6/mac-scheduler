package install

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CheckBin returns warnings when path looks like a binary that will soon
// disappear, which would leave the LaunchAgent pointing at nothing. It never
// fails; an empty result means no concerns.
func CheckBin(path string) (warnings []string) {
	clean := filepath.Clean(path)
	for _, elem := range strings.Split(clean, string(filepath.Separator)) {
		if strings.HasPrefix(elem, "go-build") {
			warnings = append(warnings, fmt.Sprintf(
				"%s is a temporary build from \"go run\" and will be deleted; build or install the binary (go install) and run install from there", path))
			break
		}
	}
	if len(warnings) == 0 && underTemp(clean) {
		warnings = append(warnings, fmt.Sprintf(
			"%s is in the temporary directory, which macOS cleans up; move the binary to a permanent location and run install from there", path))
	}
	if prefix, _, ok := strings.Cut(clean, "/Cellar/"); ok {
		warnings = append(warnings, fmt.Sprintf(
			"%s is a versioned Homebrew path that disappears on the next upgrade; run install through the stable symlink, such as %s",
			path, filepath.Join(prefix, "bin", filepath.Base(clean))))
	}
	return warnings
}

func underTemp(path string) bool {
	// On macOS /tmp is a symlink to /private/tmp, and the per-user
	// $TMPDIR is what os.TempDir returns.
	for _, dir := range []string{os.TempDir(), "/tmp", "/private/tmp"} {
		dir = filepath.Clean(dir)
		if rel, err := filepath.Rel(dir, path); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../") {
			return true
		}
	}
	return false
}

package shell

import (
	"context"
	"os/exec"
	"time"
)

// Variables so tests can replace them.
var (
	dsclOutput  = runDSCL
	defaultPath = "/bin/zsh"
)

func runDSCL(ctx context.Context, username string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+username, "UserShell").Output()
}

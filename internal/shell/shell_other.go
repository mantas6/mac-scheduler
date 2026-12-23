//go:build !darwin

package shell

import "context"

// Variables so tests can replace them. There is no Directory Service here.
var (
	dsclOutput  func(ctx context.Context, username string) ([]byte, error)
	defaultPath = "/bin/sh"
)

//go:build !unix

package server

import (
	"context"
	"errors"
)

// wireLeanChecker does nothing: the research toolchain image is Linux-only, so
// there is no Lean to run and submit_lean_proof reports the checker as missing.
func wireLeanChecker(p ExecPrivilege) {}

// runAsExecutor is not available: agent processes are only isolated on Unix.
func runAsExecutor(ctx context.Context, p ExecPrivilege, dir string, argv []string, stdin string) (string, int, error) {
	return "", 0, errors.New("running a check command is not supported on this platform")
}

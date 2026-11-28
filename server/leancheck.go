//go:build unix

package server

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/mkornfeld/tenor/agent"
	"github.com/mkornfeld/tenor/verify"
)

// wireLeanChecker installs the harness-run Lean check behind the research
// tools. Lean runs as the executor identity with the executor's allowlisted
// environment: a submitted file can run arbitrary code while it is elaborated,
// so it gets exactly the rights an agent's own shell command has.
func wireLeanChecker(p ExecPrivilege) {
	agent.SetLeanChecker(&verify.LeanChecker{Run: leanRunner(p)})
}

func leanRunner(p ExecPrivilege) verify.RunFunc {
	return func(ctx context.Context, argv []string, stdin string) (string, int, error) {
		return runAsExecutor(ctx, p, os.TempDir(), argv, stdin)
	}
}

// runAsExecutor runs argv in dir as the executor identity, with the executor's
// allowlisted environment, and returns its combined output and exit code. err is
// set only when the command could not be run. Cancelling ctx kills the command
// and everything it started.
func runAsExecutor(ctx context.Context, p ExecPrivilege, dir string, argv []string, stdin string) (string, int, error) {
	if len(argv) == 0 {
		return "", 0, errors.New("empty command")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return "", 0, errors.New(argv[0] + " is not installed in this environment (the research image provides it)")
	}
	c := exec.CommandContext(ctx, path, argv[1:]...)
	c.Dir = dir
	// The real bash, not the PATH shim: this process is given its identity here.
	c.Env = withoutBashShim(agentProcessEnv(p))
	applyExecCredential(c, p) // after c.Env: it sets the executor's HOME there
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.Setpgid = true
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = 5 * time.Second
	c.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return out.String(), 0, nil
	case errors.As(err, &ee):
		return out.String(), ee.ExitCode(), nil
	default:
		return out.String(), -1, err
	}
}

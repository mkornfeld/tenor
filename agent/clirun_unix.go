//go:build unix

package agent

import (
	"os"
	"os/exec"
	"syscall"
)

// setCLIProcessGroup puts the CLI in its own process group and makes cancelling
// the run kill the whole group: the CLI starts shells and compilers of its own.
func setCLIProcessGroup(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.Setpgid = true
	c.Cancel = func() error {
		if c.Process == nil {
			return nil
		}
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
}

// shareCLIPrivateDir makes the run's private directory readable by the identity
// the CLI runs under and by nobody else.
func shareCLIPrivateDir(c *exec.Cmd, dir string) error {
	if c.SysProcAttr == nil || c.SysProcAttr.Credential == nil {
		return nil // same identity as the server: MkdirTemp's 0700 already fits
	}
	gid := int(c.SysProcAttr.Credential.Gid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.Chown(dir+"/"+e.Name(), -1, gid); err != nil {
			return err
		}
	}
	if err := os.Chown(dir, -1, gid); err != nil {
		return err
	}
	return os.Chmod(dir, 0o750)
}

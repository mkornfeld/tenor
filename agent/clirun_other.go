//go:build !unix

package agent

import "os/exec"

func setCLIProcessGroup(c *exec.Cmd) {}

func shareCLIPrivateDir(c *exec.Cmd, dir string) error { return nil }

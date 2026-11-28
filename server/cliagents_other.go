//go:build !unix

package server

import "os/exec"

func useLoginOwner(c *exec.Cmd, p ExecPrivilege, dir string) error { return nil }

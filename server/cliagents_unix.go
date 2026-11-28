//go:build unix

package server

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// useLoginOwner makes a CLI process run as the owner of its mounted login
// directory when that differs from the executor.
//
// The login directory is the user's own (~/.claude, ~/.codex), bind-mounted from
// the host with the host user's uid and private file modes. The CLI must read it
// and write refreshed tokens back, so it runs as that uid. It keeps the executor
// group, which is what gives it write access to its run directory. Every other
// agent process stays the plain executor and cannot read the login.
//
// The process gets a home of its own under the data directory: the executor's
// home belongs to the executor.
func useLoginOwner(c *exec.Cmd, p ExecPrivilege, dir string) error {
	if !p.Enabled || dir == "" || c.SysProcAttr == nil || c.SysProcAttr.Credential == nil {
		return nil
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 || st.Uid == p.UID {
		return nil // root-owned (not a user's login) or already the executor's
	}
	home := filepath.Join(filepath.Dir(os.Getenv(envExecHome)), "cli-home-"+strconv.FormatUint(uint64(st.Uid), 10))
	if os.Getenv(envExecHome) == "" {
		return fmt.Errorf("the executor home is not set up, so a CLI agent cannot be given a home")
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if hfi, err := os.Lstat(home); err != nil || !hfi.IsDir() {
		return fmt.Errorf("%s is not a directory", home)
	}
	if err := os.Lchown(home, int(st.Uid), int(p.GID)); err != nil {
		return err
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return err
	}
	c.SysProcAttr.Credential.Uid = st.Uid
	c.Env = append(c.Env, "HOME="+home, "XDG_CACHE_HOME="+filepath.Join(home, ".cache")) // later entries win
	return nil
}

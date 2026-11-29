//go:build !windows

package main

import (
	"errors"
	"os/exec"
	"syscall"
)

// ownTree makes cmd's child the leader of a process group of its own, so the
// group can be killed with every descendant that has not left it.
func ownTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// holdTree is the kill of the started cmd's process group; a group that is
// already gone is not an error.
func holdTree(cmd *exec.Cmd) (kill func() error, err error) {
	pgid := cmd.Process.Pid
	return func() error {
		if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}, nil
}

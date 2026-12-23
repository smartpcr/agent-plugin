//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// tryLaneLock tries an exclusive, non-blocking flock on f. A lock another open
// file holds (EWOULDBLOCK) is busy, not an error.
func tryLaneLock(f *os.File) (busy bool, err error) {
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

// groupTree is the process group of a command lanerun started with ownTree: the
// tree a lock-mode lanerun holds on Unix, where only the tests take the lock.
type groupTree struct{ pgid int }

// holdLaneTree returns the started cmd's process group.
func holdLaneTree(cmd *exec.Cmd) (laneTree, error) {
	return groupTree{pgid: cmd.Process.Pid}, nil
}

func (g groupTree) kill() error {
	if err := syscall.Kill(-g.pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// alive names the group while any process is still in it.
func (g groupTree) alive() ([]int, error) {
	switch err := syscall.Kill(-g.pgid, 0); {
	case err == nil, errors.Is(err, syscall.EPERM):
		return []int{g.pgid}, nil
	case errors.Is(err, syscall.ESRCH):
		return nil, nil
	default:
		return nil, err
	}
}

func (g groupTree) close() error { return nil }

// processAlive reports whether a process with pid exists and has not exited.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

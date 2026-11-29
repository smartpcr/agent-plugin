//go:build unix

package subprocess

import (
	"errors"
	"fmt"
	"syscall"
)

// KillPid hard-kills the process with pid (SIGKILL: no clean stop), for a
// caller that holds only a recorded pid, not the Process that started it. It
// reports whether a process was signalled; a pid with no process is
// (false, nil), and any other failure is returned. A process that is not this
// one's child is reaped by its own parent or init.
func KillPid(pid int) (bool, error) {
	if pid <= 0 {
		return false, fmt.Errorf("subprocess: kill pid %d: not a pid", pid)
	}
	err := syscall.Kill(pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("subprocess: kill pid %d: %w", pid, err)
	}
	return true, nil
}
